package postgres

import (
	"strings"
	"unicode"
)

// QualifiedName is a schema-qualified table name extracted from SQL.
type QualifiedName struct {
	Schema string
	Table  string
}

// keywords that cannot be an unquoted table name immediately after REFERENCES
// (e.g. GRANT REFERENCES ON TABLE ...).
var referencesFollowKeywords = map[string]bool{
	"on":     true,
	"to":     true,
	"from":   true,
	"where":  true,
	"set":    true,
	"all":    true,
	"table":  true,
	"schema": true,
}

// ExtractForeignKeyTargets returns schema-qualified table names that appear
// as REFERENCES targets in sql. Unqualified names use defaultSchema.
// String literals, comments, and dollar-quoted bodies are skipped.
func ExtractForeignKeyTargets(sql, defaultSchema string) []QualifiedName {
	return extractNames(sql, defaultSchema, "references", func(code string, i int) (string, string, int, bool) {
		schema, table, next, ok := parseQualifiedName(code, i)
		return schema, table, next, ok && !referencesFollowKeywords[table]
	})
}

// ExtractCreateTableNames returns schema-qualified table names from CREATE TABLE
// statements in sql. Unqualified names use defaultSchema.
func ExtractCreateTableNames(sql, defaultSchema string) []QualifiedName {
	return extractNames(sql, defaultSchema, "create", func(code string, i int) (string, string, int, bool) {
		i = skipSpace(code, i)
		// Optional TEMP/TEMPORARY/UNLOGGED/GLOBAL/LOCAL modifiers before TABLE
	modifiers:
		for {
			word, next, ok := parseUnquotedIdent(code, i)
			if !ok {
				break
			}
			switch word {
			case "global", "local", "temp", "temporary", "unlogged":
				i = skipSpace(code, next)
			default:
				break modifiers
			}
		}
		if !hasKeywordAt(code, i, "table") {
			return "", "", i, false
		}
		i = skipSpace(code, i+len("table"))
		if hasKeywordAt(code, i, "if") {
			i = skipSpace(code, i+len("if"))
			if hasKeywordAt(code, i, "not") {
				i = skipSpace(code, i+len("not"))
				if hasKeywordAt(code, i, "exists") {
					i = skipSpace(code, i+len("exists"))
				}
			}
		}
		if hasKeywordAt(code, i, "only") {
			i = skipSpace(code, i+len("only"))
		}
		return parseQualifiedName(code, i)
	})
}

// ExtractPartitionOfTargets returns schema-qualified table names that appear
// as PARTITION OF targets in sql. Unqualified names use defaultSchema.
// String literals, comments, and dollar-quoted bodies are skipped.
func ExtractPartitionOfTargets(sql, defaultSchema string) []QualifiedName {
	return extractNames(sql, defaultSchema, "partition", func(code string, i int) (string, string, int, bool) {
		i = skipSpace(code, i)
		if !hasKeywordAt(code, i, "of") {
			return "", "", i, false
		}
		return parseQualifiedName(code, i+len("of"))
	})
}

// extractNames returns the distinct tables that follow keyword in the code of
// sql, in order of first appearance. target reads the name that starts at i,
// just past the keyword, and returns where to look for the next keyword.
// Unqualified names use defaultSchema.
func extractNames(sql, defaultSchema, keyword string, target func(code string, i int) (schema, table string, next int, ok bool)) []QualifiedName {
	seen := make(map[string]bool)
	var out []QualifiedName
	walkSQLCode(sql, func(code string) {
		for i := 0; i < len(code); {
			idx := indexKeyword(code, i, keyword)
			if idx < 0 {
				return
			}
			schema, table, next, ok := target(code, idx+len(keyword))
			i = next
			if !ok {
				continue
			}
			if schema == "" {
				schema = defaultSchema
			}
			key := schema + "." + table
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, QualifiedName{Schema: schema, Table: table})
		}
	})
	return out
}

// walkSQLCode calls fn with each stretch of sql that is code: outside
// dollar-quoted bodies, string literals and comments.
func walkSQLCode(sql string, fn func(code string)) {
	walkCodeSpans(sql, func(start, end int) { fn(sql[start:end]) })
}

// walkCodeSpans reports the [start, end) byte ranges of sql that are code.
func walkCodeSpans(sql string, fn func(start, end int)) {
	offset := 0
	for _, seg := range splitDollarQuotedSegments(sql) {
		if !seg.quoted {
			base := offset
			walkSQLCodeSpans(seg.text, func(start, end int) { fn(base+start, base+end) })
		}
		offset += len(seg.text)
	}
}

