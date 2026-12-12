package diff

import (
	"regexp"
	"strings"
	"sync"

	"github.com/pgplex/pgschema/ir"
)

// Textual dependency checks (does this view read that table, does this
// expression name that column) run over SQL text produced by PostgreSQL's
// deparsers: pg_get_viewdef, pg_get_expr, pg_get_indexdef, pg_get_triggerdef.
// Those render an identifier either bare (all-lowercase names) or
// double-quoted with embedded quotes doubled ("a""b"). Every such check goes
// through identifierRegexp so the two spellings, identifier boundaries, string
// literals, function calls, and type casts are handled in one place (#591).

// identifierMatchMode selects the boundary rules for a match.
type identifierMatchMode int

const (
	// relationMatch matches a relation (table or view) name; a following "("
	// or a preceding "::" still counts, e.g. "INTO t(...)" or "::t" rowtype casts.
	relationMatch identifierMatchMode = iota
	// columnMatch matches a column reference inside an expression; a name
	// followed by "(" is a function call and one preceded by ":" is a type
	// cast, neither of which is a column.
	columnMatch
)

// sqlStringLiteralRegex matches a single-quoted SQL string literal, including
// doubled-quote escapes, or a double-quoted identifier, which is matched only
// so that the apostrophes it may contain are not read as a literal (#750).
var sqlStringLiteralRegex = regexp.MustCompile(`"(?:[^"]|"")*"|'(?:[^']|'')*'`)

// identifierRegexpCache memoizes compiled patterns; view and expression
// dependency checks run the same names over many definitions.
var identifierRegexpCache sync.Map // map[string]*regexp.Regexp

// identifierSpellings renders the ways a deparser can spell name. A name that
// needs quoting (mixed case, special characters, reserved word) is only ever
// rendered double-quoted, with embedded quotes doubled, and quoted identifiers
// are case-sensitive, so it gets an exact quoted branch alone: a column named
// "select" must not match the SELECT keyword, nor foo the column "Foo". Any
// other name may appear bare (matched case-insensitively) or quoted.
func identifierSpellings(name string) string {
	quoted := regexp.QuoteMeta(`"` + strings.ReplaceAll(name, `"`, `""`) + `"`)
	if ir.NeedsQuoting(name) {
		return quoted
	}
	return `(?:(?i:` + regexp.QuoteMeta(name) + `)|` + quoted + `)`
}

// identifierRegexp returns a pattern matching name as a whole identifier in
// deparsed SQL. parts holds the name's qualification segments (schema, name)
// or a single unqualified name; each segment may appear bare or quoted.
func identifierRegexp(mode identifierMatchMode, parts ...string) *regexp.Regexp {
	key := string(rune('0'+mode)) + "\x00" + strings.Join(parts, "\x00")
	if re, ok := identifierRegexpCache.Load(key); ok {
		return re.(*regexp.Regexp)
	}

	spellings := make([]string, len(parts))
	for i, part := range parts {
		spellings[i] = identifierSpellings(part)
	}
	body := strings.Join(spellings, `\.`)

	// Identifier characters never border a whole-identifier match, and a
	// quote cannot either, so a bare spelling never matches inside a quoted
	// identifier. A qualified name (or a name that itself contains a dot)
	// must not sit inside a longer path such as other.schema.name.
	dotted := len(parts) > 1
	for _, part := range parts {
		dotted = dotted || strings.Contains(part, ".")
	}
	before, after := `[^\w$"]`, `[^\w$"]`
	if dotted {
		before, after = `[^\w$".]`, `[^\w$".]`
	}
	if mode == columnMatch {
		before = before[:len(before)-1] + `:]`
		after = after[:len(after)-1] + `(]`
	}
	re := regexp.MustCompile(`(?:^|` + before + `)` + body + `(?:` + after + `|$)`)
	identifierRegexpCache.Store(key, re)
	return re
}

// stripStringLiterals blanks out single-quoted literals so their contents
// cannot look like identifiers.
func stripStringLiterals(sqlText string) string {
	if !strings.Contains(sqlText, "'") {
		return sqlText
	}
	return sqlStringLiteralRegex.ReplaceAllStringFunc(sqlText, func(match string) string {
		if match[0] == '"' {
			return match // a quoted identifier, kept as is
		}
		return "''"
	})
}

// containsIdentifier reports whether sqlText mentions identifier as a whole
// relation name, in bare or quoted form; "foo" does not match "foobar". An
// identifier containing a dot is tried both as one name (a quoted "a.b") and
// as "schema.name" matched segment by segment, so "my schema"."a""b" is found
// for `my schema.a"b` and "other.foo.bar" does not match "foo.bar". Callers
// that hold schema and name separately should use containsQualifiedIdentifier.
func containsIdentifier(sqlText, identifier string) bool {
	if sqlText == "" || identifier == "" {
		return false
	}
	sqlText = stripStringLiterals(sqlText)
	if identifierRegexp(relationMatch, identifier).MatchString(sqlText) {
		return true
	}
	if schema, name, ok := strings.Cut(identifier, "."); ok {
		return identifierRegexp(relationMatch, schema, name).MatchString(sqlText)
	}
	return false
}

// containsQualifiedIdentifier reports whether sqlText mentions schema.name as
// a whole qualified relation name, each segment bare or quoted.
func containsQualifiedIdentifier(sqlText, schema, name string) bool {
	if sqlText == "" || schema == "" || name == "" {
		return false
	}
	return identifierRegexp(relationMatch, schema, name).MatchString(stripStringLiterals(sqlText))
}

// exprReferencesAnyColumn reports whether a deparsed SQL expression names any
// of the columns as a bare or quoted identifier. Callers pair a positive
// result with IF EXISTS drops and a re-create from the desired state, so a
// false positive costs a redundant drop + create while a miss would leave a
// dependent object behind. (#591)
func exprReferencesAnyColumn(expr string, columns map[string]bool) bool {
	if expr == "" || len(columns) == 0 {
		return false
	}
	expr = stripStringLiterals(expr)
	for column := range columns {
		if identifierRegexp(columnMatch, column).MatchString(expr) {
			return true
		}
	}
	return false
}

// readsRelation reports whether sqlText reads the relation schema.name in a
// position only a relation can take: right after FROM or JOIN (optionally
// ONLY, optionally schema-qualified), or as the qualifier of a column
// (name.column). Unlike containsIdentifier it does not match a column or an
// output alias that merely shares the name, at the cost of missing a relation
// listed after a comma in the FROM clause whose columns are never qualified.
// Use it only to break ties among textual matches (#750).
func readsRelation(sqlText, schema, name string) bool {
	if sqlText == "" || name == "" {
		return false
	}
	key := "reads\x00" + schema + "\x00" + name
	re, ok := identifierRegexpCache.Load(key)
	if !ok {
		qualifier := ""
		if schema != "" {
			qualifier = `(?:` + identifierSpellings(schema) + `\.)?`
		}
		body := qualifier + identifierSpellings(name)
		re = regexp.MustCompile(`(?i:\b(?:FROM|JOIN)\s+(?:ONLY\s+)?)` + body + `(?:[^\w$".]|$)` +
			`|(?:^|[^\w$".])` + body + `\.`)
		identifierRegexpCache.Store(key, re)
	}
	return re.(*regexp.Regexp).MatchString(stripStringLiterals(sqlText))
}
