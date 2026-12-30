// Package postgres provides PostgreSQL functionality for desired state management.
// This file defines the interface for desired state providers (embedded or external databases).
package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pgplex/pgschema/cmd/util"
)

// DesiredStateProvider is an interface that abstracts the desired state database provider.
// It can be implemented by either embedded PostgreSQL or an external database connection.
type DesiredStateProvider interface {
	// GetConnectionDetails returns connection details for IR inspection
	// Returns: host, port, database, username, password
	GetConnectionDetails() (string, int, string, string, string)

	// GetSchemaName returns the actual schema name to inspect.
	// For embedded postgres: returns the temporary schema name (pgschema_tmp_*)
	// For external database: returns the temporary schema name (pgschema_tmp_*)
	GetSchemaName() string

	// ApplySchema applies the desired state SQL to a schema.
	// For embedded postgres: resets the schema (drop/recreate)
	// For external database: creates temporary schema with timestamp suffix
	//
	// Supply ir.DataLoadSettings to load managed rows. This pins the session
	// settings; an empty string leaves them as the plan database has them.
	// INSERTs go to the temporary schema or fail either way.
	ApplySchema(ctx context.Context, schema string, sql string, dataSettings string) error

	// Stop performs cleanup.
	// For embedded postgres: stops instance and removes temp directory
	// For external database: drops temporary schema (best effort) and closes connection
	Stop() error
}

// GenerateTempSchemaName creates a unique temporary schema name for plan operations.
// The format is: pgschema_tmp_YYYYMMDD_HHMMSS_RRRRRRRR
// where RRRRRRRR is a random 8-character hex string for uniqueness.
// The "_tmp_" marker makes it distinctive and prevents accidental matching with user schemas.
//
// Example: pgschema_tmp_20251030_154501_a3f9d2e1
//
// Panics if random number generation fails (indicates serious system issue).
func GenerateTempSchemaName() string {
	timestamp := time.Now().Format("20060102_150405")

	// Add random suffix for uniqueness (4 bytes = 8 hex characters)
	randomBytes := make([]byte, 4)
	if _, err := rand.Read(randomBytes); err != nil {
		// If crypto/rand fails, something is seriously wrong with the system
		panic(fmt.Sprintf("failed to generate random schema name: %v", err))
	}
	randomSuffix := hex.EncodeToString(randomBytes)

	return fmt.Sprintf("pgschema_tmp_%s_%s", timestamp, randomSuffix)
}

// stripSchemaQualifications removes schema qualifications from SQL statements for the specified target schema.
//
// Purpose:
// When applying user-provided SQL to temporary schemas during the plan command, we need to ensure
// that objects are created in the temporary schema (e.g., pgschema_tmp_20251030_154501_123456789)
// rather than in explicitly qualified schemas. PostgreSQL's search_path only affects unqualified
// object names - explicit schema qualifications always override search_path.
//
// Input SQL Sources:
// - pgschema dump command produces schema-agnostic output (no schema qualifications for target schema)
// - Users may manually edit SQL files and add schema qualifications (e.g., public.table)
// - Users may provide SQL from other sources that contains schema qualifications
//
// Behavior:
// This function strips schema qualifications ONLY for the target schema (specified by schemaName),
// while preserving qualifications for other schemas. This allows:
// 1. Target schema objects to be created in temporary schemas via search_path
// 2. Cross-schema references to be preserved correctly
//
// Examples:
// When target schema is "public":
// - public.employees -> employees (stripped - will use search_path)
// - "public".employees -> employees (stripped - handles quoted identifiers)
// - public."employees" -> "employees" (stripped - preserves quoted object names)
// - other_schema.users -> other_schema.users (preserved - cross-schema reference)
//
// It handles both quoted and unquoted schema names:
// - public.table -> table
// - "public".table -> table
// - public."table" -> "table"
// - "public"."table" -> "table"
//
// Only qualifications matching the specified schemaName are stripped.
// All other schema qualifications are preserved as intentional cross-schema references.
func stripSchemaQualifications(sql string, schemaName string) string {
	if schemaName == "" || !strings.Contains(sql, schemaName) {
		return sql
	}

	// Split SQL into dollar-quoted and non-dollar-quoted segments.
	// Schema qualifiers inside function/procedure bodies (dollar-quoted blocks)
	// must be preserved — the user may need them when search_path doesn't include
	// the function's schema (e.g., SET search_path = ''). (Issue #354)
	//
	// To avoid type-identity mismatches between stripped parameter types and
	// unstripped body references (Issue #399), callers should disable function
	// body validation with SET check_function_bodies = off before executing
	// the resulting SQL.
	//
	// String literals and comments are left alone too, so that a schema prefix
	// inside a string constant is not stripped (Issue #371):
	// has_scope('s.manage') must NOT become has_scope('manage').
	return mapSQLCode(sql, func(code string) string {
		return stripSchemaQualificationsFromText(code, schemaName)
	})
}

