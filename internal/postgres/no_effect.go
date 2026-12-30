package postgres

import (
	"slices"
	"strings"
)

// NoEffectKind names a kind of statement handled outside schema inspection.
type NoEffectKind string

const (
	// NoEffectOwner is ALTER <object> ... OWNER TO, for every kind of object:
	// ownership follows the pg_dump --no-owner model and is never compared
	// (issue #602). A language, a server or a publication is not in the
	// temporary schema, so the statement would change a real owner.
	NoEffectOwner NoEffectKind = "owner"
	// NoEffectGlobalDefaultPrivileges is ALTER DEFAULT PRIVILEGES without
	// IN SCHEMA: a database-wide default ACL, not schema-level state (issue #603).
	NoEffectGlobalDefaultPrivileges NoEffectKind = "global_default_privileges"
	// NoEffectRole includes role DDL, memberships, role metadata and
	// DROP/REASSIGN OWNED. Roles are cluster-wide: they are
	// declared under [cluster] in pgschema.toml and compared with the target's
	// catalogs, never read from the plan database (issue #627).
	NoEffectRole NoEffectKind = "role"
	// NoEffectSchema is a statement on a schema itself: its privileges, its
	// comment or its name. The schema file is loaded into a temporary schema,
	// so the statement would reach whatever schema of that name the plan
	// database has, and never the target's.
	NoEffectSchema NoEffectKind = "schema"
	// NoEffectDatabase is the same for a database: its privileges, its comment
	// and every ALTER DATABASE form but OWNER TO.
	NoEffectDatabase NoEffectKind = "database"
	// NoEffectPrivilege is a GRANT or REVOKE on a kind of object whose
	// privileges are never compared: a parameter or tablespace of the whole
	// cluster, or a language, foreign-data object or large object of the
	// database.
	NoEffectPrivilege NoEffectKind = "privilege"
	// NoEffectTablespace is a statement on a tablespace itself: CREATE, ALTER,
	// DROP, COMMENT and SECURITY LABEL. A tablespace belongs to the whole
	// cluster of the plan database.
	NoEffectTablespace NoEffectKind = "tablespace"
	// NoEffectSetRole is a statement that changes the role the session runs
	// as: SET ROLE, SET SESSION AUTHORIZATION and their RESET. A schema file is
	// only loaded into the plan database, so the switch never reaches the
	// target, and the statements after it fail there for lack of privileges on
	// the temporary schema.
	NoEffectSetRole NoEffectKind = "set_role"
)

// NoEffectStatement is a statement removed before loading the plan database.
type NoEffectStatement struct {
	Kind NoEffectKind
	SQL  string // statement text with whitespace collapsed, without the trailing ';'
	// RawSQL is populated only for database-wide default privileges. Parsing
	// needs the original identifiers and must not silently skip literals.
	// Use SQL for warnings since it omits potentially sensitive values.
	RawSQL string
	// Partial is set when only one action of the statement has no effect: an
	// OWNER TO sharing an ALTER TABLE with other actions. The rest still plans.
	Partial bool
}

// namedKinds are the objects a statement names from outside the temporary
// schema. On an external plan database such a statement changes a real schema,
// or any database in that cluster, the target included.
var namedKinds = map[string]NoEffectKind{"schema": NoEffectSchema, "database": NoEffectDatabase}

// namedKind returns the kind of the token if it is the SCHEMA or DATABASE
// keyword.
func namedKind(token sqlToken) NoEffectKind {
	if token.quoted {
		return ""
	}
	return namedKinds[token.text]
}

// afterName are the tokens that can follow the name of a relation in a GRANT
// or REVOKE. The object kinds are unreserved words, so ON schema TO reader is a
// grant on a table called schema, while ON SCHEMA app TO reader names a schema.
var afterName = map[string]bool{"to": true, "from": true, ",": true, ".": true}