// mapSQLCode applies fn to the code of sql and leaves dollar-quoted bodies,
// string literals and comments as they are.
//
// A quote inside a string is written as two quotes. In an escape string (E'...'
// or e'...') a backslash also escapes the character after it, so a backslash
// and a quote do not end the string. In an ordinary string a backslash is an
// ordinary character, as it is with standard_conforming_strings on.
//
// A double-quoted identifier is code and is passed to fn. A quote or a comment
// marker inside it ("driver's license", "a--b") does not start a string or a
// comment.
func mapSQLCode(sql string, fn func(code string) string) string {
	var result strings.Builder
	result.Grow(len(sql))
	last := 0
	walkCodeSpans(sql, func(start, end int) {
		result.WriteString(sql[last:start])
		result.WriteString(fn(sql[start:end]))
		last = end
	})
	result.WriteString(sql[last:])
	return result.String()
}

// walkSQLCodeSpans reports the [start, end) byte ranges of text that are code,
// i.e. outside string literals and comments. A double-quoted identifier is code:
// an apostrophe, -- or /* inside it opens nothing.
func walkSQLCodeSpans(text string, fn func(start, end int)) {
	i := 0
	segStart := 0
	flushCode := func(end int) {
		if end > segStart {
			fn(segStart, end)
		}
		segStart = end
	}

	for i < len(text) {
		ch := text[i]

		if ch == '"' {
			i = skipQuotedIdentifier(text, i)
			continue
		}

		if next := skipStringOrComment(text, i); next > i {
			flushCode(i)
			i = next
			segStart = i
			continue
		}

		i++
	}
	flushCode(i)
}

// indexKeyword finds the next occurrence of keyword as a whole word, case-insensitive.
func indexKeyword(s string, start int, keyword string) int {
	n := len(keyword)
	for i := start; i+n <= len(s); i++ {
		if hasKeywordAt(s, i, keyword) {
			return i
		}
	}
	return -1
}

func hasKeywordAt(s string, i int, keyword string) bool {
	n := len(keyword)
	if i+n > len(s) {
		return false
	}
	if !strings.EqualFold(s[i:i+n], keyword) {
		return false
	}
	if i > 0 && isIdentChar(s[i-1]) {
		return false
	}
	if i+n < len(s) && isIdentChar(s[i+n]) {
		return false
	}
	return true
}

func skipSpace(s string, i int) int {
	for i < len(s) && unicode.IsSpace(rune(s[i])) {
		i++
	}
	return i
}

func parseQualifiedName(s string, i int) (schema, table string, next int, ok bool) {
	i = skipSpace(s, i)
	first, i, ok := parseIdent(s, i)
	if !ok {
		return "", "", i, false
	}
	i = skipSpace(s, i)
	if i < len(s) && s[i] == '.' {
		i++
		second, j, ok2 := parseIdent(s, i)
		if !ok2 {
			return "", "", i, false
		}
		i = j
		i = skipSpace(s, i)
		if i < len(s) && s[i] == '.' {
			// catalog.schema.table
			i++
			third, k, ok3 := parseIdent(s, i)
			if !ok3 {
				return "", "", i, false
			}
			return second, third, k, true
		}
		return first, second, i, true
	}
	return "", first, i, true
}

func parseIdent(s string, i int) (string, int, bool) {
	i = skipSpace(s, i)
	if i >= len(s) {
		return "", i, false
	}
	if s[i] == '"' {
		return parseQuotedIdent(s, i)
	}
	return parseUnquotedIdent(s, i)
}

func parseQuotedIdent(s string, i int) (string, int, bool) {
	if i >= len(s) || s[i] != '"' {
		return "", i, false
	}
	i++
	var b strings.Builder
	for i < len(s) {
		if s[i] == '"' {
			if i+1 < len(s) && s[i+1] == '"' {
				b.WriteByte('"')
				i += 2
				continue
			}
			return b.String(), i + 1, b.Len() > 0
		}
		b.WriteByte(s[i])
		i++
	}
	return "", i, false
}

func parseUnquotedIdent(s string, i int) (string, int, bool) {
	i = skipSpace(s, i)
	if i >= len(s) {
		return "", i, false
	}
	if !isIdentStart(s[i]) {
		return "", i, false
	}
	start := i
	i++
	for i < len(s) && isIdentChar(s[i]) {
		i++
	}
	return lowerASCII(s[start:i]), i, true
}

// lowerASCII folds an unquoted identifier the way PostgreSQL does in a
// multi-byte encoding such as UTF-8: A to Z only, so É stays É.
func lowerASCII(s string) string {
	out := []byte(s)
	for i, c := range out {
		if c >= 'A' && c <= 'Z' {
			out[i] = c + ('a' - 'A')
		}
	}
	return string(out)
}

// isIdentStart and isIdentChar follow ident_start and ident_cont in scan.l:
// every byte of a character outside ASCII is part of an identifier.
func isIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_' || b >= 0x80
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || b == '$'
}
