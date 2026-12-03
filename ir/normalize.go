package ir

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// normalizeIR normalizes the IR representation from the inspector.
//
// Since both desired state (from embedded postgres) and current state (from target database)
// now come from the same PostgreSQL version via database inspection, most normalizations
// are no longer needed. The remaining normalizations handle:
//
// - Type name mappings (internal PostgreSQL types → standard SQL types, e.g., int4 → integer)
// - PostgreSQL internal representations (e.g., "~~ " → "LIKE", "= ANY (ARRAY[...])" → "IN (...)")
// - Minor formatting differences in default values, policies, triggers, etc.
func normalizeIR(ir *IR) {
	if ir == nil {
		return
	}

	shadowed := make(map[string]bool, len(ir.Metadata.ShadowedOperators))
	for _, name := range ir.Metadata.ShadowedOperators {
		shadowed[name] = true
	}
	shadowedTypes := make(map[string]bool, len(ir.Metadata.ShadowedTypes))
	for _, name := range ir.Metadata.ShadowedTypes {
		shadowedTypes[name] = true
	}
	for _, schema := range ir.Schemas {
		normalizeSchema(schema, shadowed, shadowedTypes)
	}
}

// IsShadowedTypeName reports whether typeName, an unqualified type reference
// such as name, "name" or name[], names one of the shadowed types (see
// Metadata.ShadowedTypes), so that dropping its schema qualifier would make
// it resolve to the pg_catalog type instead (issue #701).
func IsShadowedTypeName(typeName string, shadowed map[string]bool) bool {
	if len(shadowed) == 0 {
		return false
	}
	base := typeName
	for strings.HasSuffix(base, "[]") {
		base = strings.TrimSuffix(base, "[]")
	}
	return shadowed[unquoteIdentifier(base)]
}

// normalizeSchema normalizes all objects within a schema. shadowed holds the
// operator names that must keep their schema qualifier (see
// Metadata.ShadowedOperators).
func normalizeSchema(schema *Schema, shadowed, shadowedTypes map[string]bool) {
	if schema == nil {
		return
	}

	// Normalize tables
	for _, table := range schema.Tables {
		normalizeTable(table, shadowed)
	}

	// Mark SERIAL columns once column defaults and sequences are normalized
	markSerialColumns(schema)

	// Identity on a partition belongs to its parent
	stripInheritedIdentity(schema)

	// Normalize views
	for _, view := range schema.Views {
		normalizeView(view, shadowed)
	}

	// Normalize functions
	for _, function := range schema.Functions {
		normalizeFunction(function, shadowed, shadowedTypes)
	}

	// Normalize procedures
	for _, procedure := range schema.Procedures {
		normalizeProcedure(procedure, shadowed, shadowedTypes)
	}

	// Normalize types (including domains)
	for _, typeObj := range schema.Types {
		normalizeType(typeObj)
	}

	// Normalize privileges - strip schema qualifiers from function/procedure signatures
	for _, priv := range schema.Privileges {
		if priv.ObjectType == PrivilegeObjectTypeFunction || priv.ObjectType == PrivilegeObjectTypeProcedure {
			priv.ObjectName = normalizePrivilegeObjectName(priv.ObjectName, schema.Name, shadowedTypes)
		}
	}
	for _, revoked := range schema.RevokedDefaultPrivileges {
		if revoked.ObjectType == PrivilegeObjectTypeFunction || revoked.ObjectType == PrivilegeObjectTypeProcedure {
			revoked.ObjectName = normalizePrivilegeObjectName(revoked.ObjectName, schema.Name, shadowedTypes)
		}
	}
}

// markSerialColumns flags columns that PostgreSQL would have created via the
// SERIAL shorthand. A column qualifies only when its default is nextval() on a
// sequence that is owned by the column (pg_depend deptype 'a') and whose name
// is the one CREATE TABLE ... SERIAL would pick (<table>_<column>_seq,
// truncated to NAMEDATALEN-1). Anything else, such as a shared sequence used by
// several tables or a custom-named owned sequence, must keep its explicit
// DEFAULT and explicit CREATE SEQUENCE (issue #573).
// Partitions get the column type from their parent and can only set a
// default, so their owned sequences also need explicit DDL.
func markSerialColumns(schema *Schema) {
	for _, seq := range schema.Sequences {
		if seq.OwnedByTable == "" || seq.OwnedByColumn == "" {
			continue
		}
		table, ok := schema.Tables[seq.OwnedByTable]
		if !ok || table.PartitionOf != "" {
			continue
		}
		var column *Column
		for _, col := range table.Columns {
			if col.Name == seq.OwnedByColumn {
				column = col
				break
			}
		}
		if column == nil || column.DefaultValue == nil || column.Identity != nil {
			continue
		}
		switch column.DataType {
		case "integer", "int4", "smallint", "int2", "bigint", "int8":
		default:
			continue
		}
		if seq.Name != SerialSequenceName(table.Name, column.Name) {
			continue
		}
		if nextvalSequenceName(*column.DefaultValue) != seq.Name {
			continue
		}
		column.IsSerial = true
	}
}

// nextvalRegexp matches a normalized nextval() default and captures the
// sequence name, optionally schema-qualified and/or double-quoted.
var nextvalRegexp = regexp.MustCompile(`^nextval\('(?:"(?:[^"]|"")*"\.|[^.'"]+\.)?("(?:[^"]|"")*"|[^'".]+)'::regclass\)$`)

// nextvalSequenceName returns the sequence referenced by a nextval() default,
// or "" if the default is not a plain nextval() call.
func nextvalSequenceName(defaultValue string) string {
	m := nextvalRegexp.FindStringSubmatch(strings.TrimSpace(defaultValue))
	if m == nil {
		return ""
	}
	name := m[1]
	if strings.HasPrefix(name, "\"") {
		name = strings.ReplaceAll(name[1:len(name)-1], "\"\"", "\"")
	}
	return name
}

// SerialSequenceName mirrors PostgreSQL's makeObjectName(table, column, "seq"):
// when the combined name exceeds NAMEDATALEN-1 bytes, the longer of the two
// parts is trimmed first, one byte at a time, until it fits.
func SerialSequenceName(tableName, columnName string) string {
	const maxNameLen = 63
	name1 := []byte(tableName)
	name2 := []byte(columnName)
	overhead := len("seq") + 2 // two underscores
	for len(name1)+len(name2)+overhead > maxNameLen {
		if len(name1) > len(name2) {
			name1 = name1[:len(name1)-1]
		} else {
			name2 = name2[:len(name2)-1]
		}
	}
	return string(name1) + "_" + string(name2) + "_seq"
}

// normalizeTable normalizes table-related objects
func normalizeTable(table *Table, shadowed map[string]bool) {
	if table == nil {
		return
	}

	// Normalize columns (pass table schema for context)
	for _, column := range table.Columns {
		normalizeColumn(column, table.Schema, shadowed)
	}
	// Compare parent expressions in the child's schema context, just like its
	// own defaults. The parent can live in a different (unmanaged) schema.
	for _, column := range table.PartitionParentColumns {
		normalizeColumn(column, table.Schema, shadowed)
	}

	// Normalize policies
	for _, policy := range table.Policies {
		normalizePolicy(policy)
	}

	// Normalize triggers
	for _, trigger := range table.Triggers {
		normalizeTrigger(trigger)
	}

	// Normalize indexes
	for _, index := range table.Indexes {
		normalizeIndex(index, shadowed)
	}

	// Normalize constraints
	for _, constraint := range table.Constraints {
		normalizeConstraint(constraint)
	}
}

// normalizeColumn normalizes column default values
// tableSchema is used to strip same-schema qualifiers from function calls
func normalizeColumn(column *Column, tableSchema string, shadowed map[string]bool) {
	if column == nil {
		return
	}

	// pg_get_expr qualifies same-schema functions and types in a generation
	// expression depending on the inspecting session's search_path; strip the
	// qualifier so current and desired state compare textually (issue #591).
	if column.GeneratedExpr != nil && tableSchema != "" {
		stripped := normalizeDeparsedExpression(*column.GeneratedExpr, tableSchema, shadowed)
		column.GeneratedExpr = &stripped
	}

	if column.DefaultValue == nil {
		return
	}

	normalized := normalizeDefaultValue(*column.DefaultValue, tableSchema, shadowed, nil)
	column.DefaultValue = &normalized
}