// namedStatementKind reports whether the statement is about a schema or a
// database itself rather than an object inside the schema: GRANT, REVOKE,
// COMMENT and SECURITY LABEL on one, and ALTER of one. OWNER TO has its own
// kind, since pgschema.toml can manage it. A GRANT or REVOKE on any other kind
// of object that pgschema compares no privileges for is reported too.
func namedStatementKind(tokens []sqlToken) NoEffectKind {
	if isTablespaceStatement(tokens) {
		return NoEffectTablespace
	}
	switch {
	case tokens[0].isKeyword("alter"):
		// The name is one token, so OWNER is matched by position. A schema or
		// database called owner, and a setting such as SET app.owner TO, are
		// then told apart from the action.
		if len(tokens) >= 6 && tokens[3].isKeyword("owner") && tokens[4].isKeyword("to") && namedKind(tokens[1]) != "" {
			return NoEffectOwner
		}
		return namedKind(tokens[1])
	case tokens[0].isKeyword("comment"):
		if tokens[1].isKeyword("on") {
			return namedKind(tokens[2])
		}
	case tokens[0].isKeyword("grant"), tokens[0].isKeyword("revoke"), tokens[0].isKeyword("security"):
		for i := 1; i+2 < len(tokens); i++ {
			if tokens[i].depth == 0 && tokens[i].isKeyword("on") {
				target := tokens[i+1]
				if afterName[tokens[i+2].text] && !tokens[i+2].quoted {
					return ""
				}
				if kind := namedKind(target); kind != "" {
					return kind
				}
				if !tokens[0].isKeyword("security") && unmanagedGrantTargets[target.text] && !target.quoted {
					return NoEffectPrivilege
				}
				return ""
			}
		}
	}
	return ""
}

// roleKinds are the keywords that name a role after CREATE, ALTER or DROP.
// USER is also the first word of USER MAPPING, which is not a role.
var roleKinds = map[string]bool{"role": true, "user": true, "group": true}

// isRoleStatement reports whether the statement creates, alters or drops a
// role, changes its metadata or membership, or acts on everything it owns.
//
// A membership GRANT or REVOKE is told from one on an object by having no ON:
// every object form names its object after ON, and a role cannot be called
// that without quotes.
func isRoleStatement(tokens []sqlToken) bool {
	if len(tokens) < 3 {
		return false
	}
	switch {
	case tokens[0].isKeyword("drop") && tokens[1].isKeyword("owned"),
		tokens[0].isKeyword("reassign") && tokens[1].isKeyword("owned"):
		return tokens[2].isKeyword("by")
	case tokens[0].isKeyword("comment"):
		return tokens[1].isKeyword("on") && tokens[2].isKeyword("role")
	case tokens[0].isKeyword("security") && tokens[1].isKeyword("label"):
		// FOR provider is optional, and a string provider is masked.
		for i := 2; i+1 < len(tokens); i++ {
			if tokens[i].isKeyword("on") {
				return tokens[i+1].isKeyword("role")
			}
		}
		return false
	case tokens[0].isKeyword("create"), tokens[0].isKeyword("alter"), tokens[0].isKeyword("drop"):
		return roleKinds[tokens[1].text] && !tokens[1].quoted &&
			!isUserMapping(tokens[1:])
	case tokens[0].isKeyword("grant"), tokens[0].isKeyword("revoke"):
		for _, token := range tokens[1:] {
			if token.depth == 0 && token.isKeyword("on") {
				return false
			}
		}
		return true
	}
	return false
}

// isUserMapping reports whether the tokens start with USER MAPPING FOR or
// USER MAPPING IF [NOT] EXISTS. MAPPING is not reserved, so USER MAPPING alone
// may as well be a role of that name; no role option is spelled FOR or IF.
func isUserMapping(tokens []sqlToken) bool {
	return len(tokens) > 2 && tokens[0].isKeyword("user") && tokens[1].isKeyword("mapping") &&
		(tokens[2].isKeyword("for") || tokens[2].isKeyword("if"))
}

// ownerNameIntroducers precede an identifier, so an `owner` that follows one is
// a column, attribute or constraint being renamed, or the last part of a
// setting's name (SET app.owner TO ...), not the OWNER TO action.
var ownerNameIntroducers = map[string]bool{
	"rename": true, "column": true, "attribute": true, "constraint": true, ".": true,
}

