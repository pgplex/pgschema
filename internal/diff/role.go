package diff

import (
	"fmt"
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
// goes after them (DROP ROLE), once the schema's steps have removed what
// they can of the role's privileges.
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
			if options := roleOptions(role, nil); len(options) > 0 {
				statement += " WITH " + strings.Join(options, " ")
			}
			creates = append(creates, roleStep(DiffOperationCreate, &ir.Role{Name: name}, statement+";"))
		default:
			options := roleOptions(role, existing)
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
		pair := ir.RoleMembershipPair{Role: membership.Role, Member: membership.Member}
		rows[pair] = append(rows[pair], membership)
	}
	var grants []Diff
	for _, pair := range config.Memberships() {
		for _, name := range []string{pair.Role, pair.Member} {
			if !current.Existing[name] && !config.Creates(name) {
				return nil, nil, fmt.Errorf("role %s is named in a membership of [cluster] but does not exist on the target database and has no cluster.roles.%s section to create it", ir.QuoteIdentifier(name), name)
			}
		}
		existing := rows[pair]
		if len(existing) == 0 {
			grants = append(grants, Diff{
				Statements: []SQLStatement{{
					SQL:                 fmt.Sprintf("GRANT %s TO %s;", ir.QuoteIdentifier(pair.Role), ir.QuoteIdentifier(pair.Member)),
					CanRunInTransaction: true,
				}},
				Type:      DiffTypeRoleMembership,
				Operation: DiffOperationCreate,
				Path:      Path(pair.Role, pair.Member),
				Source:    &ir.RoleMembership{Role: pair.Role, Member: pair.Member},
			})
			continue
		}
		usable := false
		for _, row := range existing {
			usable = usable || row.Usable()
		}
		if !usable {
			return nil, nil, unusableMembershipError(pair, existing)
		}
	}

	first = append(first, creates...)
	first = append(first, alters...)
	first = append(first, grants...)
	return first, last, nil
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

// roleOptions returns the role options that put the written keys of want into
// effect. With existing nil the role is being created and every written key
// is spelled out; otherwise only the ones whose value differs. A key that is
// not written is never an option: PostgreSQL's default applies to a new role,
// and an existing one keeps what it has.
func roleOptions(want ir.RoleConfig, existing *ir.Role) []string {
	var options []string
	flag := func(want *bool, has func(*ir.Role) bool, keyword string) {
		if want == nil || (existing != nil && has(existing) == *want) {
			return
		}
		if !*want {
			keyword = "NO" + keyword
		}
		options = append(options, keyword)
	}
	flag(want.Superuser, func(role *ir.Role) bool { return role.Superuser }, "SUPERUSER")
	flag(want.CreateDB, func(role *ir.Role) bool { return role.CreateDB }, "CREATEDB")
	flag(want.CreateRole, func(role *ir.Role) bool { return role.CreateRole }, "CREATEROLE")
	flag(want.Inherit, func(role *ir.Role) bool { return role.Inherit }, "INHERIT")
	flag(want.Login, func(role *ir.Role) bool { return role.Login }, "LOGIN")
	flag(want.Replication, func(role *ir.Role) bool { return role.Replication }, "REPLICATION")
	flag(want.BypassRLS, func(role *ir.Role) bool { return role.BypassRLS }, "BYPASSRLS")
	if want.ConnectionLimit != nil && (existing == nil || existing.ConnectionLimit != *want.ConnectionLimit) {
		options = append(options, fmt.Sprintf("CONNECTION LIMIT %d", *want.ConnectionLimit))
	}
	return options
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
		"pgschema leaves the options of an existing membership alone. To make it usable, run: GRANT %s TO %s WITH INHERIT TRUE, SET TRUE;",
		member, role, grantedBy, member, role, member)
}
