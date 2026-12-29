package diff

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// GenerateClusterMigration compares the [cluster] table with the target's
// roles and memberships. Unlike the schema, the desired side is the config
// itself: role attributes and memberships compare directly with the catalogs,
// and nothing is run on a plan database.
//
// first goes before the schema's steps (CREATE ROLE, ALTER ROLE, GRANT), so
// the schema can grant to and be owned by a role the same plan creates. last
// goes after them (REVOKE, DROP ROLE), once the schema's steps have
// finished using the old privileges.
func GenerateClusterMigration(config *ir.ClusterConfig, current *ir.Cluster) (first, last []Diff, err error) {
	if config == nil || current == nil {
		return nil, nil, nil
	}

	// PostgreSQL shortens a longer name with no more than a notice. The role
	// would exist under another name than the config's, and every later plan
	// would create it again.
	for _, name := range config.ReferencedRoles() {
		if current.MaxNameLength > 0 && len(name) > current.MaxNameLength {
			return nil, nil, fmt.Errorf("[cluster] names role %s, which is %d bytes long, and the target keeps %d", ir.QuoteIdentifier(name), len(name), current.MaxNameLength)
		}
	}

	var creates, alters []Diff
	for _, name := range config.RoleNames() {
		role := config.Roles[name]
		if name == current.BootstrapSuperuser {
			return nil, nil, fmt.Errorf("cluster.roles.%s: %s is the superuser the cluster was initialized with and cannot be managed", name, ir.QuoteIdentifier(name))
		}
		existing, exists := current.Roles[name]
		options, err := roleOptions(role, existing)
		if err != nil {
			return nil, nil, fmt.Errorf("cluster.roles.%s: %w", name, err)
		}
		switch {
		case role.Absent():
			if !exists {
				continue
			}
			if name == current.CurrentUser || name == current.SessionUser {
				return nil, nil, connectedRoleError("drop", name)
			}
			last = append(last, roleStep(DiffOperationDrop, existing, fmt.Sprintf("DROP ROLE %s;", ir.QuoteIdentifier(name))))
		case !exists:
			statement := "CREATE ROLE " + ir.QuoteIdentifier(name)
			if len(options) > 0 {
				statement += " WITH " + strings.Join(options, " ")
			}
			creates = append(creates, roleStep(DiffOperationCreate, &ir.Role{Name: name}, statement+";"))
		default:
			if len(options) == 0 {
				continue
			}
			if name == current.CurrentUser || name == current.SessionUser {
				return nil, nil, connectedRoleError("alter", name)
			}
			alters = append(alters, roleStep(DiffOperationAlter, existing,
				fmt.Sprintf("ALTER ROLE %s WITH %s;", ir.QuoteIdentifier(name), strings.Join(options, " "))))
		}
	}

	rows := make(map[ir.RoleMembershipPair][]*ir.RoleMembership)
	for _, membership := range current.Memberships {
		if !config.Creates(membership.Role) {
			continue
		}
		pair := membership.Pair()
		rows[pair] = append(rows[pair], membership)
	}
	options := config.MembershipOptions()
	var grants, reductions []Diff
	demotions := make(map[ir.RoleMembershipPair]bool)
	for _, pair := range config.Memberships() {
		if !current.Existing[pair.Member] && !config.Creates(pair.Member) {
			return nil, nil, fmt.Errorf("role %s is named in a membership of [cluster] but does not exist on the target database and has no cluster.roles.%s section to create it", ir.QuoteIdentifier(pair.Member), pair.Member)
		}
		existing := rows[pair]
		delete(rows, pair)
		want, explicit := options[pair]
		if !current.MultipleGrantors && (want.Inherit != nil || want.Set != nil) {
			return nil, nil, fmt.Errorf("membership of %s in %s: INHERIT and SET require PostgreSQL 16 or later", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
		}
		if len(existing) == 0 {
			grants = append(grants, createMembership(current, pair, want))
			continue
		}
		if !explicit {
			if !slices.ContainsFunc(existing, (*ir.RoleMembership).Usable) {
				return nil, nil, unusableMembershipError(pair, existing)
			}
			continue
		}
		increase, reduction, err := alterMembership(current, pair, existing, want)
		if err != nil {
			return nil, nil, err
		}
		if len(increase.Statements) > 0 {
			grants = append(grants, increase)
		}
		if len(reduction.Statements) > 0 {
			reductions = append(reductions, reduction)
			if want.Admin != nil && !*want.Admin && slices.ContainsFunc(existing, func(m *ir.RoleMembership) bool { return m.Admin }) {
				demotions[pair] = true
			}
		}
	}

	first = append(first, creates...)
	first = append(first, alters...)
	revokes, err := revokeMemberships(current, rows, demotions)
	if err != nil {
		return nil, nil, err
	}
	// When reversing memberships, PostgreSQL would reject a new grant
	// before the old link is removed. Otherwise retain access through DDL.
	revokeFirst, err := config.RevokeBeforeGrant(current)
	if err != nil {
		return nil, nil, err
	}
	last = slices.Concat(reductions, last)
	if revokeFirst {
		first = append(first, revokes...)
	} else {
		last = slices.Concat(revokes, last)
	}
	first = append(first, grants...)
	return first, last, nil
}

// revokeMemberships removes each unlisted pair, in catalog order except
// where a grant depends on another member's ADMIN option. Revoke those
// grants first. Never CASCADE into a membership the user wants to keep.
func revokeMemberships(current *ir.Cluster, extra map[ir.RoleMembershipPair][]*ir.RoleMembership, demotions map[ir.RoleMembershipPair]bool) ([]Diff, error) {
	if len(extra) == 0 && len(demotions) == 0 {
		return nil, nil
	}
	dependents := make(map[ir.RoleMembershipPair][]ir.RoleMembershipPair)
	if current.MultipleGrantors {
		for _, row := range current.Memberships {
			grantor := ir.RoleMembershipPair{Role: row.Role, Member: row.Grantor}
			if row.Grantor == current.BootstrapSuperuser {
				continue
			}
			grants := extra[grantor]
			losesAdmin := demotions[grantor] || (len(grants) > 0 && !slices.ContainsFunc(grants, current.ProtectedAdmin))
			if !losesAdmin {
				continue
			}
			if extra[row.Pair()] == nil || current.ProtectedAdmin(row) {
				return nil, fmt.Errorf("cannot revoke %s from %s: the grant to %s depends on that administrator. Move the grant to another administrator before removing %s",
					ir.QuoteIdentifier(row.Role), ir.QuoteIdentifier(row.Grantor), ir.QuoteIdentifier(row.Member), ir.QuoteIdentifier(row.Grantor))
			}
			dependents[grantor] = append(dependents[grantor], row.Pair())
		}
	}

	var revokes []Diff
	var visit func(ir.RoleMembershipPair)
	visit = func(pair ir.RoleMembershipPair) {
		rows := extra[pair]
		if len(rows) == 0 {
			return
		}
		delete(extra, pair)
		for _, dependent := range dependents[pair] {
			visit(dependent)
		}
		step := Diff{
			Type: DiffTypeRoleMembership, Operation: DiffOperationDrop,
			Path: Path(pair.Role, pair.Member), Source: rows[0],
		}
		for _, row := range rows {
			if current.ProtectedAdmin(row) {
				continue
			}
			sql := fmt.Sprintf("REVOKE %s FROM %s", ir.QuoteIdentifier(row.Role), ir.QuoteIdentifier(row.Member))
			if current.MultipleGrantors {
				sql += " GRANTED BY " + ir.QuoteIdentifier(row.Grantor)
			}
			step.Statements = append(step.Statements, SQLStatement{SQL: sql + ";", CanRunInTransaction: true})
		}
		if len(step.Statements) > 0 {
			revokes = append(revokes, step)
		}
	}
	for _, row := range current.Memberships {
		visit(row.Pair())
	}
	return revokes, nil
}

func roleStep(operation DiffOperation, role *ir.Role, statement string) Diff {
	return Diff{
		Statements: []SQLStatement{{SQL: statement, CanRunInTransaction: true}},
		Type:       DiffTypeRole,
		Operation:  operation,
		Path:       Path(role.Name),
		Source:     role,
	}
}

// roleOptions spells out the configured options on CREATE. On ALTER,
// use CREATE ROLE defaults for omitted flags and connection limit.
// Password expiry is managed only when explicitly configured.
func roleOptions(want ir.RoleConfig, existing *ir.Role) ([]string, error) {
	creating := existing == nil
	if creating {
		existing = &ir.Role{}
	}
	var options []string
	flag := func(value *bool, current, defaultValue bool, keyword string) {
		if value == nil {
			if creating {
				return
			}
			value = &defaultValue
		}
		if !creating && current == *value {
			return
		}
		if !*value {
			keyword = "NO" + keyword
		}
		options = append(options, keyword)
	}
	flag(want.Superuser, existing.Superuser, false, "SUPERUSER")
	flag(want.CreateDB, existing.CreateDB, false, "CREATEDB")
	flag(want.CreateRole, existing.CreateRole, false, "CREATEROLE")
	flag(want.Inherit, existing.Inherit, true, "INHERIT")
	flag(want.Login, existing.Login, false, "LOGIN")
	flag(want.Replication, existing.Replication, false, "REPLICATION")
	flag(want.BypassRLS, existing.BypassRLS, false, "BYPASSRLS")
	limit := -1
	if want.ConnectionLimit != nil {
		limit = *want.ConnectionLimit
	}
	if (creating && want.ConnectionLimit != nil) || (!creating && existing.ConnectionLimit != limit) {
		options = append(options, fmt.Sprintf("CONNECTION LIMIT %d", limit))
	}
	expiry, err := want.PasswordExpiry()
	if err != nil {
		return nil, err
	}
	if expiry != "" && expiry != existing.ValidUntil {
		options = append(options, "VALID UNTIL '"+expiry+"'")
	}
	return options, nil
}

// connectedRoleError refuses a plan that would change the role running it.
// PostgreSQL refuses to drop the current user, and a role that alters itself
// can end up unable to finish the plan.
func connectedRoleError(action, name string) error {
	return fmt.Errorf("the plan would %s role %s, which is the role running it; connect as another role to %s it", action, ir.QuoteIdentifier(name), action)
}

// IsConnectedRoleChange reports whether a plan step of the given type,
// operation and path alters or drops role. Apply checks a saved plan with it:
// the role applying a plan can differ from the one that made it.
func IsConnectedRoleChange(stepType, operation, path, role string) bool {
	if stepType != DiffTypeRole.String() {
		return false
	}
	if operation != DiffOperationAlter.String() && operation != DiffOperationDrop.String() {
		return false
	}
	names := SplitPath(path)
	return len(names) == 1 && names[0] == role
}

// unusableMembershipError reports a declared membership whose rows give the
// member neither the role's privileges nor SET ROLE. A plain GRANT cannot be
// relied on to repair it: recorded under the grantor of an existing row it
// succeeds with a notice and changes nothing, so every plan would propose it
// again, and which grantor it lands under depends on who applies.
func unusableMembershipError(pair ir.RoleMembershipPair, rows []*ir.RoleMembership) error {
	var grantors []string
	for _, row := range rows {
		if row.Grantor != "" {
			grantors = append(grantors, ir.QuoteIdentifier(row.Grantor))
		}
	}
	grantedBy := ""
	if len(grantors) > 0 {
		grantedBy = ", granted by " + strings.Join(grantors, ", ")
	}
	role, member := ir.QuoteIdentifier(pair.Role), ir.QuoteIdentifier(pair.Member)
	return fmt.Errorf("[cluster] declares %s a member of %s, and the target has that membership%s, but without INHERIT or SET, so %s cannot use the role. "+
		"A name alone leaves existing options unchanged. To make it usable, run: GRANT %s TO %s WITH INHERIT TRUE, SET TRUE;",
		member, role, grantedBy, member, role, member)
}