// normalizeDefaultValue normalizes default values for semantic comparison
// tableSchema is used to strip same-schema qualifiers from function calls
func normalizeDefaultValue(value string, tableSchema string, shadowed, shadowedTypes map[string]bool) string {
	// Remove unnecessary whitespace
	value = strings.TrimSpace(value)

	// Defaults are deparsed with search_path = pg_catalog, so a same-schema
	// operator appears as OPERATOR(schema.op); reduce it to the bare operator
	// like every other expression context. Done before the nextval early
	// return below so sequence-backed defaults are covered too.
	value = normalizeOperatorSyntax(value, tableSchema, shadowed)

	// Handle nextval sequence references - remove schema qualification
	if strings.Contains(value, "nextval(") {
		// Pattern: nextval('schema_name.seq_name'::regclass) -> nextval('seq_name'::regclass)
		re := regexp.MustCompile(`nextval\('([^.]+)\.([^']+)'::regclass\)`)
		if re.MatchString(value) {
			// Replace with unqualified sequence name
			value = re.ReplaceAllString(value, "nextval('$2'::regclass)")
		}
		// Early return for nextval - don't apply type casting normalization
		return value
	}

	// Normalize function calls - remove schema qualifiers for functions in the same schema
	// This matches PostgreSQL's pg_get_expr() behavior which strips same-schema qualifiers
	// Example: public.get_status() -> get_status() (when tableSchema is "public")
	//          public."MyFunc"()   -> "MyFunc"()    (quoted names too, like every other
	//                                                expression context, issue #697)
	//          other_schema.get_status() -> other_schema.get_status() (preserved)
	if tableSchema != "" && strings.Contains(value, tableSchema+".") {
		// Pattern: schema.function_name( or schema."Function Name"(
		// Replace "tableSchema." with "" when followed by an identifier and (
		prefix := tableSchema + "."
		pattern := regexp.MustCompile(regexp.QuoteMeta(prefix) + `([a-zA-Z_][a-zA-Z0-9_]*|"(?:[^"]|"")+")\(`)
		segments := splitQuotedSegments(value)
		for i, segment := range segments {
			// A quoted function name is a segment of its own; join it with the
			// preceding unquoted text so the pattern sees schema."Name"(.
			if segment == "" || segment[0] == '\'' {
				continue
			}
			if segment[0] == '"' {
				if i == 0 || !strings.HasSuffix(segments[i-1], prefix) {
					continue
				}
				segments[i-1] = strings.TrimSuffix(segments[i-1], prefix)
				if i+1 < len(segments) && strings.HasPrefix(segments[i+1], "(") {
					continue
				}
				segments[i-1] += prefix
				continue
			}
			segments[i] = pattern.ReplaceAllString(segment, `${1}(`)
		}
		value = strings.Join(segments, "")
	}

	// Handle type casting - remove explicit type casts that are semantically equivalent
	if strings.Contains(value, "::") {
		// Strip temporary embedded postgres schema prefixes (pgschema_tmp_*)
		// These are used internally during plan generation and should be normalized away
		// Pattern: ::pgschema_tmp_YYYYMMDD_HHMMSS_XXXXXXXX.typename -> ::typename
		if strings.Contains(value, "::pgschema_tmp_") {
			value = StripCastQualifiers(value, tempSchemaCastRe, shadowedTypes, "")
		}
		// Also strip same-schema type qualifiers for consistent comparison during plan/diff
		// This ensures that '::public.typename' from current state matches '::typename' from
		// desired state (after pgschema_tmp_* is stripped). Both are semantically equivalent
		// within the same schema context. (Issue #218)
		if tableSchema != "" && strings.Contains(value, "::"+tableSchema+".") {
			re := regexp.MustCompile(`::\Q` + tableSchema + `\E\.`)
			value = StripCastQualifiers(value, re, shadowedTypes, "")
		}

		// Handle NULL::type -> NULL
		// Example: NULL::text -> NULL
		value = stripTypedNulls(value)

		// Handle numeric literals with type casts
		// Example: '-1'::integer -> -1
		// Example: '100'::bigint -> 100
		// Note: PostgreSQL sometimes casts numeric literals to different types, e.g., -1::integer stored as numeric
		re := regexp.MustCompile(`'(-?\d+(?:\.\d+)?)'::(?:integer|bigint|smallint|numeric|decimal|real|double precision|int2|int4|int8|float4|float8)`)
		value = re.ReplaceAllString(value, "$1")

		// Handle string literals with ONLY truly redundant type casts
		// Only remove casts where the literal is inherently the target type:
		// Example: 'text'::text -> 'text' (string literal IS text)
		// Example: 'O''Brien'::character varying -> 'O''Brien'
		// Example: '{}'::text[] -> '{}' (empty array literal with text array cast)
		// Example: '{}'::jsonb -> '{}' (JSON object literal - column type provides context)
		//
		// IMPORTANT: Do NOT remove semantically significant casts like:
		// - '1 year'::interval (interval literals REQUIRE the cast)
		// - 'value'::my_enum (custom type casts)
		// - '2024-01-01'::date (date literals need the cast in expressions)
		//
		// Pattern matches redundant text/varchar/char/json casts (including arrays)
		// For column defaults, these casts are redundant because the column type provides context
		// Note: jsonb must come before json to avoid partial match
		// Note: (?:\[\])* handles multi-dimensional arrays like text[][]
		re = regexp.MustCompile(`('(?:[^']|'')*')::(text|character varying|character|bpchar|varchar|jsonb|json)(?:\[\])*`)
		value = re.ReplaceAllString(value, "$1")

		// Handle parenthesized expressions with type casts - remove outer parentheses
		// Example: (100)::bigint -> 100::bigint
		// Pattern captures the number and the type cast separately
		re = regexp.MustCompile(`\((\d+)\)(::(?:bigint|integer|smallint|numeric|decimal))`)
		value = re.ReplaceAllString(value, "$1$2")
	}

	return value
}

// normalizePolicy normalizes RLS policy representation
func normalizePolicy(policy *RLSPolicy) {
	if policy == nil {
		return
	}

	// Normalize roles - ensure consistent ordering and case
	policy.Roles = normalizePolicyRoles(policy.Roles)

	// Normalize expressions by removing extra whitespace
	// For policy expressions, we want to preserve parentheses as they are part of the expected format
	policy.Using = normalizePolicyExpression(policy.Using)
	policy.WithCheck = normalizePolicyExpression(policy.WithCheck)
}

// normalizePolicyRoles normalizes policy roles for consistent comparison
func normalizePolicyRoles(roles []string) []string {
	if len(roles) == 0 {
		return roles
	}

	// Normalize role names with special handling for PUBLIC
	normalized := make([]string, len(roles))
	for i, role := range roles {
		// Keep PUBLIC in uppercase, normalize others to lowercase
		if strings.ToUpper(role) == "PUBLIC" {
			normalized[i] = "PUBLIC"
		} else {
			normalized[i] = strings.ToLower(role)
		}
	}

	// Sort to ensure consistent ordering
	sort.Strings(normalized)
	return normalized
}

// normalizePolicyExpression normalizes policy expressions (USING/WITH CHECK clauses)
// It preserves parentheses as they are part of the expected format for policies
//
// Same-schema qualifiers no longer need stripping here: GetRLSPoliciesForSchema renders
// expressions with search_path set to the table's own schema, so same-schema references
// (Issue #220, #224) come out unqualified on both the current and desired side, while
// cross-schema references (Issue #427) stay qualified. Regex-stripping was also unsafe:
// when the schema name equals a table name, it mangled table-qualified column
// references like profiles.id (Issue #449).
func normalizePolicyExpression(expr string) string {
	if expr == "" {
		return expr
	}

	// Remove extra whitespace and normalize
	expr = strings.TrimSpace(expr)
	expr = regexp.MustCompile(`\s+`).ReplaceAllString(expr, " ")

	// Handle all parentheses normalization (adding required ones, removing unnecessary ones)
	expr = normalizeExpressionParentheses(expr)

	// Normalize PostgreSQL internal type names to standard SQL types
	expr = normalizePostgreSQLType(expr)

	return expr
}

// normalizeView normalizes view definition.
//
// While both desired state (from embedded postgres) and current state (from target database)
// come from pg_get_viewdef(), they may differ in schema qualification of functions and tables.
// This happens when extension functions (e.g., ltree's nlevel()) or search_path differences
// cause one side to produce "public.func()" and the other "func()".
// Stripping same-schema qualifiers ensures the definitions compare as equal. (Issue #314)
func normalizeView(view *View, shadowed map[string]bool) {
	if view == nil {
		return
	}

	// Strip same-schema qualifiers from view definition for consistent comparison.
	// This uses the same logic as function/procedure body normalization.
	view.Definition = normalizeDeparsedExpression(view.Definition, view.Schema, shadowed)

	// Likewise for the column types: format_type() qualifies a same-schema
	// type whenever the schema is not on the search_path, and the types are
	// compared to decide whether CREATE OR REPLACE VIEW can apply (#687).
	for i, columnType := range view.ColumnTypes {
		view.ColumnTypes[i] = StripSchemaPrefixFromBody(columnType, view.Schema)
	}

	// Normalize triggers on the view (e.g., INSTEAD OF triggers)
	for _, trigger := range view.Triggers {
		normalizeTrigger(trigger)
	}

	// Normalize indexes on materialized views
	for _, index := range view.Indexes {
		normalizeIndex(index, shadowed)
	}
}

// normalizeFunction normalizes function signature and definition
func normalizeFunction(function *Function, shadowed, shadowedTypes map[string]bool) {
	if function == nil {
		return
	}

	// lowercase LANGUAGE plpgsql is more common in modern usage
	function.Language = strings.ToLower(function.Language)
	// Normalize return type to handle PostgreSQL-specific formats
	function.ReturnType = normalizeFunctionReturnType(function.ReturnType)
	// Strip current schema qualifier from return type for consistent comparison.
	// pg_get_function_result may or may not qualify types in the current schema
	// depending on search_path (e.g., "SETOF public.actor" vs "SETOF actor").
	function.ReturnType = stripSchemaFromReturnType(function.ReturnType, function.Schema, shadowedTypes)
	// Dependency keys spell their argument types as the catalog does
	// (oidvectortypes); normalize them like the parameters so they match the
	// schema.name(args) keys built from the normalized parameters.
	for i, dep := range function.Dependencies {
		function.Dependencies[i] = normalizeFunctionKeyArguments(dep)
	}
	// Normalize parameter types, modes, and default values
	for _, param := range function.Parameters {
		if param != nil {
			param.DataType = normalizePostgreSQLType(param.DataType)
			// Normalize mode: empty string → "IN" for functions (PostgreSQL default)
			// Functions: IN is default, only OUT/INOUT/VARIADIC need explicit mode
			// But for consistent comparison, normalize empty to "IN"
			if param.Mode == "" {
				param.Mode = "IN"
			}
			// Normalize default values (pass function schema for context)
			if param.DefaultValue != nil {
				normalized := normalizeDefaultValue(*param.DefaultValue, function.Schema, shadowed, shadowedTypes)
				param.DefaultValue = &normalized
			}
		}
	}
	// Parsed SQL bodies are already formatted by PostgreSQL. Whitespace
	// inside a multiline literal is part of its value.
	if function.QualifiedDefinition == "" {
		function.Definition = normalizeFunctionDefinition(function.Definition)
	}
	// Note: We intentionally do NOT strip schema qualifiers from function bodies here.
	// Functions may have SET search_path that excludes their own schema, making
	// qualified references (e.g., public.test) necessary. Stripping is done at
	// comparison time in the diff package instead. (Issue #354)
}