// skipStringOrComment returns the index just past the single-quoted string
// literal or SQL comment that starts at text[i], or i when none starts there.
// A string or block comment that is not closed runs to the end of text.
//
// These follow PostgreSQL's lexer (scan.l), because a span read wrongly here
// shifts every quote after it, to the end of the text:
//   - a string goes on after its closing quote when the next quote is on a later
//     line ('a'<newline>'b' is one literal), and an escape string stays one;
//   - a line comment ends at a line feed or a carriage return;
//   - block comments nest.
func skipStringOrComment(text string, i int) int {
	ch := text[i]

	// Start of single-quoted string literal
	if ch == '\'' {
		// E'...' is an escape string unless the E ends a longer identifier
		// (bytes >= 0x80 are identifier characters too).
		escapeString := i > 0 && (text[i-1] == 'E' || text[i-1] == 'e') &&
			(i < 2 || !isIdentChar(text[i-2]))
		for {
			i++ // skip opening quote
			closed := false
			for i < len(text) && !closed {
				if escapeString && text[i] == '\\' {
					i = min(i+2, len(text)) // skip the backslash and the character it escapes
				} else if text[i] == '\'' {
					if i+1 < len(text) && text[i+1] == '\'' {
						i += 2 // skip escaped ''
					} else {
						i++ // skip closing quote
						closed = true
					}
				} else {
					i++
				}
			}
			next := stringContinuation(text, i)
			if !closed || next == -1 {
				return i
			}
			i = next
		}
	}

	// Start of line comment (--)
	if ch == '-' && i+1 < len(text) && text[i+1] == '-' {
		i = lineCommentEnd(text, i)
		if i < len(text) {
			i++ // skip the newline
		}
		return i
	}

	// Start of block comment (/* ... */)
	if ch == '/' && i+1 < len(text) && text[i+1] == '*' {
		i += 2
		for depth := 1; i < len(text) && depth > 0; {
			switch {
			case text[i] == '/' && i+1 < len(text) && text[i+1] == '*':
				depth++
				i += 2
			case text[i] == '*' && i+1 < len(text) && text[i+1] == '/':
				depth--
				i += 2
			default:
				i++
			}
		}
		return i
	}

	return i
}

// lineCommentEnd returns the index of the line feed or carriage return that
// ends the line comment starting at text[i], or len(text).
func lineCommentEnd(text string, i int) int {
	for i < len(text) && text[i] != '\n' && text[i] != '\r' {
		i++
	}
	return i
}

// stringContinuation returns the index of the quote that continues a string
// literal whose closing quote is just before text[i], or -1 when the literal
// ends there. Between the two quotes there may be whitespace and line comments
// only, with at least one line break (quotecontinue in scan.l).
func stringContinuation(text string, i int) int {
	newline := false
	for i < len(text) {
		switch ch := text[i]; {
		case ch == '\n' || ch == '\r':
			newline = true
			i++
		case ch == ' ' || ch == '\t' || ch == '\f' || ch == '\v':
			i++
		case ch == '-' && i+1 < len(text) && text[i+1] == '-':
			i = lineCommentEnd(text, i)
		case ch == '\'' && newline:
			return i
		default:
			return -1
		}
	}
	return -1
}

// skipQuotedIdentifier returns the index just past the double-quoted identifier
// that starts at text[i]. One that is not closed runs to the end of text.
//
// A quote inside a quoted identifier is written as two quotes. They close one
// quoted span and open the next, so the identifier simply ends at the next quote.
func skipQuotedIdentifier(text string, i int) int {
	closing := strings.IndexByte(text[i+1:], '"')
	if closing == -1 {
		return len(text)
	}
	return i + closing + 2
}

// qualifyShadowedReferences points target-schema qualifiers of the objects
// the SQL creates whose names a pg_catalog type or function also has (catalogNames) at the
// temporary schema, instead of leaving them for stripSchemaQualifications.
//
// pg_catalog is implicitly first on every search_path, so stripping public.name
// down to name would make a parameter declared as the row type of a table
// called "name" resolve to pg_catalog.name instead (issue #701), and a partition
// key calling public.lower(x) call pg_catalog.lower. The objects
// all live in the temporary schema, and normalizeSchemaNames maps its name back
// to the target schema after inspection. Function bodies are left alone.
func qualifyShadowedReferences(sqlText, schemaName, tempSchema string, catalogNames map[string]bool) string {
	if schemaName == "" || tempSchema == "" || !strings.Contains(sqlText, schemaName) {
		return sqlText
	}
	shadowed := make(map[string]bool)
	for name := range extractCreatedObjectNames(stripSchemaQualifications(sqlText, schemaName)) {
		if catalogNames[name] {
			shadowed[name] = true
		}
	}
	if len(shadowed) == 0 {
		return sqlText
	}

	sr := getSchemaRegexes(schemaName)
	rewrite := func(re *regexp.Regexp, code string, objectGroup int, replacement string) string {
		return re.ReplaceAllStringFunc(code, func(match string) string {
			if !shadowed[foldIdentifier(re.FindStringSubmatch(match)[objectGroup])] {
				return match
			}
			return re.ReplaceAllString(match, replacement)
		})
	}
	quoted := `"` + tempSchema + `".$1`
	unquoted := `${1}"` + tempSchema + `".$2`
	return mapSQLCode(sqlText, func(code string) string {
		code = rewrite(sr.re1, code, 1, quoted)
		code = rewrite(sr.re2, code, 1, quoted)
		code = rewrite(sr.re3, code, 2, unquoted)
		return rewrite(sr.re4, code, 2, unquoted)
	})
}

