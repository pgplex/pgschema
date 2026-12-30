package diff

import (
	"slices"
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

// plainGrantDefaults fills the options an entry leaves out with those of a
// plain GRANT role TO member: no ADMIN, SET allowed, and INHERIT following
// the member's own attribute. An entry therefore describes the whole grant,
// like a role section describes every attribute. Before PostgreSQL 16 a grant
// has only ADMIN.
func plainGrantDefaults(config *ir.ClusterConfig, current *ir.Cluster, member string, want ir.MembershipConfig) ir.MembershipConfig {
	if want.Admin == nil {
		want.Admin = new(false)
	}
	if !current.MultipleGrantors {
		return want
	}
	if want.Set == nil {
		want.Set = new(true)
	}
	if want.Inherit == nil {
		inherit := !slices.Contains(current.ExternalNoInherit, member)
		if role, managed := config.Roles[member]; managed {
			inherit = role.Inherit == nil || *role.Inherit
		}
		want.Inherit = &inherit
	}
	return want
}

// createMembership writes the options as declared, so PostgreSQL supplies
// the rest. protected means the member holds only the automatic creator
// grant on an existing role.
func createMembership(current *ir.Cluster, pair ir.RoleMembershipPair, want ir.MembershipConfig, protected bool) Diff {
	grant := &ir.RoleMembership{Role: pair.Role, Member: pair.Member}
	// Only a role with a section is created, and only if it is missing.
	creating := current.Roles[pair.Role] == nil && !current.Existing[pair.Role]
	creator := creating && pair.Member == current.CurrentUser && !current.CurrentUserSuperuser
	if current.MultipleGrantors && (protected || creator && want.Admin != nil && *want.Admin) {
		// CREATE ROLE supplies ADMIN to a non-superuser creator. Grant
		// only access, naming the creator so preflight also verifies that
		// ADMIN exists when a different login applies a saved plan. A
		// grant from the bootstrap superuser would edit the protected row.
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
// want has every option of the server's version, and rows has a grant besides
// the protected creator's, which is left as it is.
func alterMembership(current *ir.Cluster, pair ir.RoleMembershipPair, rows []*ir.RoleMembership, want ir.MembershipConfig) (Diff, Diff) {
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
		if current.CreatorAdmin(row) {
			continue
		}
		remove := ir.MembershipConfig{
			Admin:   disable(want.Admin, row.Admin),
			Inherit: disable(want.Inherit, row.Inherit),
			Set:     disable(want.Set, row.Set),
		}
		if remove.Admin != nil || remove.Inherit != nil || remove.Set != nil {
			reduction.Statements = append(reduction.Statements, membershipSQL(row, remove, current.MultipleGrantors))
		}
	}
	return increase, reduction
}