// normalizeFunctionDefinition normalizes function body whitespace
// PostgreSQL stores function bodies with specific whitespace that may differ from source
func normalizeFunctionDefinition(def string) string {
	if def == "" {
		return def
	}

	// Only trim trailing whitespace from each line, preserving the line structure
	// This ensures leading/trailing blank lines are preserved (matching PostgreSQL storage)
	lines := strings.Split(def, "\n")
	var normalized []string
	for _, line := range lines {
		// Trim all trailing whitespace (spaces, tabs, CR) but preserve leading whitespace for indentation
		normalized = append(normalized, strings.TrimRightFunc(line, unicode.IsSpace))
	}

	return strings.Join(normalized, "\n")
}

// StripSchemaPrefixFromBody removes the current schema qualifier from identifiers
// in a function or procedure body. For example, "public.users" becomes "users".
// It skips single-quoted string literals to avoid modifying string constants.
// A schema name that needs quoting is recognized in the form the deparsers
// render it, e.g. "My Schema".calc(a) becomes calc(a).
func StripSchemaPrefixFromBody(body, schema string) string {
	if body == "" || schema == "" {
		return body
	}

	if quoted := QuoteIdentifier(schema); quoted != schema {
		body = stripSchemaPrefixOccurrences(body, quoted+".")
	}
	return stripSchemaPrefixOccurrences(body, schema+".")
}

// normalizeDeparsedExpression normalizes an expression that came out of a
// PostgreSQL deparser (pg_get_viewdef, pg_get_expr, pg_get_indexdef): it strips
// same-schema qualifiers from identifiers and reduces same-schema operators
// written as OPERATOR(schema.op) to the bare operator. It is not used on raw
// function bodies, where OPERATOR() carries its own precedence and must be
// compared as written.
func normalizeDeparsedExpression(expr, schema string, shadowed map[string]bool) string {
	return normalizeOperatorSyntax(StripSchemaPrefixFromBody(expr, schema), schema, shadowed)
}

// OperatorNameChars are the characters PostgreSQL allows in an operator name.
const OperatorNameChars = "-+*/<>=~!@#%^&|`?"

// normalizeOperatorSyntax rewrites OPERATOR(schema.op) to the bare op when
// schema is the object's own schema, unless op is a shadowed name.
//
// ruleutils emits OPERATOR(schema.op) whenever the operator's schema is not on
// the deparsing session's search_path. Column defaults, generated expressions
// and index expressions are deparsed with search_path = pg_catalog, so an
// extension operator installed in the managed schema (hstore's -> in public)
// comes out qualified there, while a view or CHECK constraint on the same
// database is deparsed with the schema on the path and prints the bare
// operator. Reducing the qualified form to the bare operator makes every
// context compare the same way on the current and desired side (issue #697).
//
// A shadowed operator (same name and operand types as a pg_catalog operator,
// see Metadata.ShadowedOperators) is the one case where the bare name would
// resolve differently, so its qualifier is kept. Operators in other schemas
// keep their qualifier. The schema is recognized in bare and quote_ident form
// ("My Schema".op); single-quoted literals and double-quoted identifiers are
// copied through untouched.
func normalizeOperatorSyntax(expr, schema string, shadowed map[string]bool) string {
	const keyword = "operator"
	if schema == "" || !strings.Contains(strings.ToLower(expr), keyword) {
		return expr
	}
	bare := schema + "."
	quoted := QuoteIdentifier(schema) + "."

	var out strings.Builder
	out.Grow(len(expr))
	for i := 0; i < len(expr); {
		c := expr[i]
		if c == '\'' || c == '"' {
			end := closingQuote(expr, i)
			out.WriteString(expr[i:end])
			i = end
			continue
		}
		// The keyword in any letter case, as a whole word, then optional
		// whitespace and the opening parenthesis (same as followsOperatorKeyword).
		if (c == 'O' || c == 'o') && i+len(keyword) <= len(expr) && strings.EqualFold(expr[i:i+len(keyword)], keyword) &&
			(i == 0 || !isIdentChar(expr[i-1])) && (i+len(keyword) == len(expr) || !isIdentChar(expr[i+len(keyword)])) {
			open := i + len(keyword)
			for open < len(expr) && (expr[open] == ' ' || expr[open] == '\t' || expr[open] == '\n' || expr[open] == '\r') {
				open++
			}
			if open < len(expr) && expr[open] == '(' {
				rest := expr[open+1:]
				prefixLen := 0
				if strings.HasPrefix(rest, bare) {
					prefixLen = len(bare)
				} else if strings.HasPrefix(rest, quoted) {
					prefixLen = len(quoted)
				}
				if prefixLen > 0 {
					nameEnd := prefixLen
					for nameEnd < len(rest) && strings.IndexByte(OperatorNameChars, rest[nameEnd]) >= 0 {
						nameEnd++
					}
					if nameEnd > prefixLen && nameEnd < len(rest) && rest[nameEnd] == ')' {
						end := open + 1 + nameEnd + 1
						if name := rest[prefixLen:nameEnd]; shadowed[name] {
							out.WriteString(expr[i:end])
						} else {
							out.WriteString(name)
						}
						i = end
						continue
					}
				}
			}
			out.WriteString(expr[i:open])
			i = open
			continue
		}
		out.WriteByte(c)
		i++
	}
	return out.String()
}

// closingQuote returns the index just past the quoted literal or identifier
// that starts at expr[start], treating a doubled quote as an escape. An
// unterminated quote runs to the end of expr.
func closingQuote(expr string, start int) int {
	q := expr[start]
	for j := start + 1; j < len(expr); j++ {
		if expr[j] != q {
			continue
		}
		if j+1 < len(expr) && expr[j+1] == q {
			j++
			continue
		}
		return j + 1
	}
	return len(expr)
}

// stripSchemaPrefixOccurrences removes every occurrence of prefix ("schema."
// in bare or quote_ident form) that starts an identifier reference outside
// string literals, quoting the remaining identifier when it is a reserved word.
func stripSchemaPrefixOccurrences(body, prefix string) string {
	prefixLen := len(prefix)

	// Fast path: if the prefix doesn't appear at all, return as-is
	if !strings.Contains(body, prefix) {
		return body
	}

	var result strings.Builder
	result.Grow(len(body))
	inString := false

	for i := 0; i < len(body); i++ {
		ch := body[i]

		// Track single-quoted string literals, handling '' escapes
		if ch == '\'' {
			if inString {
				if i+1 < len(body) && body[i+1] == '\'' {
					// Escaped quote inside string: write both and skip
					result.WriteString("''")
					i++
					continue
				}
				inString = false
			} else {
				inString = true
			}
			result.WriteByte(ch)
			continue
		}

		// A double-quoted identifier is copied verbatim unless it is the quoted
		// schema token itself (the prefix check below runs first for that), so
		// a column literally named "public.foo" keeps its name.
		if !inString && ch == '"' && !(i+prefixLen <= len(body) && body[i:i+prefixLen] == prefix) {
			end := i + 1
			for end < len(body) {
				if body[end] == '"' {
					if end+1 < len(body) && body[end+1] == '"' {
						end += 2
						continue
					}
					break
				}
				end++
			}
			if end >= len(body) {
				end = len(body) - 1
			}
			result.WriteString(body[i : end+1])
			i = end
			continue
		}

		// Only attempt replacement outside string literals. An operator's
		// qualifier, OPERATOR(schema.op), is left to normalizeOperatorSyntax:
		// dropping just the schema there would leave OPERATOR(op), which
		// PostgreSQL never emits and which resolves differently for a
		// shadowed operator.
		if !inString && i+prefixLen <= len(body) && body[i:i+prefixLen] == prefix && !followsOperatorKeyword(body, i) {
			// Ensure this is a schema qualifier, not part of a longer identifier
			// (e.g., "not_public.users" should not match)
			if i == 0 || !isIdentChar(body[i-1]) {
				// After stripping the schema prefix, check if the remaining identifier
				// is a reserved keyword that needs quoting.
				// e.g., public.user → "user", public.order → "order"
				afterPrefix := i + prefixLen
				identEnd := afterPrefix
				for identEnd < len(body) && isIdentChar(body[identEnd]) {
					identEnd++
				}
				ident := body[afterPrefix:identEnd]
				if NeedsQuoting(ident) {
					result.WriteString(QuoteIdentifier(ident))
					i = identEnd - 1
					continue
				}
				// Skip the schema prefix, keep everything after it
				i += prefixLen - 1
				continue
			}
		}

		result.WriteByte(ch)
	}

	return result.String()
}

// followsOperatorKeyword reports whether body[i] is the first character
// inside an OPERATOR( construct, i.e. preceded by the keyword OPERATOR in any
// letter case, optional whitespace, and the opening parenthesis.
func followsOperatorKeyword(body string, i int) bool {
	const keyword = "operator"
	j := i - 1
	if j < 0 || body[j] != '(' {
		return false
	}
	for j--; j >= 0 && (body[j] == ' ' || body[j] == '\t' || body[j] == '\n' || body[j] == '\r'); j-- {
	}
	start := j + 1 - len(keyword)
	if start < 0 || !strings.EqualFold(body[start:j+1], keyword) {
		return false
	}
	return start == 0 || !isIdentChar(body[start-1])
}

// StripSchemaQualifiers removes "schema." qualifiers from a string containing
// SQL identifiers, such as a type or argument list, where the token directly
// before an unquoted dot is the schema name in bare or quote_ident form.
// Quoted identifiers are never modified, so a name like "public.foo" survives.
func StripSchemaQualifiers(s, schema string) string {
	return stripSchemaQualifiersKeeping(s, schema, nil)
}

