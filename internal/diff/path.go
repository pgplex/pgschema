package diff

import "strings"

// Path joins the names that lead to an object into the path of a change:
// schema.table for a table, schema.table.column for a column. A name that
// holds a dot or a double quote is written in double quotes, with a quote
// inside it doubled, so SplitPath gives back the same names.
func Path(names ...string) string {
	return joinQuoted(".", names...)
}

// joinQuoted joins names with sep. A name that holds sep or a double quote is
// written in double quotes, with a quote inside it doubled, so that distinct
// lists of names never read the same.
func joinQuoted(sep string, names ...string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name
		if strings.ContainsAny(name, sep+`"`) {
			parts[i] = `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		}
	}
	return strings.Join(parts, sep)
}

// SplitPath returns the names that Path joined. A path that Path did not
// write (a privilege path, or one from an older plan file) is split on every
// dot: a part is taken as quoted only when it opens with a double quote and
// its closing quote is followed by a dot or by the end of the path.
func SplitPath(path string) []string {
	var names []string
	for {
		if name, rest, ok := cutQuotedName(path); ok {
			names = append(names, name)
			if rest == "" {
				return names
			}
			path = rest[1:]
			continue
		}
		name, rest, more := strings.Cut(path, ".")
		names = append(names, name)
		if !more {
			return names
		}
		path = rest
	}
}

// cutQuotedName reads a quoted name from the start of path. rest is what
// follows the closing quote: empty, or starting with the dot before the next
// name.
func cutQuotedName(path string) (name, rest string, ok bool) {
	if !strings.HasPrefix(path, `"`) {
		return "", "", false
	}
	var b strings.Builder
	for i := 1; i < len(path); i++ {
		if path[i] != '"' {
			b.WriteByte(path[i])
			continue
		}
		if i+1 < len(path) && path[i+1] == '"' {
			b.WriteByte('"')
			i++
			continue
		}
		rest = path[i+1:]
		if rest != "" && rest[0] != '.' {
			return "", "", false
		}
		return b.String(), rest, true
	}
	return "", "", false
}
