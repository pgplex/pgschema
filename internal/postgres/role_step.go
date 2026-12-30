package postgres

import (
	"fmt"
	"strconv"
	"strings"
)

// RoleOptionKeywords reads a CREATE or ALTER ROLE step. A saved plan may
// have been reformatted. Match its metadata after PostgreSQL identifier
// folding and keep quoted names, comments and literals out of the options.
func RoleOptionKeywords(sql, operation, name string) (map[string]bool, bool) {
	tokens := tokenize(maskNonCode(sql))
	if len(tokens) < 3 || !tokens[0].isKeyword(operation) || !tokens[1].isKeyword("role") || tokens[2].text != name {
		return nil, false
	}
	options := make(map[string]bool)
	for _, token := range tokens[3:] {
		if token.isKeyword(";") {
			break
		}
		if !token.quoted {
			options[token.text] = true
		}
	}
	return options, true
}

// RoleConnectionLimit reads the CONNECTION LIMIT of a CREATE or ALTER ROLE
// step, matched like RoleOptionKeywords. Only a number counts as a limit.
func RoleConnectionLimit(sql, operation, name string) (int, bool) {
	masked := maskNonCode(sql)
	tokens := tokenize(masked)
	if len(tokens) < 3 || !tokens[0].isKeyword(operation) || !tokens[1].isKeyword("role") || tokens[2].text != name {
		return 0, false
	}
	for i := 3; i+1 < len(tokens) && !tokens[i].isKeyword(";"); i++ {
		if !tokens[i].isKeyword("connection") || !tokens[i+1].isKeyword("limit") {
			continue
		}
		// The tokenizer splits a number into digits.
		number := strings.TrimLeft(masked[tokens[i+1].end:], " \t\r\n")
		end := 0
		if strings.HasPrefix(number, "-") || strings.HasPrefix(number, "+") {
			end = 1
		}
		for end < len(number) && number[end] >= '0' && number[end] <= '9' {
			end++
		}
		limit, err := strconv.Atoi(number[:end])
		return limit, err == nil
	}
	return 0, false
}

// NewOwner reads the target of an ownership step, including saved plans
// with changed capitalization or comments between the keywords.
func NewOwner(sql string) (string, bool) {
	tokens := tokenize(maskNonCode(sql))
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].isKeyword("owner") && tokens[i+1].isKeyword("to") {
			return tokens[i+2].text, true
		}
	}
	return "", false
}

// MembershipChange describes one saved membership statement. A nil option
// keeps an existing grant's value or uses PostgreSQL's default for a new row.
type MembershipChange struct {
	Grantor             string
	Admin, Inherit, Set *bool
}

// ParseMembershipStep accepts the single-pair forms emitted by the planner.
// An option-only REVOKE leaves the membership itself in place.
func ParseMembershipStep(sql, operation, role, member string, pg16 bool) (MembershipChange, error) {
	var change MembershipChange
	tokens, err := roleStatementTokens(sql, "membership statement")
	if err != nil {
		return change, err
	}
	invalid := fmt.Errorf("membership statement does not match the plan step")
	grant := tokens.take("grant")
	direction := "to"
	if !grant {
		if !tokens.take("revoke") {
			return change, invalid
		}
		direction = "from"
		if !pg16 && tokens.take("admin", "option", "for") {
			change.Admin = new(false)
		}
	}
	takeRole := func() string {
		if len(tokens) == 0 {
			return ""
		}
		token := tokens[0]
		tokens = tokens[1:]
		if !token.quoted && (!isIdentStart(token.text[0]) || pseudoRoles[token.text] || reservedRoleWord(token.text)) {
			return ""
		}
		return token.text
	}
	if role == "" || member == "" || takeRole() != role || !tokens.take(direction) || takeRole() != member {
		return change, invalid
	}
	if grant && tokens.take("with") {
		for {
			if len(tokens) < 2 {
				return change, invalid
			}
			key, value := tokens[0], tokens[1]
			tokens = tokens[2:]
			adminOption := key.isKeyword("admin") && value.isKeyword("option")
			if !pg16 && !adminOption {
				return change, fmt.Errorf("PostgreSQL 15 only supports WITH ADMIN OPTION")
			}
			enabled := adminOption || value.isKeyword("true")
			if !enabled && !value.isKeyword("false") {
				return change, invalid
			}
			switch {
			case key.isKeyword("admin") && change.Admin == nil:
				change.Admin = &enabled
			case key.isKeyword("inherit") && change.Inherit == nil:
				change.Inherit = &enabled
			case key.isKeyword("set") && change.Set == nil:
				change.Set = &enabled
			default:
				return change, invalid
			}
			if !tokens.take(",") {
				break
			}
		}
	}
	if pg16 && tokens.take("granted", "by") {
		change.Grantor = takeRole()
		if change.Grantor == "" {
			return change, invalid
		}
	}
	tokens.take(";")
	if len(tokens) != 0 {
		return change, invalid
	}
	switch operation {
	case "create":
		if !grant {
			return change, invalid
		}
	case "drop":
		if grant || change.Admin != nil {
			return change, invalid
		}
	case "alter":
		if change.Admin == nil && change.Inherit == nil && change.Set == nil {
			return change, invalid
		}
		if pg16 && change.Grantor == "" {
			return change, fmt.Errorf("changing membership options requires GRANTED BY on PostgreSQL 16 and later")
		}
	default:
		return change, invalid
	}
	return change, nil
}