// stripSchemaQualifiersKeeping is StripSchemaQualifiers, except that it keeps
// the qualifier on a type named in shadowedTypes (issue #701).
func stripSchemaQualifiersKeeping(s, schema string, shadowedTypes map[string]bool) string {
	if s == "" || schema == "" {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		start := i
		switch {
		case s[i] == '"':
			// Quoted identifier: find the closing quote, honoring "" escapes.
			i++
			for i < len(s) {
				if s[i] == '"' {
					if i+1 < len(s) && s[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case isIdentChar(s[i]):
			for i < len(s) && isIdentChar(s[i]) {
				i++
			}
		default:
			out.WriteByte(s[i])
			i++
			continue
		}
		token := s[start:i]
		if i < len(s) && s[i] == '.' && unquoteIdentifier(token) == schema &&
			!IsShadowedTypeName(nextIdentifier(s[i+1:]), shadowedTypes) {
			i++ // drop the schema token and its dot
			continue
		}
		out.WriteString(token)
	}
	return out.String()
}

var tempSchemaCastRe = regexp.MustCompile(`::pgschema_tmp_[^.]+\.`)

var typedNullRe = regexp.MustCompile(`\bNULL::(?:[a-zA-Z_][\w\s.]*)(?:\[\])?`)

// stripTypedNulls rewrites NULL::type as NULL. A match followed by a quote
// stopped short of a quoted name (NULL::public."char"), so it is left as is.
func stripTypedNulls(value string) string {
	var out strings.Builder
	last := 0
	for _, m := range typedNullRe.FindAllStringIndex(value, -1) {
		if m[1] < len(value) && value[m[1]] == '"' {
			continue
		}
		out.WriteString(value[last:m[0]])
		out.WriteString("NULL")
		last = m[1]
	}
	out.WriteString(value[last:])
	return out.String()
}

// StripCastQualifiers replaces each match of castQualifier, a "::schema."
// pattern, with "::", except before a type named in shadowedTypes: its bare
// name would resolve to the pg_catalog type (issue #701). A kept match is
// written as keepAs when that is set, else left as is.
func StripCastQualifiers(value string, castQualifier *regexp.Regexp, shadowedTypes map[string]bool, keepAs string) string {
	if len(shadowedTypes) == 0 {
		return castQualifier.ReplaceAllString(value, "::")
	}
	var out strings.Builder
	last := 0
	for _, m := range castQualifier.FindAllStringIndex(value, -1) {
		out.WriteString(value[last:m[0]])
		switch {
		case !IsShadowedTypeName(nextIdentifier(value[m[1]:]), shadowedTypes):
			out.WriteString("::")
		case keepAs != "":
			out.WriteString(keepAs)
		default:
			out.WriteString(value[m[0]:m[1]])
		}
		last = m[1]
	}
	out.WriteString(value[last:])
	return out.String()
}

// nextIdentifier returns the bare or quoted identifier at the start of s.
func nextIdentifier(s string) string {
	if strings.HasPrefix(s, `"`) {
		for j := 1; j < len(s); j++ {
			if s[j] == '"' {
				if j+1 < len(s) && s[j+1] == '"' {
					j++
					continue
				}
				return s[:j+1]
			}
		}
		return s
	}
	j := 0
	for j < len(s) && isIdentChar(s[j]) {
		j++
	}
	return s[:j]
}

// unquoteIdentifier strips quote_ident double-quoting from a single identifier;
// bare identifiers are returned unchanged.
func unquoteIdentifier(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return s
}

// isIdentChar returns true if the byte is a valid SQL identifier character.
func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

// normalizeProcedure normalizes procedure representation
func normalizeProcedure(procedure *Procedure, shadowed, shadowedTypes map[string]bool) {
	if procedure == nil {
		return
	}

	// Normalize language to lowercase (PLPGSQL → plpgsql)
	procedure.Language = strings.ToLower(procedure.Language)

	// Normalize parameter types, modes, and default values
	for _, param := range procedure.Parameters {
		if param != nil {
			param.DataType = normalizePostgreSQLType(param.DataType)
			// Normalize mode: empty string → "IN" for procedures (PostgreSQL default)
			if param.Mode == "" {
				param.Mode = "IN"
			}
			// Normalize default values (pass procedure schema for context)
			if param.DefaultValue != nil {
				normalized := normalizeDefaultValue(*param.DefaultValue, procedure.Schema, shadowed, shadowedTypes)
				param.DefaultValue = &normalized
			}
		}
	}

	// Note: We intentionally do NOT strip schema qualifiers from procedure bodies here.
	// Same rationale as functions — see normalizeFunction. (Issue #354)
}

// splitTableColumns splits a TABLE column list by top-level commas,
// respecting nested parentheses (e.g., numeric(10, 2)).
func splitTableColumns(inner string) []string {
	var parts []string
	depth := 0
	inQuotes := false
	start := 0
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if inQuotes {
			if ch == '"' {
				if i+1 < len(inner) && inner[i+1] == '"' {
					i++ // skip escaped ""
				} else {
					inQuotes = false
				}
			}
			continue
		}
		switch ch {
		case '"':
			inQuotes = true
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, inner[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, inner[start:])
	return parts
}

// splitColumnNameAndType splits a TABLE column definition like `"full name" public.mytype`
// into the column name and the type, respecting double-quoted identifiers.
func splitColumnNameAndType(colDef string) (name, typePart string) {
	colDef = strings.TrimSpace(colDef)
	if colDef == "" {
		return "", ""
	}

	var nameEnd int
	if colDef[0] == '"' {
		// Quoted identifier: find the closing double-quote
		// PostgreSQL escapes embedded quotes as ""
		i := 1
		for i < len(colDef) {
			if colDef[i] == '"' {
				if i+1 < len(colDef) && colDef[i+1] == '"' {
					i += 2 // skip escaped ""
					continue
				}
				nameEnd = i + 1
				break
			}
			i++
		}
		if nameEnd == 0 {
			// Unterminated quote — treat whole thing as name
			return colDef, ""
		}
	} else {
		// Unquoted identifier: ends at first whitespace
		nameEnd = strings.IndexFunc(colDef, func(r rune) bool {
			return r == ' ' || r == '\t'
		})
		if nameEnd == -1 {
			return colDef, ""
		}
	}

	name = colDef[:nameEnd]
	rest := strings.TrimSpace(colDef[nameEnd:])
	return name, rest
}

// normalizeFunctionReturnType normalizes function return types, especially TABLE types
// normalizeFunctionKeyArguments normalizes the argument types inside a
// schema.name(args) function key (see normalizeFunction).
func normalizeFunctionKeyArguments(key string) string {
	open := strings.Index(key, "(")
	if open < 0 || !strings.HasSuffix(key, ")") {
		return key
	}
	args := strings.TrimSpace(key[open+1 : len(key)-1])
	if args == "" {
		return key
	}
	types := splitParameterString(args)
	for i, t := range types {
		types[i] = normalizePostgreSQLType(strings.TrimSpace(t))
	}
	return key[:open+1] + strings.Join(types, ", ") + ")"
}

func normalizeFunctionReturnType(returnType string) string {
	if returnType == "" {
		return returnType
	}

	// Handle TABLE return types
	if strings.HasPrefix(returnType, "TABLE(") && strings.HasSuffix(returnType, ")") {
		// Extract the contents inside TABLE(...)
		inner := returnType[6 : len(returnType)-1] // Remove "TABLE(" and ")"

		// Split by top-level commas (respecting nested parentheses like numeric(10,2))
		parts := splitTableColumns(inner)
		var normalizedParts []string

		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}

			// Split column definition into name and type, respecting quoted identifiers
			name, typePart := splitColumnNameAndType(part)
			if typePart != "" {
				normalizedType := normalizePostgreSQLType(typePart)
				normalizedParts = append(normalizedParts, name+" "+normalizedType)
			} else {
				// Just a type, normalize it
				normalizedParts = append(normalizedParts, normalizePostgreSQLType(part))
			}
		}

		return "TABLE(" + strings.Join(normalizedParts, ", ") + ")"
	}

	// For non-TABLE return types, apply regular type normalization
	return normalizePostgreSQLType(returnType)
}

// stripSchemaFromReturnType strips the current schema qualifier from a function return type.
// This handles SETOF and array types, e.g., "SETOF public.actor" → "SETOF actor"
// when the function is in the public schema.
func stripSchemaFromReturnType(returnType, schema string, shadowedTypes map[string]bool) string {
	if returnType == "" || schema == "" {
		return returnType
	}

	prefix := schema + "."

	// Handle SETOF prefix
	if len(returnType) > 6 && strings.EqualFold(returnType[:6], "SETOF ") {
		rest := strings.TrimSpace(returnType[6:])
		stripped := stripSchemaPrefix(rest, prefix, shadowedTypes)
		if stripped != rest {
			return returnType[:6] + stripped
		}
		return returnType
	}

	// Handle TABLE(...) return types - strip schema from individual column types
	if strings.HasPrefix(returnType, "TABLE(") && strings.HasSuffix(returnType, ")") {
		inner := returnType[6 : len(returnType)-1] // Remove "TABLE(" and ")"
		// Split by top-level commas (respecting nested parentheses like numeric(10,2))
		parts := splitTableColumns(inner)
		var newParts []string
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			// Split column definition into name and type, respecting quoted identifiers
			name, typePart := splitColumnNameAndType(part)
			if typePart != "" {
				strippedType := stripSchemaPrefix(typePart, prefix, shadowedTypes)
				newParts = append(newParts, name+" "+strippedType)
			} else {
				newParts = append(newParts, part)
			}
		}
		return "TABLE(" + strings.Join(newParts, ", ") + ")"
	}

	// Direct type name
	return stripSchemaPrefix(returnType, prefix, shadowedTypes)
}

// stripSchemaPrefix removes a schema prefix from a type name, preserving array notation.
// The prefix is kept on a type that a pg_catalog type shadows (issue #701).
func stripSchemaPrefix(typeName, prefix string, shadowedTypes map[string]bool) string {
	// Separate base type from array suffix (e.g., "public.mytype[]" → "public.mytype" + "[]")
	base := typeName
	arrayStart := strings.Index(base, "[]")
	arraySuffix := ""
	if arrayStart >= 0 {
		arraySuffix = base[arrayStart:]
		base = base[:arrayStart]
	}

	if strings.HasPrefix(base, prefix) && !IsShadowedTypeName(base[len(prefix):], shadowedTypes) {
		return base[len(prefix):] + arraySuffix
	}
	return typeName
}

// normalizePrivilegeObjectName strips schema qualifiers from argument types
// in function/procedure signatures used in GRANT/REVOKE statements.
// e.g., "f_test(p_items pgschema_tmp_20260326_161823_31f3dbda.my_input[])" → "f_test(p_items my_input[])"
func normalizePrivilegeObjectName(objectName, schemaName string, shadowedTypes map[string]bool) string {
	if objectName == "" || schemaName == "" {
		return objectName
	}

	// Find the argument list in the signature: name(args)
	parenOpen := strings.Index(objectName, "(")
	parenClose := strings.LastIndex(objectName, ")")
	if parenOpen < 0 || parenClose < 0 || parenClose <= parenOpen {
		return objectName
	}

	funcName := objectName[:parenOpen]
	args := objectName[parenOpen+1 : parenClose]

	if args == "" {
		return objectName
	}

	prefix := schemaName + "."

	// Use splitTableColumns to correctly handle nested parentheses in type modifiers
	// (e.g., numeric(10, 2)) — consistent with other normalization helpers in this file
	parts := splitTableColumns(args)
	changed := false
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		if strings.Contains(trimmed, prefix) {
			parts[i] = stripPrivilegeArgPrefix(trimmed, prefix, shadowedTypes)
			changed = changed || parts[i] != trimmed
		} else {
			parts[i] = trimmed
		}
	}

	if !changed {
		return objectName
	}

	return funcName + "(" + strings.Join(parts, ", ") + ")"
}

