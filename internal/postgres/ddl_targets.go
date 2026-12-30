package postgres

import "strings"

// qualifyDDLTargets names the temporary schema in the object that a statement
// changes: the one an ALTER, DROP, COMMENT, SECURITY LABEL, GRANT, REVOKE or
// REFRESH MATERIALIZED VIEW is about, the partition an ALTER attaches or
// detaches, and the table of a CREATE INDEX, TRIGGER, POLICY, RULE or
// STATISTICS.
//
// The search path of an external plan database goes on to public after the
// temporary schema. A statement about an object the temporary schema lacks, or
// does not have yet (DROP TABLE IF EXISTS ahead of its CREATE TABLE), would
// otherwise find one of that name there and change or drop it. With the
// schema named, the statement fails or does nothing, as it does on an
// embedded plan database.
//
// Names that are only read stay on the search path: column types, the parent
// of a partition, the table of a foreign key, the argument types of a routine.
// So does a name written with another schema, and SQL inside strings and
// dollar-quoted bodies.
func qualifyDDLTargets(sqlText, schema, tempSchema string) string {
	if tempSchema == "" {
		return sqlText
	}
	code := maskNonCode(sqlText)
	quoted := quoteIdent(tempSchema)
	var out strings.Builder
	last := 0
	inBody := false
	for _, statement := range splitStatementSpans(code) {
		text := code[statement.start:statement.end]
		tokens := tokenize(text)
		if len(tokens) == 0 {
			continue
		}
		// The statements of a BEGIN ATOMIC body belong to their CREATE
		if inBody {
			inBody = !tokens[0].isKeyword("end")
			continue
		}
		inBody = tokens[0].isKeyword("create") && beginAtomicRe.MatchString(text)

		for _, target := range ddlTargets(tokens) {
			name := tokens[target.token]
			switch nameParts(tokens, target.token) - target.bareParts {
			case 0:
				out.WriteString(sqlText[last : statement.start+name.pos])
				out.WriteString(quoted)
				out.WriteByte('.')
				last = statement.start + name.pos
			case 1:
				// stripSchemaQualifications handles the usual schema.name
				if name.text == schema {
					out.WriteString(sqlText[last : statement.start+name.pos])
					out.WriteString(quoted)
					last = statement.start + name.end
				}
			}
		}
	}
	if last == 0 {
		return sqlText
	}
	out.WriteString(sqlText[last:])
	return out.String()
}

// ddlTarget is a name in a statement that the statement changes.
type ddlTarget struct {
	token int // index of the first token of the name
	// bareParts is how many parts the name has without its schema: 1, or 2
	// for the table.column of COMMENT ON COLUMN.
	bareParts int
}

// nameParts returns the number of dotted parts of the name at tokens[i]. The
// name of an operator is its symbols, which count as one part.
func nameParts(tokens []sqlToken, i int) int {
	parts := 1
	for isNameToken(tokens, i) && isPunct(tokens, i+1, ".") {
		parts++
		i += 2
	}
	return parts
}

func isNameToken(tokens []sqlToken, i int) bool {
	return i < len(tokens) && (tokens[i].quoted || isIdentStart(tokens[i].text[0]))
}

func isPunct(tokens []sqlToken, i int, text string) bool {
	return i < len(tokens) && !tokens[i].quoted && tokens[i].text == text
}

// hasKeywords reports whether the tokens from i are these key words.
func hasKeywords(tokens []sqlToken, i int, keywords ...string) bool {
	if i+len(keywords) > len(tokens) {
		return false
	}
	for k, keyword := range keywords {
		if !tokens[i+k].isKeyword(keyword) {
			return false
		}
	}
	return true
}

// keywordFrom returns the index of the first token from i that is the key word
// outside parentheses, or len(tokens).
func keywordFrom(tokens []sqlToken, i int, keyword string) int {
	for ; i < len(tokens); i++ {
		if tokens[i].depth == 0 && tokens[i].isKeyword(keyword) {
			return i
		}
	}
	return len(tokens)
}

// ddlTargets returns the names the statement changes.
func ddlTargets(tokens []sqlToken) []ddlTarget {
	switch {
	case tokens[0].isKeyword("drop"):
		return objectTargets(tokens, 1, true)
	case tokens[0].isKeyword("alter"):
		targets := objectTargets(tokens, 1, false)
		if !hasKeywords(tokens, 1, "table") && !hasKeywords(tokens, 1, "index") {
			return targets
		}
		// ATTACH PARTITION makes a table of that name a partition, which
		// then goes when the temporary schema is dropped
		for i := 2; i < len(tokens); i++ {
			if tokens[i].depth == 0 && (hasKeywords(tokens, i, "attach", "partition") || hasKeywords(tokens, i, "detach", "partition")) {
				targets = append(targets, nameTargets(tokens, i+2, 1, false)...)
			}
		}
		return targets
	case hasKeywords(tokens, 0, "comment", "on"):
		return objectTargets(tokens, 2, false)
	case hasKeywords(tokens, 0, "security", "label"):
		return objectTargets(tokens, keywordFrom(tokens, 2, "on")+1, false)
	case tokens[0].isKeyword("grant"), tokens[0].isKeyword("revoke"):
		return privilegeTargets(tokens, keywordFrom(tokens, 1, "on")+1)
	case hasKeywords(tokens, 0, "refresh", "materialized", "view"):
		return nameTargets(tokens, skipKeywords(tokens, 3, "concurrently"), 1, false)
	case tokens[0].isKeyword("create"):
		return createTargets(tokens)
	}
	return nil
}

