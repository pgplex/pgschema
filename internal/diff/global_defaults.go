package diff

import (
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// GlobalDefaultSteps compares two sparse ACLs. A missing entry on either
// side denotes the built-in privilege, including PUBLIC EXECUTE and USAGE.
// Dump starts from an empty set of deviations from those defaults.
func GlobalDefaultSteps(current, desired *ir.GlobalDefaults) []Diff {
	type transition struct{ from, to ir.DefaultAccess }
	changes := make(map[ir.GlobalDefaultKey]transition)
	if current != nil {
		for _, old := range current.Changes {
			changes[old.GlobalDefaultKey] = transition{old.Access, old.Baseline()}
		}
	}
	for _, want := range desired.Changes {
		tr, ok := changes[want.GlobalDefaultKey]
		if !ok {
			tr.from = want.Baseline()
		}
		tr.to = want.Access
		changes[want.GlobalDefaultKey] = tr
	}
	var keys []ir.GlobalDefaultKey
	for key, tr := range changes {
		if tr.from != tr.to {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, ir.GlobalDefaultKey.Compare)
	var steps []Diff
	for _, key := range keys {
		tr := changes[key]
		grantee := "PUBLIC"
		if key.Grantee != "" {
			grantee = ir.QuoteIdentifier(key.Grantee)
		}
		sql := "ALTER DEFAULT PRIVILEGES FOR ROLE " + ir.QuoteIdentifier(key.Creator) + " "
		op := DiffOperationAlter
		switch {
		case tr.to == ir.DefaultNone:
			sql += fmt.Sprintf("REVOKE %s ON %s FROM %s", key.Privilege, key.ObjectType, grantee)
			op = DiffOperationDrop
		case tr.from == ir.DefaultGrantOption:
			sql += fmt.Sprintf("REVOKE GRANT OPTION FOR %s ON %s FROM %s", key.Privilege, key.ObjectType, grantee)
		default:
			sql += fmt.Sprintf("GRANT %s ON %s TO %s", key.Privilege, key.ObjectType, grantee)
			if tr.to == ir.DefaultGrantOption {
				sql += " WITH GRANT OPTION"
			}
			if tr.from == ir.DefaultNone {
				op = DiffOperationCreate
			}
		}
		steps = append(steps, Diff{
			Type: DiffTypeGlobalDefaultPrivilege, Operation: op,
			Path:   Path(key.Creator, key.ObjectType, key.GranteeName(), key.Privilege),
			Source: key, Statements: []SQLStatement{{SQL: sql + ";", CanRunInTransaction: true}},
		})
	}
	return steps
}