// queryCatalogNames returns the names of the pg_catalog types and functions.
func queryCatalogNames(ctx context.Context, conn *sql.Conn) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT typname FROM pg_catalog.pg_type WHERE typnamespace = 'pg_catalog'::regnamespace
		UNION
		SELECT proname FROM pg_catalog.pg_proc WHERE pronamespace = 'pg_catalog'::regnamespace`)
	if err != nil {
		return nil, fmt.Errorf("failed to query pg_catalog names: %w", err)
	}
	defer rows.Close()
	names := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names[name] = true
	}
	return names, rows.Err()
}

// dollarQuotedSegment represents a segment of SQL text, either inside or outside a dollar-quoted block.
type dollarQuotedSegment struct {
	text   string
	quoted bool // true if this segment is inside dollar quotes (including the delimiters)
}

// splitDollarQuotedSegments splits SQL text into segments that are either inside or outside
// dollar-quoted blocks ($$...$$, $tag$...$tag$, etc.). This allows callers to process
// only the non-quoted parts while preserving function/procedure bodies verbatim.
//
// A tag opens a block only in code: inside a string literal, a double-quoted
// identifier or a comment it is ordinary text ('costs $$', "a $$ b", -- $$).
// A $ that continues an identifier (my$col$name, a$$) is part of its name.
func splitDollarQuotedSegments(sql string) []dollarQuotedSegment {
	var segments []dollarQuotedSegment

	pos := 0
	for pos < len(sql) {
		// Find the next dollar-quote opening tag
		tagStart, tagEnd := findDollarQuoteOpeningTag(sql[pos:])
		if tagStart == -1 {
			// No more dollar quotes — rest is unquoted
			segments = append(segments, dollarQuotedSegment{text: sql[pos:], quoted: false})
			break
		}

		openStart := pos + tagStart
		openEnd := pos + tagEnd
		tag := sql[openStart:openEnd]

		// Add the unquoted segment before this tag
		if openStart > pos {
			segments = append(segments, dollarQuotedSegment{text: sql[pos:openStart], quoted: false})
		}

		// Find the matching closing tag
		closeIdx := strings.Index(sql[openEnd:], tag)
		if closeIdx == -1 {
			// No closing tag — treat rest as quoted (unterminated)
			segments = append(segments, dollarQuotedSegment{text: sql[openStart:], quoted: true})
			pos = len(sql)
		} else {
			closeEnd := openEnd + closeIdx + len(tag)
			segments = append(segments, dollarQuotedSegment{text: sql[openStart:closeEnd], quoted: true})
			pos = closeEnd
		}
	}
	return segments
}

// dollarQuoteTag returns the PostgreSQL dollar-quote tag at the start of text,
// or "" when there is none: $$, or $name$ where the name starts with a letter,
// an underscore or a byte >= 0x80 and continues with those and digits
// (dolq_start and dolq_cont in scan.l). A name cannot start with a digit, so a
// parameter reference such as $1 is no tag. Bytes are looked at one by one, as
// the lexer does, so a tag need not be valid UTF-8.
func dollarQuoteTag(text string) string {
	if text == "" || text[0] != '$' {
		return ""
	}
	for i := 1; i < len(text); i++ {
		ch := text[i]
		switch {
		case ch == '$':
			return text[:i+1]
		case isIdentStart(ch):
		case ch >= '0' && ch <= '9' && i > 1:
		default:
			return ""
		}
	}
	return ""
}

// findDollarQuoteOpeningTag returns the [start, end) byte range of the first
// dollar-quote tag in text that is outside string literals, double-quoted
// identifiers and comments, or -1, -1 when there is none. Strings, quoted
// identifiers and comments follow the rules of mapSQLCode.
//
// A $ that continues an unquoted identifier starts no tag. In PostgreSQL's
// lexer (ident_start and ident_cont in scan.l) an identifier starts with a
// letter, an underscore or a byte >= 0x80 and continues with those, digits and
// $. A run of such characters is an identifier only if its first one may start
// it: a$$ and my$col are identifiers, while in $1$$ and 1$$ a parameter or a
// number ends before the $.
//
// Only text itself is looked at, so a tag at its very start opens a block
// whatever came before text.
//
// Limitation: a number whose exponent follows a bare decimal point (1.e5$$) is
// taken for the identifier e5$$.
func findDollarQuoteOpeningTag(text string) (start, end int) {
	// runStart is where the run of identifier characters that text[i-1] ends
	// began, or -1 when text[i-1] is not one.
	runStart := -1
	for i := 0; i < len(text); {
		ch := text[i]
		if isIdentChar(ch) {
			inIdentifier := runStart >= 0 && isIdentStart(text[runStart])
			if ch == '$' && !inIdentifier {
				if tag := dollarQuoteTag(text[i:]); tag != "" {
					return i, i + len(tag)
				}
			}
			if runStart == -1 {
				runStart = i
			}
			i++
			continue
		}
		runStart = -1
		if ch == '"' {
			i = skipQuotedIdentifier(text, i)
		} else if next := skipStringOrComment(text, i); next > i {
			i = next
		} else {
			i++
		}
	}
	return -1, -1
}

// schemaRegexes holds compiled regexes for a specific schema name, avoiding
// recompilation on every call to stripSchemaQualificationsFromText.
type schemaRegexes struct {
	re1 *regexp.Regexp // "schema"."object"
	re2 *regexp.Regexp // "schema".object
	re3 *regexp.Regexp // schema."object"
	re4 *regexp.Regexp // schema.object
}

var (
	schemaRegexCache   = make(map[string]*schemaRegexes)
	schemaRegexCacheMu sync.Mutex
)

func getSchemaRegexes(schemaName string) *schemaRegexes {
	schemaRegexCacheMu.Lock()
	defer schemaRegexCacheMu.Unlock()
	if cached, ok := schemaRegexCache[schemaName]; ok {
		return cached
	}
	escapedSchema := regexp.QuoteMeta(schemaName)
	// Patterns 1-2: quoted schema ("schema".object / "schema"."object")
	// The leading " already prevents suffix matching.
	// Patterns 3-4: unquoted schema (schema.object / schema."object")
	// Use a capture group for the optional non-identifier prefix so we can
	// preserve it in replacement without the match[0] ambiguity at ^.
	// The character class [^a-zA-Z0-9_$"] ensures the schema name isn't a
	// suffix of a longer identifier (e.g., schema "s" won't match "sales").
	sr := &schemaRegexes{
		re1: regexp.MustCompile(fmt.Sprintf(`"%s"\.(\"[^"]+\")`, escapedSchema)),
		re2: regexp.MustCompile(fmt.Sprintf(`"%s"\.([a-zA-Z_][a-zA-Z0-9_$]*)`, escapedSchema)),
		re3: regexp.MustCompile(fmt.Sprintf(`(^|[^a-zA-Z0-9_$"])%s\.(\"[^"]+\")`, escapedSchema)),
		re4: regexp.MustCompile(fmt.Sprintf(`(^|[^a-zA-Z0-9_$"])%s\.([a-zA-Z_][a-zA-Z0-9_$]*)`, escapedSchema)),
	}
	schemaRegexCache[schemaName] = sr
	return sr
}