// stripPrivilegeArgPrefix removes every prefix occurrence from a privilege
// signature argument, except before a shadowed type name (issue #701).
func stripPrivilegeArgPrefix(arg, prefix string, shadowedTypes map[string]bool) string {
	var out strings.Builder
	for {
		idx := strings.Index(arg, prefix)
		if idx < 0 {
			out.WriteString(arg)
			return out.String()
		}
		rest := arg[idx+len(prefix):]
		out.WriteString(arg[:idx])
		if IsShadowedTypeName(nextIdentifier(rest), shadowedTypes) {
			out.WriteString(prefix)
		}
		arg = rest
	}
}

// normalizeTrigger normalizes trigger representation
func normalizeTrigger(trigger *Trigger) {
	if trigger == nil {
		return
	}

	// Normalize trigger function call with the trigger's schema context
	trigger.Function = normalizeTriggerFunctionCall(trigger.Function, trigger.Schema)

	// Normalize trigger events to standard order: INSERT, UPDATE, DELETE, TRUNCATE
	trigger.Events = normalizeTriggerEvents(trigger.Events)

	// Normalize trigger condition (WHEN clause) for consistent comparison
	trigger.Condition = normalizeTriggerCondition(trigger.Condition)
}

var (
	triggerCallWhitespace = regexp.MustCompile(`\s+`)
	triggerCallOpenParen  = regexp.MustCompile(`\(\s*`)
	triggerCallCloseParen = regexp.MustCompile(`\s*\)`)
	triggerCallComma      = regexp.MustCompile(`\s*,\s*`)
)

// normalizeTriggerFunctionCall normalizes trigger function call syntax and removes same-schema qualifiers
func normalizeTriggerFunctionCall(functionCall string, triggerSchema string) string {
	if functionCall == "" {
		return functionCall
	}

	// Normalize whitespace and comma spacing outside quoted segments only:
	// argument literals reach the function verbatim as TG_ARGV (issue #700).
	segments := splitQuotedSegments(strings.TrimSpace(functionCall))
	for idx, seg := range segments {
		if seg[0] == '\'' || seg[0] == '"' {
			continue
		}
		seg = triggerCallWhitespace.ReplaceAllString(seg, " ")
		seg = triggerCallOpenParen.ReplaceAllString(seg, "(")
		seg = triggerCallCloseParen.ReplaceAllString(seg, ")")
		segments[idx] = triggerCallComma.ReplaceAllString(seg, ", ")
	}
	functionCall = strings.Join(segments, "")

	// Strip schema qualifier if it matches the trigger's schema
	if triggerSchema != "" {
		schemaPrefix := triggerSchema + "."
		functionCall = strings.TrimPrefix(functionCall, schemaPrefix)
	}

	return functionCall
}

// normalizeTriggerEvents normalizes trigger events to standard order
func normalizeTriggerEvents(events []TriggerEvent) []TriggerEvent {
	if len(events) == 0 {
		return events
	}

	// Define standard order: INSERT, UPDATE, DELETE, TRUNCATE
	standardOrder := []TriggerEvent{
		TriggerEventInsert,
		TriggerEventUpdate,
		TriggerEventDelete,
		TriggerEventTruncate,
	}

	// Create a set of events for quick lookup
	eventSet := make(map[TriggerEvent]bool)
	for _, event := range events {
		eventSet[event] = true
	}

	// Build normalized events in standard order
	var normalized []TriggerEvent
	for _, event := range standardOrder {
		if eventSet[event] {
			normalized = append(normalized, event)
		}
	}

	return normalized
}

// normalizeTriggerCondition normalizes trigger WHEN conditions for consistent comparison
func normalizeTriggerCondition(condition string) string {
	if condition == "" {
		return condition
	}

	// Normalize whitespace
	condition = strings.TrimSpace(condition)
	condition = regexp.MustCompile(`\s+`).ReplaceAllString(condition, " ")

	// Normalize NEW and OLD identifiers to uppercase
	condition = regexp.MustCompile(`\bnew\b`).ReplaceAllStringFunc(condition, func(match string) string {
		return strings.ToUpper(match)
	})
	condition = regexp.MustCompile(`\bold\b`).ReplaceAllStringFunc(condition, func(match string) string {
		return strings.ToUpper(match)
	})

	// PostgreSQL stores "IS NOT DISTINCT FROM" as "NOT (... IS DISTINCT FROM ...)"
	// Convert the internal form to the SQL standard form for consistency
	// Pattern: NOT (expr IS DISTINCT FROM expr) -> expr IS NOT DISTINCT FROM expr
	re := regexp.MustCompile(`NOT \((.+?)\s+IS\s+DISTINCT\s+FROM\s+(.+?)\)`)
	condition = re.ReplaceAllString(condition, "$1 IS NOT DISTINCT FROM $2")

	return condition
}

// normalizeIndex normalizes index WHERE clauses and other properties
func normalizeIndex(index *Index, shadowed map[string]bool) {
	if index == nil {
		return
	}

	// Normalize WHERE clause for partial indexes
	if index.IsPartial && index.Where != "" {
		index.Where = normalizeIndexWhereClause(index.Where)
		if index.Schema != "" {
			index.Where = normalizeDeparsedExpression(index.Where, index.Schema, shadowed)
		}
	}

	// Strip same-schema qualifiers from expression index column names
	if index.IsExpression && index.Schema != "" {
		for _, col := range index.Columns {
			col.Name = normalizeDeparsedExpression(col.Name, index.Schema, shadowed)
		}
	}
}

// normalizeIndexWhereClause normalizes WHERE clauses in partial indexes
// It handles proper parentheses for different expression types
func normalizeIndexWhereClause(where string) string {
	if where == "" {
		return where
	}

	// Remove any existing outer parentheses to normalize the input
	if strings.HasPrefix(where, "(") && strings.HasSuffix(where, ")") {
		// Check if the parentheses wrap the entire expression
		inner := where[1 : len(where)-1]
		if isBalancedParentheses(inner) {
			where = inner
		}
	}

	// Convert PostgreSQL's "= ANY (ARRAY[...])" format to "IN (...)" format
	where = convertAnyArrayToIn(where)

	// Determine if this expression needs outer parentheses based on its structure
	needsParentheses := shouldAddParenthesesForWhereClause(where)

	if needsParentheses {
		return fmt.Sprintf("(%s)", where)
	}

	return where
}

// shouldAddParenthesesForWhereClause determines if a WHERE clause needs outer parentheses
// Based on PostgreSQL's formatting expectations for pg_get_expr
func shouldAddParenthesesForWhereClause(expr string) bool {
	if expr == "" {
		return false
	}

	// Don't add parentheses for well-formed expressions that are self-contained:

	// 1. IN expressions: "column IN (value1, value2, value3)"
	if strings.Contains(expr, " IN (") {
		return false
	}

	// 2. Function calls: "function_name(args)"
	if matches, _ := regexp.MatchString(`^[a-zA-Z_][a-zA-Z0-9_]*\s*\(.*\)$`, expr); matches {
		return false
	}

	// 3. Simple comparisons with parenthesized right side: "column = (value)"
	if matches, _ := regexp.MatchString(`^[a-zA-Z_][a-zA-Z0-9_]*\s*[=<>!]+\s*\(.*\)$`, expr); matches {
		return false
	}

	// 4. Already fully parenthesized complex expressions
	if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		return false
	}

	// For other expressions (simple comparisons, AND/OR combinations, etc.), add parentheses
	return true
}

