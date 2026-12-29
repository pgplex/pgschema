package diff

import (
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// A new membership uses the applying account's grantor. When changing an
// existing grant on 16+, name its grantor so applying as a different account
// cannot silently add another row instead.
func membershipSQL(pair ir.RoleMembershipPair, options ir.MembershipConfig, pg16 bool, existing *ir.RoleMembership) SQLStatement {
	role, member := ir.QuoteIdentifier(pair.Role), ir.QuoteIdentifier(pair.Member)
	sql := "GRANT " + role + " TO " + member
	if !pg16 {
		if options.Admin != nil && *options.Admin {
			sql += " WITH ADMIN OPTION"
		} else if existing != nil {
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
		if existing != nil {
			sql += " GRANTED BY " + ir.QuoteIdentifier(existing.Grantor)
		}
	}
	return SQLStatement{SQL: sql + ";", CanRunInTransaction: true}
}

func createMembership(pair ir.RoleMembershipPair, want ir.MembershipConfig, pg16 bool) Diff {
	return Diff{
		Type: DiffTypeRoleMembership, Operation: DiffOperationCreate,
		Path:       Path(pair.Role, pair.Member),
		Source:     &ir.RoleMembership{Role: pair.Role, Member: pair.Member},
		Statements: []SQLStatement{membershipSQL(pair, want, pg16, nil)},
	}
}

// Each option describes the member's effective direct access. Enabling it
// takes one grant. Disabling it requires changing every row that supplies it.
// Fold all changes to one grantor into a single GRANT, in catalog order.
func alterMembership(current *ir.Cluster, pair ir.RoleMembershipPair, rows []*ir.RoleMembership, want ir.MembershipConfig) (Diff, bool, error) {
	change := Diff{
		Type: DiffTypeRoleMembership, Operation: DiffOperationAlter,
		Path: Path(pair.Role, pair.Member), Source: rows[0],
	}
	var admin, inherit, set bool
	var target *ir.RoleMembership
	for _, row := range rows {
		admin = admin || row.Admin
		inherit = inherit || row.Inherit
		set = set || row.Set
		if current.CreatorAdmin(row) {
			if want.Admin != nil && !*want.Admin {
				return Diff{}, false, fmt.Errorf("cannot remove the automatic creator ADMIN grant for %s in %s", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
			}
			continue
		}
		if target == nil || row.Grantor == current.BootstrapSuperuser {
			target = row
		}
	}

	enable := func(want *bool, have bool) bool { return want != nil && *want && !have }
	increases := enable(want.Admin, admin) || enable(want.Inherit, inherit) || enable(want.Set, set)
	if increases && target == nil {
		return Diff{}, false, fmt.Errorf("cannot change the automatic creator grant for %s in %s; grant a separate membership first", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
	}
	for _, row := range rows {
		option := func(value *bool, effective, onRow bool) *bool {
			if value == nil || *value == effective {
				return nil
			}
			if (*value && row == target) || (!*value && onRow) {
				return value
			}
			return nil
		}
		update := ir.MembershipConfig{
			Admin:   option(want.Admin, admin, row.Admin),
			Inherit: option(want.Inherit, inherit, row.Inherit),
			Set:     option(want.Set, set, row.Set),
		}
		if update.Admin == nil && update.Inherit == nil && update.Set == nil {
			continue
		}
		change.Statements = append(change.Statements, membershipSQL(pair, update, current.MultipleGrantors, row))
	}
	return change, increases, nil
}