// stripSchemaQualificationsFromText performs the actual schema qualification stripping on a text segment.
// It handles 4 cases:
// 1. unquoted_schema.unquoted_object  -> unquoted_object
// 2. unquoted_schema."quoted_object"  -> "quoted_object"
// 3. "quoted_schema".unquoted_object  -> unquoted_object
// 4. "quoted_schema"."quoted_object"  -> "quoted_object"
func stripSchemaQualificationsFromText(text string, schemaName string) string {
	sr := getSchemaRegexes(schemaName)

	result := text
	// Apply in order: quoted schema first to avoid double-matching
	result = sr.re1.ReplaceAllString(result, "$1")
	result = sr.re2.ReplaceAllString(result, "$1")
	// For patterns 3 and 4, $1 is the prefix (boundary char or empty at ^),
	// $2 is the object name — preserve the prefix and keep only the object.
	result = sr.re3.ReplaceAllString(result, "${1}${2}")
	result = sr.re4.ReplaceAllString(result, "${1}${2}")

	return result
}

var (
	// functionBodyPrefixRe matches unquoted SQL ending in the AS keyword, i.e. the text
	// right before a dollar-quoted function/procedure body (as opposed to a DO block,
	// a COMMENT ... IS $$...$$ or a dollar-quoted string constant). Comments may sit
	// between AS and the opening dollar quote.
	functionBodyPrefixRe = regexp.MustCompile(`(?is)\bAS\s*(?:(?:--[^\n]*\n|/\*.*?\*/)\s*)*$`)

	// createdObjectRe captures the name of each schema-level object a CREATE statement
	// defines. It runs on SQL whose target-schema qualifiers were already stripped,
	// except on shadowed names, which keep a temp-schema qualifier (issue #701).
	createdObjectRe = regexp.MustCompile(`(?i)\bCREATE\s+(?:OR\s+REPLACE\s+)?(?:UNLOGGED\s+|RECURSIVE\s+)?` +
		`(?:TABLE|VIEW|MATERIALIZED\s+VIEW|FUNCTION|PROCEDURE|AGGREGATE|TYPE|DOMAIN|SEQUENCE)\s+` +
		`(?:IF\s+NOT\s+EXISTS\s+)?(?:(?:"[^"]+"|[a-zA-Z_][a-zA-Z0-9_$]*)\s*\.\s*)?("[^"]+"|[a-zA-Z_][a-zA-Z0-9_$]*)`)
)

// extractCreatedObjectNames returns the names of the objects created by the given SQL,
// folded the way PostgreSQL folds them (unquoted names lowercased, quotes removed).
func extractCreatedObjectNames(sql string) map[string]bool {
	names := make(map[string]bool)
	for _, seg := range splitDollarQuotedSegments(sql) {
		if seg.quoted {
			continue
		}
		for _, m := range createdObjectRe.FindAllStringSubmatch(seg.text, -1) {
			names[foldIdentifier(m[1])] = true
		}
	}
	return names
}

func foldIdentifier(ident string) string {
	if strings.HasPrefix(ident, `"`) {
		return strings.Trim(ident, `"`)
	}
	return strings.ToLower(ident)
}