// normalizeExpressionParentheses handles parentheses normalization for policy expressions
// It ensures required parentheses for PostgreSQL DDL while removing unnecessary ones
func normalizeExpressionParentheses(expr string) string {
	if expr == "" {
		return expr
	}

	// Step 1: Ensure WITH CHECK/USING expressions are properly parenthesized
	// PostgreSQL requires parentheses around all policy expressions in DDL
	if !strings.HasPrefix(expr, "(") || !strings.HasSuffix(expr, ")") {
		expr = fmt.Sprintf("(%s)", expr)
	}

	// Step 2: Normalize redundant type casts in function arguments
	// Pattern: 'text'::text -> 'text' (removing redundant text cast from literals)
	// IMPORTANT: Do NOT match when followed by [] (array cast is semantically significant)
	// e.g., '{nested,key}'::text[] must be preserved as-is
	// Since Go regex doesn't support lookahead, we use [^[\w] which excludes both '['
	// and word characters (letters/digits/_), correctly preventing matches like ::text[] or ::textual
	redundantTextCastRegex := regexp.MustCompile(`'([^']+)'::text([^[\w]|$)`)
	expr = redundantTextCastRegex.ReplaceAllString(expr, "'$1'$2")

	return expr
}

// isBalancedParentheses checks if parentheses are properly balanced in the expression
func isBalancedParentheses(expr string) bool {
	count := 0
	inQuotes := false
	var quoteChar rune

	for _, r := range expr {
		if !inQuotes {
			switch r {
			case '\'', '"':
				inQuotes = true
				quoteChar = r
			case '(':
				count++
			case ')':
				count--
				if count < 0 {
					return false
				}
			}
		} else {
			if r == quoteChar {
				inQuotes = false
			}
		}
	}

	return count == 0
}

// normalizeType normalizes type-related objects, including domain constraints
func normalizeType(typeObj *Type) {
	if typeObj == nil || typeObj.Kind != TypeKindDomain {
		return
	}

	// Normalize domain default value
	if typeObj.Default != "" {
		typeObj.Default = normalizeDomainDefault(typeObj.Default)
	}

	// Normalize domain constraints (pass schema for stripping same-schema qualifiers)
	for _, constraint := range typeObj.Constraints {
		normalizeDomainConstraint(constraint, typeObj.Schema)
	}
}

// normalizeDomainDefault normalizes domain default values
func normalizeDomainDefault(defaultValue string) string {
	if defaultValue == "" {
		return defaultValue
	}

	// Remove redundant type casts from string literals
	// e.g., 'example@acme.com'::text -> 'example@acme.com'
	defaultValue = regexp.MustCompile(`'([^']+)'::text\b`).ReplaceAllString(defaultValue, "'$1'")

	return defaultValue
}

// normalizeDomainConstraint normalizes domain constraint definitions
// domainSchema is used to strip same-schema qualifiers from function calls
func normalizeDomainConstraint(constraint *DomainConstraint, domainSchema string) {
	if constraint == nil || constraint.Definition == "" {
		return
	}

	def := constraint.Definition

	// Normalize VALUE keyword to uppercase in domain constraints
	// Use word boundaries to ensure we only match the identifier, not parts of other words
	def = regexp.MustCompile(`\bvalue\b`).ReplaceAllStringFunc(def, func(match string) string {
		return strings.ToUpper(match)
	})

	// Handle CHECK constraints
	if strings.HasPrefix(def, "CHECK ") {
		// Extract the expression inside CHECK (...)
		checkMatch := regexp.MustCompile(`^CHECK\s*\((.*)\)$`).FindStringSubmatch(def)
		if len(checkMatch) > 1 {
			expr := checkMatch[1]

			// Remove outer parentheses if they wrap the entire expression
			expr = strings.TrimSpace(expr)
			if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
				inner := expr[1 : len(expr)-1]
				if isBalancedParentheses(inner) {
					expr = inner
				}
			}

			// Strip same-schema qualifiers from function calls (similar to normalizePolicyExpression)
			// This matches PostgreSQL's behavior where pg_get_constraintdef includes schema qualifiers
			// but the source SQL may not include them
			// Example: public.validate_custom_id(VALUE) -> validate_custom_id(VALUE) (when domainSchema is "public")
			if domainSchema != "" && strings.Contains(expr, domainSchema+".") {
				prefix := domainSchema + "."
				pattern := regexp.MustCompile(regexp.QuoteMeta(prefix) + `([a-zA-Z_][a-zA-Z0-9_]*)\(`)
				expr = pattern.ReplaceAllString(expr, `${1}(`)
			}

			// Remove redundant type casts
			// e.g., '...'::text -> '...'
			expr = regexp.MustCompile(`'([^']+)'::text\b`).ReplaceAllString(expr, "'$1'")

			// Reconstruct the CHECK constraint
			def = fmt.Sprintf("CHECK (%s)", expr)
		}
	}

	constraint.Definition = def
}

// postgresTypeNormalization maps PostgreSQL internal type names to standard SQL types.
// This map is used by normalizePostgreSQLType to normalize type representations.
var postgresTypeNormalization = map[string]string{
	// Numeric types
	"int2":               "smallint",
	"int4":               "integer",
	"int8":               "bigint",
	"float4":             "real",
	"float8":             "double precision",
	"bool":               "boolean",
	"pg_catalog.int2":    "smallint",
	"pg_catalog.int4":    "integer",
	"pg_catalog.int8":    "bigint",
	"pg_catalog.float4":  "real",
	"pg_catalog.float8":  "double precision",
	"pg_catalog.bool":    "boolean",
	"pg_catalog.numeric": "numeric",

	// Character types
	"bpchar":             "character",
	"character varying":  "varchar", // Prefer short form
	"pg_catalog.text":    "text",
	"pg_catalog.varchar": "varchar", // Prefer short form
	"pg_catalog.bpchar":  "character",

	// Date/time types - convert verbose forms to canonical short forms
	"timestamp with time zone":    "timestamptz",
	"timestamp without time zone": "timestamp",
	"time with time zone":         "timetz",
	"timestamptz":                 "timestamptz",
	"timetz":                      "timetz",
	"pg_catalog.timestamptz":      "timestamptz",
	"pg_catalog.timestamp":        "timestamp",
	"pg_catalog.date":             "date",
	"pg_catalog.time":             "time",
	"pg_catalog.timetz":           "timetz",
	"pg_catalog.interval":         "interval",

	// Array types (internal PostgreSQL array notation with underscore prefix)
	"_text":        "text[]",
	"_int2":        "smallint[]",
	"_int4":        "integer[]",
	"_int8":        "bigint[]",
	"_float4":      "real[]",
	"_float8":      "double precision[]",
	"_bool":        "boolean[]",
	"_varchar":     "varchar[]", // Prefer short form
	"_char":        "character[]",
	"_bpchar":      "character[]",
	"_numeric":     "numeric[]",
	"_uuid":        "uuid[]",
	"_json":        "json[]",
	"_jsonb":       "jsonb[]",
	"_bytea":       "bytea[]",
	"_inet":        "inet[]",
	"_cidr":        "cidr[]",
	"_macaddr":     "macaddr[]",
	"_macaddr8":    "macaddr8[]",
	"_date":        "date[]",
	"_time":        "time[]",
	"_timetz":      "timetz[]",
	"_timestamp":   "timestamp[]",
	"_timestamptz": "timestamptz[]",
	"_interval":    "interval[]",

	// Array types (basetype[] format from SQL query)
	"int2[]":        "smallint[]",
	"int4[]":        "integer[]",
	"int8[]":        "bigint[]",
	"float4[]":      "real[]",
	"float8[]":      "double precision[]",
	"bool[]":        "boolean[]",
	"varchar[]":     "varchar[]",
	"bpchar[]":      "character[]",
	"numeric[]":     "numeric[]",
	"uuid[]":        "uuid[]",
	"json[]":        "json[]",
	"jsonb[]":       "jsonb[]",
	"bytea[]":       "bytea[]",
	"inet[]":        "inet[]",
	"cidr[]":        "cidr[]",
	"macaddr[]":     "macaddr[]",
	"macaddr8[]":    "macaddr8[]",
	"date[]":        "date[]",
	"time[]":        "time[]",
	"timetz[]":      "timetz[]",
	"timestamp[]":   "timestamp[]",
	"timestamptz[]": "timestamptz[]",
	"interval[]":    "interval[]",

	// Other common types
	"pg_catalog.uuid":    "uuid",
	"pg_catalog.json":    "json",
	"pg_catalog.jsonb":   "jsonb",
	"pg_catalog.bytea":   "bytea",
	"pg_catalog.inet":    "inet",
	"pg_catalog.cidr":    "cidr",
	"pg_catalog.macaddr": "macaddr",

	// Serial types
	"serial":      "serial",
	"smallserial": "smallserial",
	"bigserial":   "bigserial",
}

// normalizePostgreSQLType normalizes PostgreSQL internal type names to standard SQL types.
// This function handles both expressions (with type casts) and direct type names.
func normalizePostgreSQLType(input string) string {
	if input == "" {
		return input
	}

	// Check if this is an expression with type casts (contains "::")
	if strings.Contains(input, "::") {
		// Handle expressions with type casts
		expr := input

		// Replace PostgreSQL internal type names with standard SQL types in type casts
		for pgType, sqlType := range postgresTypeNormalization {
			expr = strings.ReplaceAll(expr, "::"+pgType, "::"+sqlType)
		}

		// Handle pg_catalog prefix removal for unmapped types in type casts
		// Look for patterns like "::pg_catalog.sometype"
		if strings.Contains(expr, "::pg_catalog.") {
			expr = regexp.MustCompile(`::pg_catalog\.(\w+)`).ReplaceAllString(expr, "::$1")
		}

		return expr
	}

	// Handle direct type names
	typeName := input

	// Decompose into base name and optional modifier+suffix (e.g., "bpchar(10)[]" -> "bpchar" + "(10)[]").
	// When there's no modifier, rest is empty and this is equivalent to a plain exact-match lookup.
	baseName, rest := typeName, ""
	if idx := strings.Index(typeName, "("); idx != -1 {
		baseName, rest = typeName[:idx], typeName[idx:]
	}
	// Check if we have a direct mapping
	if normalized, exists := postgresTypeNormalization[baseName]; exists {
		return normalized + rest
	}

	// Remove pg_catalog prefix for unmapped types
	if after, found := strings.CutPrefix(typeName, "pg_catalog."); found {
		return after
	}

	// Return as-is if no mapping found
	return typeName
}

