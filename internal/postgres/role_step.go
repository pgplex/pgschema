package postgres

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

// MembershipGrantor reads the explicit GRANTED BY clause of a membership
// revoke, even when an identifier itself contains those words.
func MembershipGrantor(sql string) (string, bool) {
	return roleAfter(sql, "granted", "by")
}

// NewOwner reads the target of an ownership step, including saved plans
// with changed capitalization or comments between the keywords.
func NewOwner(sql string) (string, bool) {
	return roleAfter(sql, "owner", "to")
}

func roleAfter(sql, first, second string) (string, bool) {
	tokens := tokenize(maskNonCode(sql))
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].isKeyword(first) && tokens[i+1].isKeyword(second) {
			return tokens[i+2].text, true
		}
	}
	return "", false
}

// MembershipAccess starts with the defaults of a plain membership grant.
// An edited saved plan can specify the options explicitly on PostgreSQL 16+.
func MembershipAccess(sql string, defaultInherit bool) (inherit, set bool) {
	inherit, set = defaultInherit, true
	tokens := tokenize(maskNonCode(sql))
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i].isKeyword("set") && tokens[i+1].isKeyword("false") {
			set = false
		}
		if tokens[i].isKeyword("inherit") {
			if tokens[i+1].isKeyword("true") {
				inherit = true
			} else if tokens[i+1].isKeyword("false") {
				inherit = false
			}
		}
	}
	return inherit, set
}