// qualifyFunctionBodiesWithTempSchema points target-schema qualifiers inside
// dollar-quoted function/procedure bodies at the temporary schema.
//
// stripSchemaQualifications leaves bodies untouched (issue #354), and
// check_function_bodies = off keeps CREATE FUNCTION from validating them. But a
// LANGUAGE sql function is inlined whenever a later statement plans an expression
// calling it (CREATE MATERIALIZED VIEW, an expression index, ...), and the body's
// public.some_table then fails to resolve because some_table lives in the temporary
// schema (issue #596). Qualifiers stay qualified, so bodies that run with an empty
// search_path keep working, and normalizeSchemaNames maps the temporary schema name
// back to the target schema after inspection, so the inspected body is unchanged.
//
// When objects is nil every qualifier is rewritten; this is right when everything of
// the target schema lives in the temporary schema (embedded postgres, which also
// installs the target schema's extensions there). Otherwise only qualifiers of the
// named objects are rewritten, so references to things that really live in the
// target schema of an external plan database (e.g. public.unaccent) are preserved.
func qualifyFunctionBodiesWithTempSchema(sql, schemaName, tempSchema string, objects map[string]bool) string {
	if schemaName == "" || tempSchema == "" || !strings.Contains(sql, schemaName) {
		return sql
	}

	sr := getSchemaRegexes(schemaName)
	rewrite := func(re *regexp.Regexp, body string, objectGroup int, replacement string) string {
		return re.ReplaceAllStringFunc(body, func(match string) string {
			if objects != nil && !objects[foldIdentifier(re.FindStringSubmatch(match)[objectGroup])] {
				return match
			}
			return re.ReplaceAllString(match, replacement)
		})
	}

	segments := splitDollarQuotedSegments(sql)
	var result strings.Builder
	result.Grow(len(sql))
	for i, seg := range segments {
		if !seg.quoted || i == 0 || !functionBodyPrefixRe.MatchString(segments[i-1].text) {
			result.WriteString(seg.text)
			continue
		}
		body := seg.text
		// Preserve the qualifier's quoting so the round trip through
		// normalizeSchemaNames reproduces the original text.
		quoted := `"` + tempSchema + `".$1`
		unquoted := "${1}" + tempSchema + ".$2"
		body = rewrite(sr.re1, body, 1, quoted)
		body = rewrite(sr.re2, body, 1, quoted)
		body = rewrite(sr.re3, body, 2, unquoted)
		body = rewrite(sr.re4, body, 2, unquoted)
		result.WriteString(body)
	}
	return result.String()
}

// replaceSchemaInSearchPath replaces the target schema name in SET search_path clauses
// within function/procedure definitions.
//
// Purpose:
// When functions or procedures have SET search_path = public, pg_temp (or similar),
// PostgreSQL uses that search_path during function body validation (for SQL-language functions)
// and execution. When applying to a temporary schema, we need to replace the target schema
// in these clauses so that table references in function bodies can be resolved.
//
// Example (when target schema is "public" and temp schema is "pgschema_tmp_xxx"):
//
//	SET search_path = public, pg_temp  ->  SET search_path = "pgschema_tmp_xxx", pg_temp
//	SET search_path TO public          ->  SET search_path TO "pgschema_tmp_xxx"
//
// This handles both = and TO syntax, quoted and unquoted schema names (case-insensitive),
// and preserves other schemas in the comma-separated list.
//
// Outside dollar-quoted blocks only code is rewritten: string literals and comments
// are left alone, so data that happens to hold these words is not changed. That
// includes a function body written as a string literal (AS 'begin ... end'), which
// stripSchemaQualifications leaves alone as well. A string literal in the list
// itself (SET search_path = 'a', public) is kept and the schemas around it are
// still replaced; a comment counts as whitespace.
//
// Limitations:
//   - A dollar-quoted block is rewritten whole, its strings and comments included, so
//     a SET search_path inside a $$-quoted function body (e.g., dynamic SQL) is also
//     rewritten. In practice this is not an issue because such usage is extremely rare,
//     and the round-trip through database inspection and normalizeSchemaNames restores
//     the original schema name.
//   - When targetSchema is "public", replacing it removes "public" from the function's
//     search_path. If the function body references extension objects installed in "public"
//     (e.g., citext), they may not be found. Most extension objects (uuid, jsonb, etc.) live
//     in pg_catalog which is always searched, so this is rarely an issue in practice.
func replaceSchemaInSearchPath(sql string, targetSchema, tempSchema string) string {
	if targetSchema == "" || tempSchema == "" {
		return sql
	}

	replacement := fmt.Sprintf(`"%s"`, tempSchema)

	// Pattern: SET search_path = ... or SET search_path TO ...
	// We match the entire SET search_path clause and replace the target schema within it.
	searchPathPattern := regexp.MustCompile(`(?i)(SET\s+search_path\s*(?:=|TO)\s*)([^\n;]+)`)

	// Pattern to detect trailing function body start in the captured value.
	// When SET search_path and the body are on the same line, the value regex captures both.
	// Handles both AS $$ (dollar-quoted) and BEGIN ATOMIC (SQL-standard, PG14+) syntax.
	bodyStartPattern := regexp.MustCompile(`(?i)\s+(?:AS\s|BEGIN\s+ATOMIC\b)`)

	// rewrite replaces the target schema in the search_path clauses of text. The
	// clauses and the items of their lists are looked for in view, which has the
	// same offsets as text: text itself, or text with its string literals and
	// comments blanked.
	rewrite := func(text, view string) string {
		var out strings.Builder
		out.Grow(len(text))
		copied := 0 // text[:copied] is in out
		for _, loc := range searchPathPattern.FindAllStringSubmatchIndex(view, -1) {
			// Separate the search_path value from any trailing function body start
			start, end := loc[4], loc[5]
			if asLoc := bodyStartPattern.FindStringIndex(view[start:end]); asLoc != nil {
				end = start + asLoc[0]
			}

			// Tokenize the comma-separated search_path list and replace matching schemas.
			// This avoids regex pitfalls with quoted identifiers (e.g., "PUBLIC" should not
			// be matched by a case-insensitive unquoted pattern for "public").
			for _, token := range strings.Split(view[start:end], ",") {
				trimmed := strings.TrimSpace(token)
				var matches bool
				if len(trimmed) >= 2 && strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) {
					// Quoted identifier: case-sensitive exact match.
					// "public" matches targetSchema "public", but "PUBLIC" does not
					// (in PostgreSQL, quoted identifiers preserve case).
					matches = trimmed[1:len(trimmed)-1] == targetSchema
				} else {
					// Unquoted identifier: case-insensitive match.
					// PostgreSQL folds unquoted identifiers to lowercase.
					matches = strings.EqualFold(trimmed, targetSchema)
				}
				if matches {
					at := start + strings.Index(token, trimmed)
					out.WriteString(text[copied:at])
					out.WriteString(replacement)
					copied = at + len(trimmed)
				}
				start += len(token) + 1 // the token and its comma
			}
		}
		out.WriteString(text[copied:])
		return out.String()
	}

	var result strings.Builder
	result.Grow(len(sql))
	for _, seg := range splitDollarQuotedSegments(sql) {
		if seg.quoted {
			result.WriteString(rewrite(seg.text, seg.text))
		} else {
			result.WriteString(rewrite(seg.text, blankStringsAndComments(seg.text)))
		}
	}
	return result.String()
}