// normalizeConstraint normalizes constraint definitions from inspector format to parser format
func normalizeConstraint(constraint *Constraint) {
	if constraint == nil {
		return
	}

	// Only normalize CHECK and EXCLUDE constraints - other constraint types are already consistent
	if constraint.Type == ConstraintTypeCheck && constraint.CheckClause != "" {
		constraint.CheckClause = normalizeCheckClause(constraint.CheckClause)
		// pg_get_constraintdef may include NO INHERIT suffix — strip it and use the NoInherit field instead
		// (NoInherit is already set from connoinherit in the query)
	}
	if constraint.Type == ConstraintTypeExclusion && constraint.ExclusionDefinition != "" {
		constraint.ExclusionDefinition = normalizeExclusionDefinition(constraint.ExclusionDefinition)
	}
}

// normalizeExclusionDefinition normalizes EXCLUDE constraint definitions.
//
// pg_get_constraintdef() returns the full definition like:
// "EXCLUDE USING gist (range_col WITH &&)"
// We keep it as-is since both desired and current state come from pg_get_constraintdef().
func normalizeExclusionDefinition(definition string) string {
	return strings.TrimSpace(definition)
}

// normalizeCheckClause normalizes CHECK constraint expressions.
//
// Since both desired state (from embedded postgres) and current state (from target database)
// now come from the same PostgreSQL version via pg_get_constraintdef(), they produce identical
// output. We only need basic cleanup for PostgreSQL internal representations.
func normalizeCheckClause(checkClause string) string {
	// Strip " NOT VALID" and " NO INHERIT" suffixes if present
	// PostgreSQL's pg_get_constraintdef may include these at the end,
	// but we control their placement via the IsValid and NoInherit fields
	clause := strings.TrimSpace(checkClause)
	if strings.HasSuffix(clause, " NO INHERIT") {
		clause = strings.TrimSuffix(clause, " NO INHERIT")
		clause = strings.TrimSpace(clause)
	}
	if strings.HasSuffix(clause, " NOT VALID") {
		clause = strings.TrimSuffix(clause, " NOT VALID")
		clause = strings.TrimSpace(clause)
	}

	// Remove "CHECK " prefix if present
	if after, found := strings.CutPrefix(clause, "CHECK "); found {
		clause = after
	}

	// Remove outer parentheses - pg_get_constraintdef wraps in parentheses
	clause = strings.TrimSpace(clause)
	if len(clause) > 0 && clause[0] == '(' && clause[len(clause)-1] == ')' {
		if isBalancedParentheses(clause[1 : len(clause)-1]) {
			clause = clause[1 : len(clause)-1]
			clause = strings.TrimSpace(clause)
		}
	}

	// Apply basic normalizations for PostgreSQL internal representations
	// (e.g., "~~ " to "LIKE", "= ANY (ARRAY[...])" to "IN (...)")
	normalizedClause := applyLegacyCheckNormalizations(clause)

	return fmt.Sprintf("CHECK (%s)", normalizedClause)
}

// likeOperatorSuffixRe matches a PostgreSQL pattern-match operator at the end
// of an unquoted stretch of a CHECK clause, e.g. "... AND (a ~~ ".
var likeOperatorSuffixRe = regexp.MustCompile(`\s(!?~~\*?)\s$`)

// likeOperatorKeywords maps PostgreSQL's internal pattern-match operators to
// the SQL keywords users write.
var likeOperatorKeywords = map[string]string{
	"~~":   "LIKE",
	"!~~":  "NOT LIKE",
	"~~*":  "ILIKE",
	"!~~*": "NOT ILIKE",
}

// splitQuotedSegments splits a SQL expression into alternating segments of
// unquoted text, single-quoted string literals and double-quoted identifiers.
// Quoted segments keep their delimiters; doubled quotes inside a quoted
// segment are treated as escapes and stay within that segment.
func splitQuotedSegments(expr string) []string {
	var segments []string
	start := 0
	for i := 0; i < len(expr); {
		c := expr[i]
		if c != '\'' && c != '"' {
			i++
			continue
		}
		if i > start {
			segments = append(segments, expr[start:i])
		}
		// Find the matching closing quote, skipping doubled quotes.
		j := i + 1
		for j < len(expr) {
			if expr[j] == c {
				if j+1 < len(expr) && expr[j+1] == c {
					j += 2
					continue
				}
				break
			}
			j++
		}
		if j < len(expr) {
			j++ // include the closing quote
		}
		segments = append(segments, expr[i:j])
		start = j
		i = j
	}
	if start < len(expr) {
		segments = append(segments, expr[start:])
	}
	return segments
}