// StripNoEffectStatements removes statements that cannot be applied in the
// plan schema. Global default privileges can be planned separately, directly
// from the target catalogs. On an external plan database a global ALTER DEFAULT
// PRIVILEGES would otherwise persist and an OWNER TO on a schema, a database,
// a language or another object outside the temporary schema would change a
// real owner; an OWNER TO role is not stubbed there either. So would
// any other statement that names a schema or a database: a grant on one, its
// comment, a database setting. A statement on a tablespace changes one of the
// plan database's whole cluster.
//
// A role statement would create, change or drop a real role there, and a
// membership GRANT or REVOKE a real grant: roles belong to the whole cluster,
// not to the temporary schema.
//
// The scan is textual and best-effort: string literals, comments and
// dollar-quoted bodies are skipped, so statements inside a DO block or function
// body are not seen. When OWNER TO shares an ALTER TABLE with other actions, only
// that action is removed.
func StripNoEffectStatements(sql string) (string, []NoEffectStatement) {
	masked := maskNonCode(sql)

	var found []NoEffectStatement
	out := []byte(sql)
	for _, span := range splitStatementSpans(masked) {
		tokens := tokenize(masked[span.start:span.end])
		kind, cut, partial := classifyNoEffect(tokens)
		if kind == "" {
			continue
		}
		first := span.start + tokens[0].pos
		stmt := NoEffectStatement{
			Kind:    kind,
			SQL:     strings.Join(strings.Fields(masked[first:span.end]), " "),
			Partial: partial,
		}
		if kind == NoEffectGlobalDefaultPrivileges {
			stmt.RawSQL = sql[span.start:span.end]
		}
		found = append(found, stmt)
		// Blank in place, so leading comments stay and PostgreSQL error
		// positions still point into the user's file.
		from, to := span.start+cut.start, span.start+cut.end
		if !partial {
			to = span.end
			if to < len(sql) && sql[to] == ';' {
				to++
			}
		}
		copy(out[from:to], blankKeepingNewlines(sql[from:to]))
	}
	return string(out), found
}

// classifyNoEffect reports whether the statement stays out of the plan database,
// and the range of it to drop from the plan database SQL: the whole statement,
// or with partial set, just the OWNER TO action among others.
func classifyNoEffect(tokens []sqlToken) (kind NoEffectKind, cut span, partial bool) {
	if isRoleSwitch(tokens) {
		return NoEffectSetRole, span{tokens[0].pos, tokens[len(tokens)-1].end}, false
	}
	if len(tokens) < 3 {
		return "", span{}, false
	}
	whole := span{tokens[0].pos, tokens[len(tokens)-1].end}
	if isRoleStatement(tokens) {
		return NoEffectRole, whole, false
	}
	if kind := namedStatementKind(tokens); kind != "" {
		return kind, whole, false
	}
	if !tokens[0].isKeyword("alter") {
		return "", span{}, false
	}

	if tokens[1].isKeyword("default") && tokens[2].isKeyword("privileges") {
		for i := 3; i+1 < len(tokens); i++ {
			if tokens[i].isKeyword("in") && tokens[i+1].isKeyword("schema") {
				return "", span{}, false
			}
		}
		return NoEffectGlobalDefaultPrivileges, whole, false
	}

	isComma := func(i int) bool {
		return i < len(tokens) && tokens[i].depth == 0 && tokens[i].isKeyword(",")
	}
	owner := -1
	multiAction := false
	for i := 2; i < len(tokens); i++ {
		if isComma(i) {
			multiAction = true
		}
		// OWNER TO <role>: the role is one token (name, quoted name, CURRENT_USER).
		if owner < 0 && tokens[i].depth == 0 && tokens[i].isKeyword("owner") &&
			i+2 < len(tokens) && tokens[i+1].isKeyword("to") &&
			!(ownerNameIntroducers[tokens[i-1].text] && !tokens[i-1].quoted) {
			owner = i
		}
	}
	if owner < 0 {
		return "", span{}, false
	}
	if !multiAction {
		return NoEffectOwner, whole, false
	}
	// Drop the action together with the comma that joined it to its neighbor.
	cut = span{tokens[owner].pos, tokens[owner+2].end}
	if isComma(owner + 3) {
		cut.end = tokens[owner+3].end
	} else if isComma(owner - 1) {
		cut.start = tokens[owner-1].pos
	}
	return NoEffectOwner, cut, true
}