// blankStringsAndComments returns text with every string literal overwritten by
// quote characters and every comment by spaces. Length and line breaks are
// kept, so offsets into the result are offsets into text.
//
// A pattern run on the result sees a string literal as one opaque item, whatever
// it holds, and a comment as whitespace.
func blankStringsAndComments(text string) string {
	out := []byte(text)
	for i := 0; i < len(text); {
		if text[i] == '"' {
			i = skipQuotedIdentifier(text, i)
			continue
		}
		end := skipStringOrComment(text, i)
		if end == i {
			i++
			continue
		}
		fill := byte(' ')
		if text[i] == '\'' {
			fill = '\''
		}
		for ; i < end; i++ {
			if out[i] != '\n' && out[i] != '\r' {
				out[i] = fill
			}
		}
	}
	return string(out)
}

var schemaKeyword = regexp.MustCompile(`(?i)\bschema\b`)

// replaceSchemaInDefaultPrivileges replaces schema names in ALTER DEFAULT PRIVILEGES statements.
// This is needed because stripSchemaQualifications only handles "schema.object" patterns,
// not "IN SCHEMA <schema>" clauses used by ALTER DEFAULT PRIVILEGES.
//
// Example:
//
//	ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO app_user;
//
// becomes:
//
//	ALTER DEFAULT PRIVILEGES IN SCHEMA pgschema_tmp_xxx GRANT SELECT ON TABLES TO app_user;
//
// This ensures default privileges are created in the temporary schema where we can inspect them.
//
// Outside dollar-quoted blocks only code is rewritten: string literals and comments
// are left alone, a function body written as a string literal included. A
// dollar-quoted block is rewritten whole.
func replaceSchemaInDefaultPrivileges(sql string, targetSchema, tempSchema string) string {
	if targetSchema == "" || tempSchema == "" {
		return sql
	}

	// Keep the historical rewrite of dollar-quoted bodies. For SQL outside
	// them, scan identifiers so that comments can separate the keywords and
	// quotes, punctuation and case in a schema name are significant.
	escaped := regexp.QuoteMeta(targetSchema)
	bodyPattern := regexp.MustCompile(`(?i)(IN\s+SCHEMA\s+)(?:"` + escaped + `"|` + escaped + `\b)`)
	quoted := quoteIdent(tempSchema)
	var result strings.Builder
	result.Grow(len(sql))
	for _, seg := range splitDollarQuotedSegments(sql) {
		if seg.quoted {
			result.WriteString(bodyPattern.ReplaceAllString(seg.text, "${1}"+quoted))
			continue
		}
		if !schemaKeyword.MatchString(seg.text) {
			result.WriteString(seg.text)
			continue
		}
		tokens := tokenize(maskNonCode(seg.text))
		last := 0
		for i := 0; i+2 < len(tokens); i++ {
			if !tokens[i].isKeyword("in") || !tokens[i+1].isKeyword("schema") {
				continue
			}
			for i += 2; i < len(tokens); i += 2 {
				name := tokens[i]
				if name.text == targetSchema {
					result.WriteString(seg.text[last:name.pos])
					result.WriteString(quoted)
					last = name.end
				}
				if i+1 == len(tokens) || !tokens[i+1].isKeyword(",") {
					break
				}
			}
		}
		result.WriteString(seg.text[last:])
	}
	return result.String()
}

// prepareDataLoad runs the row settings, if any, on the same connection that
// will load the schema files, and keeps the rows of the files in the temporary
// schema. Rows are loaded whether or not a table is listed under [data], so
// that part does not depend on the settings.
func prepareDataLoad(ctx context.Context, conn *sql.Conn, sqlText, schema, tempSchema, settings string) (string, error) {
	if settings != "" {
		if _, err := util.ExecContextWithLogging(ctx, conn, settings, "set session settings for desired state"); err != nil {
			return "", fmt.Errorf("failed to set session settings for desired state: %w", err)
		}
	}
	return qualifyWriteTargets(sqlText, schema, tempSchema), nil
}

