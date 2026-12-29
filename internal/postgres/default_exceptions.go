package postgres

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// The plan database has built-in defaults. A REVOKE on an individual
// table can therefore be a no-op there but matter on the target. Likewise
// for an explicit GRANT EXECUTE TO PUBLIC after a global revoke.
//
// Have PostgreSQL resolve those object lists (including routine overloads)
// by granting the same privileges to a temporary stub. Consume the stub's
// ACL during inspection, before diffing. Never execute a global ACL here.
type DefaultExceptions map[string]string // temporary grantee -> real grantee

// MarkDefaultExceptions copies only object grants that conflict with a
// selected default. Stub roles are scoped to this planning run.
func MarkDefaultExceptions(sql, schema string, defaults *ir.GlobalDefaults, ignore *ir.IgnoreConfig) (string, DefaultExceptions, error) {
	if defaults == nil || len(defaults.Changes) == 0 {
		return sql, nil, nil
	}
	markers := make(DefaultExceptions)
	code := maskNonCode(sql)
	var out strings.Builder
	last := 0
	for _, span := range splitStatementSpans(code) {
		t := tokenize(code[span.start:span.end])
		if len(t) < 6 || !(t[0].isKeyword("grant") || t[0].isKeyword("revoke")) {
			continue
		}
		grantees := granteeList(t)
		if len(grantees) == 0 {
			continue
		}
		end := len(t) - len(grantees) - 1
		start := 1
		// PostgreSQL combines repeated grants to the same marker, keeping
		// the stronger one. A full revoke must win over an option-only
		// revoke regardless of statement order, so give it the stronger
		// marker and decode the flag in Collect.
		option := " WITH GRANT OPTION"
		if t[0].isKeyword("revoke") && t[1].isKeyword("grant") {
			start = 4 // GRANT OPTION FOR
			option = ""
		}
		if start >= end {
			continue
		}
		for len(grantees) > 0 {
			if grantees[0].isKeyword("group") && len(grantees) > 1 {
				grantees = grantees[1:]
			}
			name := grantees[0].text
			if name == "public" {
				name = "PUBLIC"
			}
			for _, change := range defaults.Changes {
				if change.GranteeName() != name || change.Creator == change.Grantee || ignore.ShouldIgnorePrivilege(name) ||
					t[0].isKeyword("grant") != (change.Access == ir.DefaultNone) {
					continue
				}
				// Only mirror schema objects. Never grant on a database,
				// foreign server, or another cluster-wide object.
				if !matchesDefault(t[start:end], change) {
					continue
				}
				if !inManagedSchema(t[start:end], schema) {
					return "", nil, fmt.Errorf("object privilege overriding a database-wide default refers outside the managed schema %s", ir.QuoteIdentifier(schema))
				}
				marker := "acl_" + GenerateTempSchemaName()
				for existing, grantee := range markers {
					if grantee == name {
						marker = existing
						break
					}
				}
				markers[marker] = name
				out.WriteString(sql[last:span.start])
				last = span.start
				fmt.Fprintf(&out, " GRANT %s TO %s%s; ", sql[span.start+t[start].pos:span.start+t[end-1].end], marker, option)
				break
			}
			if len(grantees) < 2 || !grantees[1].isKeyword(",") {
				break
			}
			grantees = grantees[2:]
		}
	}
	if len(markers) == 0 {
		return sql, nil, nil
	}
	out.WriteString(sql[last:])
	return out.String(), markers, nil
}

// Never copy grants to an explicitly named object outside the temporary
// schema. Types inside a routine signature can belong to other schemas.
func inManagedSchema(tokens []sqlToken, schema string) bool {
	for i, token := range tokens {
		if token.depth != 0 {
			continue
		}
		if token.isKeyword(".") && (i == 0 || tokens[i-1].text != schema) {
			return false
		}
		if token.isKeyword("in") && i+1 < len(tokens) && tokens[i+1].isKeyword("schema") {
			for j := i + 2; j < len(tokens); j += 2 {
				if tokens[j].text != schema {
					return false
				}
			}
		}
	}
	return true
}

func matchesDefault(t []sqlToken, change ir.GlobalDefaultChange) bool {
	matched := false
	for i, token := range t {
		if token.depth != 0 || token.quoted {
			continue
		}
		if token.isKeyword("on") && i+1 < len(t) {
			if !matched {
				return false
			}
			next := t[i+1]
			if next.isKeyword("all") && i+2 < len(t) {
				next = t[i+2]
			}
			if next.quoted || i+2 == len(t) || t[i+2].isKeyword(",") || t[i+2].isKeyword(".") {
				return change.ObjectType == "TABLES"
			}
			switch next.text {
			case "table", "tables":
				return change.ObjectType == "TABLES"
			case "sequence", "sequences":
				return change.ObjectType == "SEQUENCES"
			case "function", "procedure", "routine", "functions", "procedures", "routines":
				return change.ObjectType == "FUNCTIONS"
			case "type", "domain":
				return change.ObjectType == "TYPES"
			}
			return false
		}
		if (token.isKeyword("all") || strings.EqualFold(token.text, change.Privilege)) && (i+1 == len(t) || !t[i+1].isKeyword("(")) {
			matched = true
		}
	}
	return false
}

// Collect replaces the temporary ACLs with exceptions for the real roles.
func (markers DefaultExceptions) Collect(schema *ir.Schema, defaults *ir.GlobalDefaults) {
	if len(markers) == 0 {
		return
	}
	schema.Privileges = slices.DeleteFunc(schema.Privileges, func(p *ir.Privilege) bool {
		name, ok := markers[p.Grantee]
		if ok {
			p.Grantee = name
			p.WithGrantOption = !p.WithGrantOption // true for option-only revokes
			defaults.Exceptions = append(defaults.Exceptions, p)
		}
		return ok
	})
	schema.ColumnPrivileges = slices.DeleteFunc(schema.ColumnPrivileges, func(p *ir.ColumnPrivilege) bool {
		return markers[p.Grantee] != ""
	})
	slices.SortFunc(defaults.Exceptions, func(a, b *ir.Privilege) int {
		return strings.Compare(a.GetObjectKey(), b.GetObjectKey())
	})
}