// maskNonCode returns sql with string literals, comments and dollar-quoted
// bodies overwritten by spaces. Length and newlines are unchanged, so offsets
// into the result are offsets into sql.
func maskNonCode(sql string) string {
	out := []byte(blankKeepingNewlines(sql))
	offset := 0
	for _, seg := range splitDollarQuotedSegments(sql) {
		if !seg.quoted {
			base := offset
			walkSQLCodeSpans(seg.text, func(start, end int) {
				copy(out[base+start:base+end], seg.text[start:end])
			})
		}
		offset += len(seg.text)
	}
	return string(out)
}

func blankKeepingNewlines(s string) string {
	out := []byte(s)
	for i, c := range out {
		if c != '\n' && c != '\r' {
			out[i] = ' '
		}
	}
	return string(out)
}

type span struct{ start, end int }

// splitStatementSpans splits masked SQL on ';', ignoring any inside a
// double-quoted identifier. Spans exclude the ';' itself.
func splitStatementSpans(masked string) []span {
	var spans []span
	start := 0
	for i := 0; i < len(masked); i++ {
		switch masked[i] {
		case '"':
			if _, next, ok := parseQuotedIdent(masked, i); ok {
				i = next - 1
			}
		case ';':
			spans = append(spans, span{start, i})
			start = i + 1
		}
	}
	if start < len(masked) {
		spans = append(spans, span{start, len(masked)})
	}
	return spans
}

// sqlToken is an identifier/keyword (lowercased unless quoted) or a single
// punctuation character, with its offset and parenthesis depth.
type sqlToken struct {
	text   string
	quoted bool
	pos    int // offset of the first byte
	end    int // offset past the last byte
	depth  int
}

func (t sqlToken) isKeyword(keyword string) bool {
	return !t.quoted && t.text == keyword
}

func tokenize(s string) []sqlToken {
	var tokens []sqlToken
	depth := 0
	for i := skipSpace(s, 0); i < len(s); i = skipSpace(s, i) {
		if s[i] == '"' {
			if text, next, ok := parseQuotedIdent(s, i); ok {
				tokens = append(tokens, sqlToken{text: text, quoted: true, pos: i, end: next, depth: depth})
				i = next
				continue
			}
		}
		if text, next, ok := parseUnquotedIdent(s, i); ok {
			tokens = append(tokens, sqlToken{text: text, pos: i, end: next, depth: depth})
			i = next
			continue
		}
		if s[i] == ')' && depth > 0 {
			depth--
		}
		tokens = append(tokens, sqlToken{text: s[i : i+1], pos: i, end: i + 1, depth: depth})
		if s[i] == '(' {
			depth++
		}
		i++
	}
	return tokens
}

// isRoleSwitch reports whether the statement changes who the session runs as:
// SET [SESSION | LOCAL] ROLE, SET [SESSION | LOCAL] SESSION AUTHORIZATION, the
// same written as settings (SET role = x, SET session_authorization TO x) and
// the RESET of either. A role given as a string literal is masked, so the
// statement can be as short as SET ROLE.
func isRoleSwitch(tokens []sqlToken) bool {
	if len(tokens) < 2 {
		return false
	}
	rest := tokens[1:]
	switch {
	case tokens[0].isKeyword("reset"):
	case tokens[0].isKeyword("set"):
		// SESSION is a scope, except where it starts SESSION AUTHORIZATION
		if len(rest) > 1 && (rest[0].isKeyword("local") || rest[0].isKeyword("session") && !rest[1].isKeyword("authorization")) {
			rest = rest[1:]
		}
	default:
		return false
	}
	if len(rest) > 1 && rest[1].isKeyword(".") {
		// role.x is a setting of an extension, not the session's role
		return false
	}
	if len(rest) > 1 && rest[0].isKeyword("session") && rest[1].isKeyword("authorization") {
		return true
	}
	// A setting may be named in quotes, and PostgreSQL ignores its case:
	// SET "role" = x and RESET "Role" switch the role too.
	return roleSettings[strings.ToLower(rest[0].text)]
}