// qualifyWriteTargets prevents a missing or late CREATE TABLE from sending
// rows to a table on the fallback search path, or from changing the rows of
// one: it names the temporary schema in the target of every INSERT, UPDATE,
// DELETE, MERGE, TRUNCATE and COPY. Keep explicit references to other schemas
// and SQL inside strings or dollar-quoted bodies unchanged.
//
// A statement inside a CREATE statement (a BEGIN ATOMIC body, a rule) writes
// nothing while loading, and may name a table of another schema that only the
// search path finds. Its bare names are left to the search path.
func qualifyWriteTargets(sqlText, schema, tempSchema string) string {
	if tempSchema == "" {
		return sqlText
	}
	// Masking preserves offsets. Comments count as whitespace, and quoted
	// identifiers remain intact even if they contain INSERT INTO themselves.
	code := maskNonCode(sqlText)
	quoted := quoteIdent(tempSchema)
	definitions := createStatementSpans(code)
	var out strings.Builder
	last := 0
	for i := 0; i < len(code); {
		if code[i] == '"' {
			i = skipQuotedIdentifier(code, i)
			continue
		}
		target, list := writeTargetAfter(code, i)
		if target == -1 {
			i++
			continue
		}
		// One relation, or the list of them that TRUNCATE takes
		for i = target; ; i++ {
			i = skipSpace(code, i)
			if hasKeywordAt(code, i, "only") {
				i = skipSpace(code, i+len("only"))
				if i < len(code) && code[i] == '(' {
					i = skipSpace(code, i+1)
				}
			}
			first, end, ok := parseIdent(code, i)
			if !ok {
				break
			}
			start := i
			i = end
			dot := skipSpace(code, end)
			if dot < len(code) && code[dot] == '.' {
				// stripSchemaQualifications handles ordinary schema.table
				// references. A comment or spaces can separate the names.
				if first == schema {
					out.WriteString(sqlText[last:start])
					out.WriteString(quoted)
					last = end
				}
				if _, i, ok = parseIdent(code, dot+1); !ok {
					break
				}
			} else {
				for len(definitions) > 0 && definitions[0].end <= start {
					definitions = definitions[1:]
				}
				if len(definitions) == 0 || definitions[0].start > start {
					out.WriteString(sqlText[last:start])
					out.WriteString(quoted)
					out.WriteByte('.')
					last = start
				}
			}
			if !list {
				break
			}
			// name [ * ] or ONLY ( name ), then the comma before the next one
			if i = skipSpace(code, i); i < len(code) && (code[i] == ')' || code[i] == '*') {
				i = skipSpace(code, i+1)
			}
			if i == len(code) || code[i] != ',' {
				break
			}
		}
	}
	if last == 0 {
		return sqlText
	}
	out.WriteString(sqlText[last:])
	return out.String()
}

// writeTargetAfter returns where the relation starts that the statement at
// code[i] writes to, or -1 when no such statement starts there. list is true
// when the statement takes several relations.
//
// The key words are also privileges, actions, clauses and possible names of
// columns (GRANT UPDATE ON, ON UPDATE CASCADE, FOR UPDATE, DO UPDATE SET), so
// each statement is known by what only it has. INSERT, MERGE and DELETE have
// the key word that follows them, UPDATE has SET after its relation, and
// TRUNCATE and COPY stand only at the start of a statement. A statement that
// is read as one too many fails to load. One that is missed could write to
// the fallback search path.
func writeTargetAfter(code string, i int) (target int, list bool) {
	switch code[i] | 0x20 { // the letter in lower case
	case 'i':
		return afterKeywords(code, i, "insert", "into"), false
	case 'm':
		return afterKeywords(code, i, "merge", "into"), false
	case 'd':
		// SELECT delete FROM t reads a column
		switch wordBefore(code, i) {
		case "select", "distinct", "all", ",":
			return -1, false
		}
		return afterKeywords(code, i, "delete", "from"), false
	case 'u':
		if hasKeywordAt(code, i, "update") && isUpdateTarget(code, i+len("update")) {
			return i + len("update"), false
		}
	case 'c':
		if hasKeywordAt(code, i, "copy") && startsStatement(code, i) {
			return afterOptionalKeyword(code, i+len("copy"), "binary"), false
		}
	case 't':
		if hasKeywordAt(code, i, "truncate") && startsStatement(code, i) {
			return afterOptionalKeyword(code, i+len("truncate"), "table"), true
		}
	}
	return -1, false
}

// afterKeywords returns the index past the two key words when they start at
// code[i], or -1.
func afterKeywords(code string, i int, first, second string) int {
	if !hasKeywordAt(code, i, first) {
		return -1
	}
	if i = skipSpace(code, i+len(first)); !hasKeywordAt(code, i, second) {
		return -1
	}
	return i + len(second)
}

// afterOptionalKeyword returns the index past the key word when it is the
// next word from code[i], or i.
func afterOptionalKeyword(code string, i int, keyword string) int {
	if at := skipSpace(code, i); hasKeywordAt(code, at, keyword) {
		return at + len(keyword)
	}
	return i
}

// isUpdateTarget reports whether code[i:] reads as what follows the UPDATE of
// a statement: [ONLY] [(] name [)] [*] [[AS] alias] SET. Wherever else the
// word stands, SET follows it directly (DO UPDATE SET, ON UPDATE SET NULL,
// ALTER COLUMN update SET DEFAULT) or does not follow at all.
func isUpdateTarget(code string, i int) bool {
	i = skipSpace(code, i)
	if hasKeywordAt(code, i, "only") {
		if i = skipSpace(code, i+len("only")); i < len(code) && code[i] == '(' {
			i++
		}
	}
	if i = skipSpace(code, i); hasKeywordAt(code, i, "set") {
		return false
	}
	_, _, i, ok := parseQualifiedName(code, i)
	if !ok {
		return false
	}
	for i = skipSpace(code, i); i < len(code) && (code[i] == ')' || code[i] == '*'); {
		i = skipSpace(code, i+1)
	}
	if hasKeywordAt(code, i, "as") {
		i = skipSpace(code, i+len("as"))
	}
	if hasKeywordAt(code, i, "set") {
		return true
	}
	_, i, ok = parseIdent(code, i)
	return ok && hasKeywordAt(code, skipSpace(code, i), "set")
}

