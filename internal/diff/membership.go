package diff

import (
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// Name the grantor when the plan depends on a specific grant. Otherwise
// applying as a different account could silently add another row instead.
func membershipSQL(grant *ir.RoleMembership, options ir.MembershipConfig, pg16 bool) SQLStatement {
	role, member := ir.QuoteIdentifier(grant.Role), ir.QuoteIdentifier(grant.Member)
	sql := "GRANT " + role + " TO " + member
	if !pg16 {
		if options.Admin != nil && *options.Admin {
			sql += " WITH ADMIN OPTION"
		} else if grant.Admin && options.Admin != nil {
			sql = "REVOKE ADMIN OPTION FOR " + role + " FROM " + member
		}
	} else {
		var clauses []string
		add := func(keyword string, value *bool) {
			if value != nil {
				if *value {
					clauses = append(clauses, keyword+" TRUE")
				} else {
					clauses = append(clauses, keyword+" FALSE")
				}
			}
		}
		add("ADMIN", options.Admin)
		add("INHERIT", options.Inherit)
		add("SET", options.Set)
		if len(clauses) > 0 {
			sql += " WITH " + strings.Join(clauses, ", ")
		}
		if grant.Grantor != "" {
			sql += " GRANTED BY " + ir.QuoteIdentifier(grant.Grantor)
		}
	}
	return SQLStatement{SQL: sql + ";", CanRunInTransaction: true}
}

func createMembership(current *ir.Cluster, pair ir.RoleMembershipPair, want ir.MembershipConfig) Diff {
	grant := &ir.RoleMembership{Role: pair.Role, Member: pair.Member}
	creator := current.Roles[pair.Role] == nil && pair.Member == current.CurrentUser && !current.CurrentUserSuperuser
	if current.MultipleGrantors && creator && want.Admin != nil && *want.Admin {
		// CREATE ROLE supplies ADMIN to a non-superuser creator. Grant
		// only access, naming the creator so preflight also verifies that
		// ADMIN exists when a different login applies a saved plan.
		want.Admin = nil
		grant.Grantor = pair.Member
	}
	return Diff{
		Type: DiffTypeRoleMembership, Operation: DiffOperationCreate,
		Path:       Path(pair.Role, pair.Member),
		Source:     grant,
		Statements: []SQLStatement{membershipSQL(grant, want, current.MultipleGrantors)},
	}
}

// Each option describes the member's effective direct access. Enabling it
// takes one grant. Disabling it requires changing every row that supplies it.
// Enable access before schema work and defer reductions until after any
// dependent revokes. Both phases describe one change to the membership.
func alterMembership(current *ir.Cluster, pair ir.RoleMembershipPair, rows []*ir.RoleMembership, want ir.MembershipConfig) (Diff, Diff, error) {
	increase := Diff{
		Type: DiffTypeRoleMembership, Operation: DiffOperationAlter,
		Path: Path(pair.Role, pair.Member), Source: rows[0],
	}
	reduction := increase
	var admin, inherit, set bool
	var target *ir.RoleMembership
	for _, row := range rows {
		admin = admin || row.Admin
		inherit = inherit || row.Inherit
		set = set || row.Set
		if current.CreatorAdmin(row) {
			if want.Admin != nil && !*want.Admin {
				return Diff{}, Diff{}, fmt.Errorf("cannot remove the automatic creator ADMIN grant for %s in %s", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
			}
			continue
		}
		if target == nil || row.Grantor == current.BootstrapSuperuser {
			target = row
		}
	}

	enable := func(value *bool, have bool) *bool {
		if value != nil && *value && !have {
			return value
		}
		return nil
	}
	access := ir.MembershipConfig{
		Admin:   enable(want.Admin, admin),
		Inherit: enable(want.Inherit, inherit),
		Set:     enable(want.Set, set),
	}
	if access.Admin != nil || access.Inherit != nil || access.Set != nil {
		if target == nil {
			return Diff{}, Diff{}, fmt.Errorf("cannot change the automatic creator grant for %s in %s; grant a separate membership first", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
		}
		increase.Statements = []SQLStatement{membershipSQL(target, access, current.MultipleGrantors)}
		reduction.Continuation = true
	}
	disable := func(value *bool, onRow bool) *bool {
		if value != nil && !*value && onRow {
			return value
		}
		return nil
	}
	for _, row := range rows {
		remove := ir.MembershipConfig{
			Admin:   disable(want.Admin, row.Admin),
			Inherit: disable(want.Inherit, row.Inherit),
			Set:     disable(want.Set, row.Set),
		}
		if remove.Admin != nil || remove.Inherit != nil || remove.Set != nil {
			reduction.Statements = append(reduction.Statements, membershipSQL(row, remove, current.MultipleGrantors))
		}
	}
	return increase, reduction, nil
}