// roleSettings are the settings that hold who the session runs as.
var roleSettings = map[string]bool{"role": true, "session_authorization": true}

// isTablespaceStatement reports whether the statement creates, alters or drops
// a tablespace, or sets its comment or security label. A GRANT on one is a
// privilege statement, and TABLESPACE as a clause of another object's
// statement says where that object is stored.
func isTablespaceStatement(tokens []sqlToken) bool {
	switch {
	case tokens[0].isKeyword("create"), tokens[0].isKeyword("alter"), tokens[0].isKeyword("drop"):
		return tokens[1].isKeyword("tablespace")
	case tokens[0].isKeyword("comment"):
		return tokens[1].isKeyword("on") && tokens[2].isKeyword("tablespace")
	case tokens[0].isKeyword("security") && tokens[1].isKeyword("label"):
		for i := 2; i+1 < len(tokens); i++ {
			if tokens[i].isKeyword("on") {
				return tokens[i+1].isKeyword("tablespace")
			}
		}
	}
	return false
}

// unmanagedGrantTargets follow ON in grants pgschema does not compare for any
// grantee. FOREIGN starts FOREIGN DATA WRAPPER and FOREIGN SERVER, and LARGE
// starts LARGE OBJECT.
var unmanagedGrantTargets = map[string]bool{
	"schema": true, "database": true, "language": true, "tablespace": true,
	"foreign": true, "large": true, "parameter": true,
}

// sessionRoles are the grantee keywords that resolve to the login running the
// statement.
var sessionRoles = map[string]bool{"current_user": true, "current_role": true, "session_user": true}

// GrantsToRole returns the object GRANT statements in sql that name role as a
// grantee, with whitespace collapsed. role is the login that loads the schema
// file into the plan database. It owns every object there, and PostgreSQL
// records no grant to an owner, so these grants never reach the comparison.
// The statements stay in the SQL: other grantees in them are still compared.
//
// A grant of column privileges alone is left out, because PostgreSQL records
// those for an owner too. The scan is textual, like StripNoEffectStatements.
func GrantsToRole(sql, role string) []string {
	if role == "" {
		return nil
	}
	masked := maskNonCode(sql)
	var found []string
	for _, span := range splitStatementSpans(masked) {
		tokens := tokenize(masked[span.start:span.end])
		if len(tokens) < 6 || !tokens[0].isKeyword("grant") {
			continue
		}
		top := func(i int, keyword string) bool { return tokens[i].depth == 0 && tokens[i].isKeyword(keyword) }
		on := slices.IndexFunc(tokens, func(t sqlToken) bool { return t.depth == 0 && t.isKeyword("on") })
		if on < 0 || on+1 >= len(tokens) || unmanagedGrantTargets[tokens[on+1].text] && !tokens[on+1].quoted {
			continue
		}
		// Every privilege with a column list is a column grant.
		objectLevel, columns := false, false
		for i := 1; i <= on; i++ {
			switch {
			case i == on || top(i, ","):
				objectLevel = objectLevel || !columns
				columns = false
			case tokens[i].text == "(":
				columns = true
			}
		}
		if !objectLevel {
			continue
		}
		to := on + 1
		for to < len(tokens) && !top(to, "to") {
			to++
		}
		for i := to + 1; i < len(tokens) && !top(i, "with") && !top(i, "granted"); i++ {
			grantee := tokens[i]
			if grantee.depth != 0 || grantee.isKeyword(",") || grantee.isKeyword("group") {
				continue
			}
			if grantee.text == role || !grantee.quoted && sessionRoles[grantee.text] {
				found = append(found, strings.Join(strings.Fields(masked[span.start+tokens[0].pos:span.end]), " "))
				break
			}
		}
	}
	return found
}
