package postgres

import (
	"fmt"
	"regexp"
	"strings"
)

// Move is a declaration in a standalone SQL line comment. The caller resolves
// the names relative to the managed schema, never through search_path.
type Move struct {
	Kind     string
	From, To []string
}

var movedPrefix = regexp.MustCompile(`^pgschema[ \t]*:[ \t]*moved`)

// Moves reads only real comments, including those in expanded include files.
// In particular, examples inside function bodies must never authorize DDL.
func Moves(text string) ([]Move, error) {
	if !strings.Contains(text, "pgschema") {
		return nil, nil
	}
	var moves []Move
	offset := 0
	for _, segment := range splitDollarQuotedSegments(text) {
		start := offset
		offset += len(segment.text)
		if segment.quoted {
			continue
		}
		s := segment.text
		for i := 0; i < len(s); {
			if s[i] == '"' {
				i = skipQuotedIdentifier(s, i)
				continue
			}
			if strings.HasPrefix(s[i:], "--") {
				end := lineCommentEnd(s, i)
				line := strings.TrimSpace(s[i+2 : end])
				if prefix := movedPrefix.FindString(line); prefix != "" {
					before := text[:start+i]
					last := strings.LastIndexAny(before, "\r\n")
					m, valid := parseMove(line[len(prefix):])
					if !valid || strings.TrimSpace(before[last+1:]) != "" {
						return nil, fmt.Errorf("invalid pgschema:moved at line %d: expected a standalone -- pgschema:moved kind old_name -> new_name", strings.Count(before, "\n")+1)
					}
					moves = append(moves, m)
				}
				i = end
				continue
			}
			i = max(i+1, skipStringOrComment(s, i))
		}
	}
	return moves, nil
}

func parseMove(text string) (Move, bool) {
	kind, i, ok := parseUnquotedIdent(text, 0)
	if !ok || skipSpace(text, 0) == 0 || skipSpace(text, i) == i {
		return Move{}, false
	}
	if kind == "materialized" {
		var word string
		word, i, ok = parseUnquotedIdent(text, i)
		if !ok || word != "view" || skipSpace(text, i) == i {
			return Move{}, false
		}
		kind = "materialized_view"
	}
	// Reuse the SQL identifier lexer: double quotes, doubled quotes and
	// unquoted ASCII case folding have the same meaning as in the DDL.
	path := func() []string {
		var parts []string
		for {
			name, end, ok := parseIdent(text, i)
			if !ok || len(name) > 63 || strings.IndexByte(name, 0) >= 0 {
				return nil
			}
			parts = append(parts, name)
			i = skipSpace(text, end)
			if i == len(text) || text[i] != '.' {
				return parts
			}
			i++
		}
	}
	from := path()
	if from == nil || !strings.HasPrefix(text[i:], "->") {
		return Move{}, false
	}
	i += 2
	to := path()
	return Move{Kind: kind, From: from, To: to}, to != nil && i == len(text)
}