// startsStatement reports whether code[i] is at the start of the SQL or
// follows a semicolon.
func startsStatement(code string, i int) bool {
	before := wordBefore(code, i)
	return before == "" || before == ";"
}

// wordBefore returns the word or the punctuation character that ends before
// code[i], in lower case. At the start of code it is "".
func wordBefore(code string, i int) string {
	for i > 0 && strings.IndexByte(" \t\n\r\f\v", code[i-1]) >= 0 {
		i--
	}
	if i == 0 {
		return ""
	}
	start := i - 1
	for start > 0 && isIdentChar(code[start]) && isIdentChar(code[start-1]) {
		start--
	}
	return lowerASCII(code[start:i])
}

var beginAtomicRe = regexp.MustCompile(`(?i)\bBEGIN\s+ATOMIC\b`)

// createStatementSpans returns the CREATE statements of masked SQL, in order.
// The statements of a BEGIN ATOMIC body are part of the one that holds it.
func createStatementSpans(code string) []span {
	var creates []span
	inBody := false
	for _, statement := range splitStatementSpans(code) {
		first := skipSpace(code, statement.start)
		switch {
		case inBody:
			creates[len(creates)-1].end = statement.end
			inBody = !hasKeywordAt(code, first, "end")
		case hasKeywordAt(code, first, "create"):
			creates = append(creates, statement)
			inBody = beginAtomicRe.MatchString(code[statement.start:statement.end])
		}
	}
	return creates
}

// enhanceApplyError extracts the surrounding SQL context from a PostgreSQL error's
// position field to help the user locate the problematic statement in their schema files.
func enhanceApplyError(err error, sql string) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Position == 0 {
		return err
	}

	// PostgreSQL Position is 1-based character (not byte) offset
	runes := []rune(sql)
	pos := int(pgErr.Position) - 1
	if pos < 0 || pos >= len(runes) {
		return err
	}

	line := 1
	lineStart := 0
	for i := 0; i < pos; i++ {
		if runes[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	col := pos - lineStart + 1

	const contextLines = 3
	lines := strings.Split(sql, "\n")

	startLine := max(line-contextLines, 1)
	endLine := min(line+contextLines, len(lines))

	var snippet strings.Builder
	for i := startLine; i <= endLine; i++ {
		prefix := "  "
		if i == line {
			prefix = "> "
		}
		snippet.WriteString(fmt.Sprintf("%s%5d | %s\n", prefix, i, lines[i-1]))
	}

	return fmt.Errorf("%w\n\nError location (line %d, column %d):\n%s", err, line, col, snippet.String())
}

// droppedRelationMissing is how PostgreSQL reports a DROP of a relation that
// is not there. Unlike every other statement, it leaves the schema out.
var droppedRelationMissing = regexp.MustCompile(`^(table|sequence|view|materialized view|index|foreign table) ".*" does not exist$`)

// hintMissingTarget reports, with the error it gives the hint to, whether the
// error says that the temporary schema lacks an object. Only a statement whose
// target was named there fails so (qualifyWriteTargets, qualifyDDLTargets):
// the schema files change something they do not create, or not before.
func hintMissingTarget(err error, tempSchema string) (error, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || !slices.Contains([]string{"42P01", "42704", "42883"}, pgErr.Code) ||
		!strings.Contains(pgErr.Message, tempSchema) && !droppedRelationMissing.MatchString(pgErr.Message) {
		return err, false
	}
	return fmt.Errorf("%w\nHint: the schema files do not create this object before the statement that changes it. A statement about an object that names no schema means one of the schema files, never one that already exists in the plan database. Move the statement after the CREATE, or remove it", err), true
}

// hintOnSQLState appends hint when the error (or a wrapped error) is a
// PostgreSQL error whose SQLSTATE is one of codes.
func hintOnSQLState(err error, hint string, codes ...string) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	if slices.Contains(codes, pgErr.Code) {
		return fmt.Errorf("%w\nHint: %s", err, hint)
	}
	return err
}

// hintExtensionDependency appends hint to errors whose SQLSTATE indicates a
// missing type, function, operator, or operator class — the typical failure
// when the desired state depends on a PostgreSQL extension (e.g. btree_gist,
// citext, pgvector) that is not available in the plan database (issue #436).
// pgschema does not manage extension lifecycle, so the hint guides the user
// toward a plan database that has the extension installed.
//
// 42704 undefined_object: "type X does not exist", "data type X has no
// default operator class for access method gist"
// 42883 undefined_function: "function X does not exist", "operator does not exist"
func hintExtensionDependency(err error, hint string) error {
	return hintOnSQLState(err, hint, "42704", "42883")
}

// hintCrossSchemaReference appends hint to errors whose SQLSTATE indicates a
// missing schema or relation — the typical failure when desired-state SQL
// references objects in another schema (e.g. REFERENCES auth.users) that the
// plan database does not have (issues #122, #548).
//
// The [ignore] table of pgschema.toml can help when the referenced table is ignored and exists
// on the target DB: plan stubs ignored FK targets before apply (issue #548).
// If the table is missing entirely, users must still provide a manual stub or
// a plan database that already has the referenced objects.
//
// 3F000 invalid_schema_name: "schema \"auth\" does not exist"
// 42P01 undefined_table: "relation \"auth.users\" does not exist"
func hintCrossSchemaReference(err error, hint string) error {
	return hintOnSQLState(err, hint, "3F000", "42P01")
}
