package postgres

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// ParseGlobalDefault reads one database-wide ALTER DEFAULT PRIVILEGES without
// executing it. An implicit creator would depend on who applied the plan.
func ParseGlobalDefault(sql string) (ir.GlobalDefaultRule, error) {
	tokens, err := globalDefaultTokens(sql)
	if err != nil {
		return ir.GlobalDefaultRule{}, err
	}
	if !tokens.take("alter", "default", "privileges") {
		return ir.GlobalDefaultRule{}, fmt.Errorf("expected ALTER DEFAULT PRIVILEGES")
	}
	if !tokens.take("for", "role") && !tokens.take("for", "user") {
		return ir.GlobalDefaultRule{}, fmt.Errorf("database-wide ALTER DEFAULT PRIVILEGES requires an explicit FOR ROLE or FOR USER")
	}

	var rule ir.GlobalDefaultRule
	rule.Creators, err = tokens.roles(false)
	if err != nil {
		return ir.GlobalDefaultRule{}, err
	}
	direction := "to"
	if tokens.take("revoke") {
		rule.Revoke = true
		rule.GrantOption = tokens.take("grant", "option", "for")
		direction = "from"
	} else if !tokens.take("grant") {
		return ir.GlobalDefaultRule{}, fmt.Errorf("expected GRANT or REVOKE after the creator list")
	}

	if tokens.take("all") {
		tokens.take("privileges")
		rule.Privileges = []string{"ALL"}
	} else {
		for {
			if len(tokens) == 0 || tokens[0].quoted || tokens[0].isKeyword("all") || tokens[0].isKeyword("on") ||
				strings.Trim(tokens[0].text, "abcdefghijklmnopqrstuvwxyz") != "" {
				return ir.GlobalDefaultRule{}, fmt.Errorf("expected a privilege name")
			}
			rule.Privileges = append(rule.Privileges, strings.ToUpper(tokens[0].text))
			tokens = tokens[1:]
			if !tokens.take(",") {
				break
			}
		}
	}
	if !tokens.take("on") {
		return ir.GlobalDefaultRule{}, fmt.Errorf("expected ON after the privileges")
	}
	switch {
	case tokens.take("functions"), tokens.take("routines"):
		rule.ObjectType = "FUNCTIONS"
	case tokens.take("tables"):
		rule.ObjectType = "TABLES"
	case tokens.take("sequences"):
		rule.ObjectType = "SEQUENCES"
	case tokens.take("types"):
		rule.ObjectType = "TYPES"
	case tokens.take("schemas"):
		rule.ObjectType = "SCHEMAS"
	case tokens.take("large", "objects"):
		rule.ObjectType = "LARGE OBJECTS"
	default:
		return ir.GlobalDefaultRule{}, fmt.Errorf("expected TABLES, SEQUENCES, FUNCTIONS, ROUTINES, TYPES, SCHEMAS or LARGE OBJECTS after ON")
	}
	if !tokens.take(direction) {
		return ir.GlobalDefaultRule{}, fmt.Errorf("expected %s after ON %s", strings.ToUpper(direction), rule.ObjectType)
	}
	rule.Grantees, err = tokens.roles(true)
	if err != nil {
		return ir.GlobalDefaultRule{}, err
	}
	if rule.Revoke {
		tokens.take("restrict")
	} else {
		rule.GrantOption = tokens.take("with", "grant", "option")
		if rule.GrantOption && slices.Contains(rule.Grantees, "") {
			return ir.GlobalDefaultRule{}, fmt.Errorf("cannot grant WITH GRANT OPTION to PUBLIC")
		}
	}
	tokens.take(";")
	if len(tokens) != 0 {
		return ir.GlobalDefaultRule{}, fmt.Errorf("unexpected syntax after the grantee list in ALTER DEFAULT PRIVILEGES")
	}
	return rule, nil
}

type defaultTokens []sqlToken

// Unlike maskNonCode, blank only comments. A string or dollar-quoted literal
// anywhere in the rule is a syntax error, even between two valid tokens.
func globalDefaultTokens(sql string) (defaultTokens, error) {
	sql += " " // a closed block comment ends before this byte
	code := []byte(sql)
	for i := 0; i < len(sql); {
		if sql[i] == '"' {
			i = skipQuotedIdentifier(sql, i)
			continue
		}
		if next := skipStringOrComment(sql, i); next > i {
			if sql[i] == '\'' {
				return nil, fmt.Errorf("unexpected string literal in ALTER DEFAULT PRIVILEGES")
			}
			if sql[i] == '/' && next == len(sql) {
				return nil, fmt.Errorf("unterminated comment in ALTER DEFAULT PRIVILEGES")
			}
			copy(code[i:next], blankKeepingNewlines(sql[i:next]))
			i = next
			continue
		}
		i++
	}
	return tokenize(string(code)), nil
}

func (p *defaultTokens) take(words ...string) bool {
	if len(*p) < len(words) {
		return false
	}
	for i, word := range words {
		if !(*p)[i].isKeyword(word) {
			return false
		}
	}
	*p = (*p)[len(words):]
	return true
}

func (p *defaultTokens) roles(grantees bool) ([]string, error) {
	var names []string
	for {
		if grantees {
			p.take("group")
		}
		if len(*p) == 0 {
			return nil, fmt.Errorf("expected a role name in ALTER DEFAULT PRIVILEGES")
		}
		role := (*p)[0]
		*p = (*p)[1:]
		name := role.text
		switch {
		case !role.quoted && pseudoRoles[name]:
			return nil, fmt.Errorf("name an explicit role instead of %s in ALTER DEFAULT PRIVILEGES", strings.ToUpper(name))
		case !role.quoted && (!isIdentStart(name[0]) || reservedRoleWord(name)), name == "none", strings.ContainsRune(name, 0):
			return nil, fmt.Errorf("invalid role name in ALTER DEFAULT PRIVILEGES")
		case name == "public":
			// PostgreSQL reads even quoted lower-case "public" as PUBLIC.
			if !grantees {
				return nil, fmt.Errorf("PUBLIC cannot be a default privilege creator")
			}
			name = ""
		case grantees && name == "PUBLIC":
			return nil, fmt.Errorf(`role "PUBLIC" cannot be distinguished from the PUBLIC pseudo-role`)
		}
		names = append(names, name)
		if !p.take(",") {
			return names, nil
		}
	}
}

// RoleSpec accepts NonReservedWord (gram.y), including many words that
// QuoteIdentifier would quote in other contexts.
func reservedRoleWord(word string) bool {
	switch word {
	case "all", "analyse", "analyze", "and", "any", "array", "as", "asc", "asymmetric",
		"both", "case", "cast", "check", "collate", "column", "constraint", "create",
		"current_catalog", "current_date", "current_time", "current_timestamp", "default",
		"deferrable", "desc", "distinct", "do", "else", "end", "except", "false", "fetch",
		"for", "foreign", "from", "grant", "group", "having", "in", "initially", "intersect",
		"into", "lateral", "leading", "limit", "localtime", "localtimestamp", "not", "null",
		"offset", "on", "only", "or", "order", "placing", "primary", "references", "returning",
		"select", "some", "symmetric", "system_user", "table", "then", "to", "trailing", "true",
		"union", "unique", "user", "using", "variadic", "when", "where", "window", "with":
		return true
	}
	return false
}
