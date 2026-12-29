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
	tokens := tokenize(maskNonCode(sql))
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].isKeyword("granted") && tokens[i+1].isKeyword("by") {
			return tokens[i+2].text, true
		}
	}
	return "", false
}