// hasExactTextCast reports whether s starts with a cast to the scalar
// built-in text type ("::text") rather than to a type whose name merely starts
// with "text" ("::text_status"), a text array ("::text[]") or a type in a
// schema named text ("::text.pattern").
func hasExactTextCast(s string) bool {
	rest, ok := strings.CutPrefix(s, "::text")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	c := rest[0]
	return !(c == '_' || c == '[' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}

// rewriteLikeOperators converts PostgreSQL's internal pattern-match operators
// back to their SQL keywords: "x ~~ 'pattern'::text" → "x LIKE 'pattern'"
// (and NOT LIKE, ILIKE, NOT ILIKE). Only the operator and its literal operand
// are rewritten; the rest of the expression is left untouched so compound
// clauses such as "(a ~~ 'p-%'::text) AND (b IS NOT NULL)" keep every
// condition (issue #648). Operator-looking text inside string literals or
// quoted identifiers is never touched.
func rewriteLikeOperators(clause string) string {
	segments := splitQuotedSegments(clause)
	for i := 0; i+2 < len(segments); i++ {
		literal := segments[i+1]
		if !strings.HasPrefix(literal, "'") {
			continue
		}
		m := likeOperatorSuffixRe.FindStringSubmatchIndex(segments[i])
		if m == nil || !hasExactTextCast(segments[i+2]) {
			continue
		}
		segments[i] = segments[i][:m[0]] + " " + likeOperatorKeywords[segments[i][m[2]:m[3]]] + " "
		segments[i+2] = strings.TrimPrefix(segments[i+2], "::text")
	}
	return strings.Join(segments, "")
}

// applyLegacyCheckNormalizations applies the existing normalization patterns
func applyLegacyCheckNormalizations(clause string) string {
	// Normalize unnecessary parentheses around simple identifiers before type casts.
	// PostgreSQL sometimes stores "(column)::type" but the generated SQL uses "column::type".
	// These are semantically equivalent, so normalize to the simpler form for idempotency.
	// Pattern: (identifier)::type → identifier::type
	// Examples:
	//   - "(status)::text" → "status::text"
	//   - "((name))::varchar" → "name::varchar"
	parenCastRe := regexp.MustCompile(`\(([a-zA-Z_][a-zA-Z0-9_]*)\)::`)
	for {
		newClause := parenCastRe.ReplaceAllString(clause, `$1::`)
		if newClause == clause {
			break
		}
		clause = newClause
	}

	// Normalize redundant double type casts.
	// When pgschema generates CHECK (status::text IN ('value'::character varying, ...)),
	// PostgreSQL stores it with double casts: 'value'::character varying::text
	// But when the user writes CHECK (status IN ('value', ...)), PostgreSQL stores
	// just 'value'::character varying with ::text[] on the whole array.
	// Normalize the double cast to single cast for idempotent comparison.
	// Pattern: ::character varying::text → ::character varying
	// Pattern: ::varchar::text → ::varchar
	doubleCastRe := regexp.MustCompile(`::(character varying|varchar)::text\b`)
	clause = doubleCastRe.ReplaceAllString(clause, "::$1")

	// Convert PostgreSQL's "= ANY (ARRAY[...])" format to "IN (...)" format.
	// Type casts are preserved to maintain accuracy with PostgreSQL's internal representation.
	if strings.Contains(clause, "= ANY (ARRAY[") {
		return convertAnyArrayToIn(clause)
	}

	clause = rewriteLikeOperators(clause)

	return clause
}

// builtInTypes is a set of PostgreSQL built-in type names (both internal and standard forms)
// Used by IsBuiltInType to determine if a type requires special handling during migrations
var builtInTypes = map[string]bool{
	// Numeric types
	"smallint": true, "int2": true,
	"integer": true, "int": true, "int4": true,
	"bigint": true, "int8": true,
	"decimal": true, "numeric": true,
	"real": true, "float4": true,
	"double precision": true, "float8": true,
	"smallserial": true, "serial2": true,
	"serial": true, "serial4": true,
	"bigserial": true, "serial8": true,
	"money": true,

	// Character types
	"character varying": true, "varchar": true,
	"character": true, "char": true, "bpchar": true,
	"text": true,
	"name": true,

	// Binary types
	"bytea": true,

	// Date/Time types
	"timestamp": true, "timestamp without time zone": true,
	"timestamptz": true, "timestamp with time zone": true,
	"date": true,
	"time": true, "time without time zone": true,
	"timetz": true, "time with time zone": true,
	"interval": true,

	// Boolean type
	"boolean": true, "bool": true,

	// Geometric types
	"point": true, "line": true, "lseg": true, "box": true,
	"path": true, "polygon": true, "circle": true,

	// Network address types
	"cidr": true, "inet": true, "macaddr": true, "macaddr8": true,

	// Bit string types
	"bit": true, "bit varying": true, "varbit": true,

	// Text search types
	"tsvector": true, "tsquery": true,

	// UUID type
	"uuid": true,

	// XML type
	"xml": true,

	// JSON types
	"json": true, "jsonb": true,

	// Range types
	"int4range": true, "int8range": true, "numrange": true,
	"tsrange": true, "tstzrange": true, "daterange": true,

	// OID types
	"oid": true, "regproc": true, "regprocedure": true,
	"regoper": true, "regoperator": true, "regclass": true,
	"regtype": true, "regrole": true, "regnamespace": true,
	"regconfig": true, "regdictionary": true,
}

// IsBuiltInType checks if a type name is a PostgreSQL built-in type.
// This is used to determine if type conversions need explicit USING clauses
// (e.g., text -> custom_enum requires USING, but integer -> bigint does not)
func IsBuiltInType(typeName string) bool {
	if typeName == "" {
		return false
	}

	// Normalize the type name for comparison
	t := strings.ToLower(typeName)

	// Strip array suffix if present
	t = strings.TrimSuffix(t, "[]")

	// Extract base type name (handle types like varchar(255), numeric(10,2))
	if idx := strings.Index(t, "("); idx != -1 {
		t = t[:idx]
	}

	// Strip pg_catalog prefix if present
	t = strings.TrimPrefix(t, "pg_catalog.")

	return builtInTypes[t]
}

// IsTextLikeType checks if a type is a text-like type (text, varchar, char, etc.)
// This is used to determine if type conversions need explicit USING clauses
func IsTextLikeType(typeName string) bool {
	// Normalize the type name for comparison
	t := strings.ToLower(typeName)

	// Strip array suffix if present
	t = strings.TrimSuffix(t, "[]")

	// Check for text-like types
	switch {
	case t == "text":
		return true
	case t == "varchar" || strings.HasPrefix(t, "varchar(") || t == "character varying" || strings.HasPrefix(t, "character varying("):
		return true
	case t == "char" || strings.HasPrefix(t, "char(") || t == "character" || strings.HasPrefix(t, "character("):
		return true
	case t == "bpchar":
		return true
	}

	return false
}

// convertAnyArrayToIn converts PostgreSQL's "column = ANY (ARRAY[...])" format
// to the more readable "column IN (...)" format.
//
// Semantically-significant type casts are preserved to ensure:
// - Custom types (enums, domains) are properly qualified (e.g., 'value'::public.my_enum)
// - Output matches pg_dump's format exactly
// - Comparison between desired and current states is accurate
//
// The redundant "::text" cast PostgreSQL adds to varchar literals on a catalog
// round-trip is stripped (see stripRedundantTextCast), since it carries no
// meaning and only differs by how the predicate reached the catalog.
//
// Example transformations:
//   - "status = ANY (ARRAY['active'::public.status_type])" → "status IN ('active'::public.status_type)"
//   - "gender = ANY (ARRAY['M'::text, 'F'::text])" → "gender IN ('M'::text, 'F'::text)"
//   - "(col = ANY (ARRAY[...])) AND (other)" → "(col IN (...)) AND (other)"
//   - "col::text = ANY (ARRAY['a'::varchar]::text[])" → "col::text IN ('a'::varchar)"
//
// PostgreSQL stores the same IN-list predicate on a varchar column two equivalent
// ways depending on how it was written, and these must canonicalize identically
// to avoid a perpetual spurious diff (issue #473):
//   - array-level cast: "col::text = ANY ((ARRAY['a'::varchar])::text[])"   (wrapping paren + array cast)
//   - element-level:    "col::text = ANY (ARRAY[('a'::varchar)::text])"      (cast on each element)
//
// Both collapse to "col::text IN ('a'::varchar)".
func convertAnyArrayToIn(expr string) string {
	const anyMarker = " = ANY ("
	idx := strings.Index(expr, anyMarker)
	if idx == -1 {
		return expr
	}

	// Extract the part before the marker (column name with possible leading content)
	prefix := expr[:idx]

	// Position right after " = ANY (".
	pos := idx + len(anyMarker)

	// The array may be wrapped in an extra paren with a cast applied to the whole
	// array, e.g. "(ARRAY[...])::text[]". Skip that paren so the wrapped and
	// element-level forms are handled the same way.
	arrayWrapped := false
	if pos < len(expr) && expr[pos] == '(' {
		arrayWrapped = true
		pos++
	}

	const arrayPrefix = "ARRAY["
	if !strings.HasPrefix(expr[pos:], arrayPrefix) {
		return expr
	}
	startIdx := pos + len(arrayPrefix)

	// Find the closing "]" for ARRAY[...]
	arrayEnd := findArrayClose(expr, startIdx)
	if arrayEnd == -1 {
		return expr
	}

	// Extract array contents
	arrayContents := expr[startIdx:arrayEnd]

	// Find the closing ")" for ANY(...). Any cast applied to the whole array
	// (e.g. "::text[]") sits between "]" and that ")" and is redundant once the
	// predicate is rendered as IN (...), so it is dropped.
	closeParenIdx := arrayEnd + 1
	for closeParenIdx < len(expr) && expr[closeParenIdx] != ')' {
		closeParenIdx++
	}
	if closeParenIdx >= len(expr) {
		return expr // No closing paren found
	}
	if arrayWrapped {
		// The ")" just found closes the wrapping paren, not ANY(...). Skip past
		// the optional "::type[]" cast to the real closing ")".
		closeParenIdx++
		for closeParenIdx < len(expr) && expr[closeParenIdx] != ')' {
			closeParenIdx++
		}
		if closeParenIdx >= len(expr) {
			return expr
		}
	}

	// Everything after the closing ")" is the suffix
	suffix := expr[closeParenIdx+1:]

	// Split values, stripping the redundant "::text" cast PostgreSQL adds when a
	// varchar IN-list round-trips through the catalog.
	values := strings.Split(arrayContents, ", ")
	var cleanValues []string
	for _, val := range values {
		cleanValues = append(cleanValues, stripRedundantTextCast(strings.TrimSpace(val)))
	}

	// Return converted format: "prefix IN (values)suffix"
	return fmt.Sprintf("%s IN (%s)%s", prefix, strings.Join(cleanValues, ", "), suffix)
}

var (
	// parenTextCastRe matches the parenthesized element form a varchar IN-list
	// takes after a catalog round-trip: "('x'::character varying)::text".
	parenTextCastRe = regexp.MustCompile(`^\((.*::(?:character varying|varchar))\)::text$`)
	// chainedTextCastRe matches the chained form: "'x'::character varying::text".
	chainedTextCastRe = regexp.MustCompile(`::(character varying|varchar)::text\b`)
)

// stripRedundantTextCast removes the redundant "::text" cast PostgreSQL adds when
// a varchar IN-list value is round-tripped through the catalog, so the element
// form ("('x'::character varying)::text") and the chained form
// ("'x'::character varying::text") both collapse to "'x'::character varying".
func stripRedundantTextCast(val string) string {
	if m := parenTextCastRe.FindStringSubmatch(val); m != nil {
		return m[1]
	}
	return chainedTextCastRe.ReplaceAllString(val, "::$1")
}

// findArrayClose finds the position of the closing "]" for an ARRAY literal,
// handling nested brackets and quoted strings properly.
// Returns the position of the "]" that closes the ARRAY.
func findArrayClose(expr string, startIdx int) int {
	bracketDepth := 1 // We're already inside ARRAY[
	inQuote := false

	for i := startIdx; i < len(expr); i++ {
		ch := expr[i]

		if inQuote {
			if ch == '\'' {
				// Check for escaped quote ''
				if i+1 < len(expr) && expr[i+1] == '\'' {
					i++ // Skip escaped quote
					continue
				}
				inQuote = false
			}
			continue
		}

		switch ch {
		case '\'':
			inQuote = true
		case '[':
			bracketDepth++
		case ']':
			bracketDepth--
			if bracketDepth == 0 {
				// Found the closing ] for the ARRAY
				return i
			}
		}
	}

	return -1 // Not found
}

// stripInheritedIdentity removes the identity marker from partition columns
// that inherit it from their parent (PG17+ propagates attidentity to every
// partition). The identity is the parent's: DETACH PARTITION strips it from
// the child and ATTACH PARTITION rejects a child that carries one of its own,
// so a plan that attaches a standalone table must not add it first. Parents
// outside the schema are not visible here and are left alone. (#639)
//
// Which columns carry identity is read for every table before any is cleared:
// in a root → partition → sub-partition hierarchy the middle table is both a
// child and a parent, and clearing it first would hide the identity its own
// partitions inherit, so the result would depend on map iteration order.
func stripInheritedIdentity(schema *Schema) {
	identity := make(map[string]map[string]bool, len(schema.Tables))
	for name, table := range schema.Tables {
		columns := make(map[string]bool)
		for _, column := range table.Columns {
			if column.Identity != nil {
				columns[column.Name] = true
			}
		}
		identity[name] = columns
	}
	for _, table := range schema.Tables {
		if table.PartitionOf == "" || (table.PartitionOfSchema != "" && table.PartitionOfSchema != schema.Name) {
			continue
		}
		parentIdentity, visible := identity[table.PartitionOf]
		if !visible {
			continue
		}
		for _, column := range table.Columns {
			if parentIdentity[column.Name] {
				column.Identity = nil
			}
		}
	}
}

// NormalizeTypeName maps a type name to the canonical spelling that function
// parameter and return types use after normalization (timestamp without time
// zone -> timestamp, character varying -> varchar, ...), so a reference that
// must match a function signature by argument types can be built from a
// format_type rendering such as a range's subtype.
func NormalizeTypeName(typeName string) string {
	return normalizePostgreSQLType(typeName)
}
