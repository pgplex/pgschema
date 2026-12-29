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
// grant or revoke, even when an identifier itself contains those words.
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

// MembershipAccess applies options from an edited saved grant to the
// existing membership, or to PostgreSQL's defaults for a new membership.
func MembershipAccess(sql string, inherit, set bool) (bool, bool) {
	tokens := tokenize(maskNonCode(sql))
	for i := 0; i+1 < len(tokens); i++ {
		value := tokens[i+1]
		if !value.isKeyword("true") && !value.isKeyword("false") {
			continue
		}
		switch {
		case tokens[i].isKeyword("set"):
			set = value.isKeyword("true")
		case tokens[i].isKeyword("inherit"):
			inherit = value.isKeyword("true")
		}
	}
	return inherit, set
}