// schemaObjectKinds are the kinds of object that live in a schema, as ALTER,
// DROP, COMMENT and SECURITY LABEL name them, the longer ones first. Every
// other kind (role, extension, publication, cast, event trigger, ...) has a
// name of its own or none.
var schemaObjectKinds = [][]string{
	{"text", "search", "configuration"}, {"text", "search", "dictionary"},
	{"text", "search", "parser"}, {"text", "search", "template"},
	{"materialized", "view"}, {"foreign", "table"}, {"operator", "class"}, {"operator", "family"},
	{"table"}, {"index"}, {"sequence"}, {"view"}, {"type"}, {"domain"},
	{"function"}, {"procedure"}, {"routine"}, {"aggregate"},
	{"collation"}, {"conversion"}, {"statistics"}, {"operator"},
}

// tableObjectKinds are the kinds named together with their table: TRIGGER
// name ON table.
var tableObjectKinds = map[string]bool{"trigger": true, "policy": true, "rule": true, "constraint": true}

// objectTargets returns the names after the kind of object at tokens[i]: one,
// or the list that DROP takes.
func objectTargets(tokens []sqlToken, i int, list bool) []ddlTarget {
	if i >= len(tokens) || tokens[i].quoted {
		return nil
	}
	if tableObjectKinds[tokens[i].text] {
		// [IF EXISTS] name ON [DOMAIN] table
		i = skipKeywords(tokens, i+1, "if", "exists") + 1
		if !hasKeywords(tokens, i, "on") {
			return nil
		}
		if i++; hasKeywords(tokens, i, "domain") && isNameToken(tokens, i+1) && !hasKeywords(tokens, i+1, "is") {
			i++
		}
		return nameTargets(tokens, i, 1, false)
	}
	if tokens[i].text == "column" {
		return nameTargets(tokens, i+1, 2, false)
	}
	for _, kind := range schemaObjectKinds {
		if hasKeywords(tokens, i, kind...) {
			i = skipKeywords(tokens, i+len(kind), "concurrently")
			return nameTargets(tokens, skipKeywords(tokens, i, "if", "exists"), 1, list)
		}
	}
	return nil
}

// unqualifiedGrantKinds are the kinds of object a GRANT or REVOKE names that
// live in no schema. StripNoEffectStatements has taken these statements out,
// and one that is left must not be read as a grant on a table.
var unqualifiedGrantKinds = map[string]bool{
	"schema": true, "database": true, "tablespace": true, "language": true,
	"foreign": true, "large": true, "parameter": true,
}

var schemaGrantKinds = map[string]bool{
	"table": true, "sequence": true, "function": true, "procedure": true,
	"routine": true, "type": true, "domain": true,
}

// privilegeTargets returns the objects after the ON of a GRANT or REVOKE at
// tokens[i]. ALL TABLES IN SCHEMA names its schema.
func privilegeTargets(tokens []sqlToken, i int) []ddlTarget {
	if i >= len(tokens) || tokens[i].isKeyword("all") {
		return nil
	}
	// The kinds are unreserved words: ON sequence TO reader is a grant on a
	// table called sequence.
	isKind := !tokens[i].quoted && i+1 < len(tokens) && (tokens[i+1].quoted || !afterName[tokens[i+1].text])
	if isKind && unqualifiedGrantKinds[tokens[i].text] {
		return nil
	}
	if isKind && schemaGrantKinds[tokens[i].text] {
		i++
	}
	return nameTargets(tokens, i, 1, true)
}

// createTargets returns the table that a CREATE INDEX, TRIGGER, POLICY, RULE
// or STATISTICS is on. What these create lives with the table, or changes how
// it behaves.
func createTargets(tokens []sqlToken) []ddlTarget {
	i := 1
	for i < len(tokens) && (tokens[i].isKeyword("or") || tokens[i].isKeyword("replace") ||
		tokens[i].isKeyword("unique") || tokens[i].isKeyword("constraint")) {
		i++
	}
	if i == len(tokens) || tokens[i].quoted {
		return nil
	}
	before := map[string]string{"index": "on", "trigger": "on", "policy": "on", "rule": "to", "statistics": "from"}[tokens[i].text]
	if before == "" {
		return nil
	}
	return nameTargets(tokens, keywordFrom(tokens, i+1, before)+1, 1, false)
}

// operatorChars are the characters of an operator name (scan.l).
const operatorChars = "+-*/<>=~!@#%^&|`?"

// skipKeywords returns the index past the key words when they are at
// tokens[i], or i.
func skipKeywords(tokens []sqlToken, i int, keywords ...string) int {
	if hasKeywords(tokens, i, keywords...) {
		return i + len(keywords)
	}
	return i
}

// nameTargets returns the name at tokens[i], or the comma-separated list of
// them that starts there: [ONLY] [(] name [)] [*] [(argument types)].
func nameTargets(tokens []sqlToken, i, bareParts int, list bool) []ddlTarget {
	var targets []ddlTarget
	for i < len(tokens) {
		if tokens[i].isKeyword("only") {
			if i++; isPunct(tokens, i, "(") {
				i++
			}
		}
		// ALTER TABLE ALL IN TABLESPACE names no table. Anything else that is
		// no name is the first symbol of an operator.
		if i == len(tokens) || tokens[i].isKeyword("all") ||
			!isNameToken(tokens, i) && !strings.Contains(operatorChars, tokens[i].text) {
			break
		}
		targets = append(targets, ddlTarget{token: i, bareParts: bareParts})
		if !list {
			break
		}
		// To the comma that follows the name and its argument types
		for i++; i < len(tokens) && !(tokens[i].depth == 0 && isPunct(tokens, i, ",")); i++ {
			if tokens[i].depth == 0 && isNameToken(tokens, i) && !isPunct(tokens, i-1, ".") {
				// The next clause: CASCADE, TO reader, FROM reader
				return targets
			}
		}
		i++
	}
	return targets
}
