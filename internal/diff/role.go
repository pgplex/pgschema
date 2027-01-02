package diff

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// MissingRoleError is the error for a role that the target lacks and that no
// [cluster.roles] section creates. use says where the role is named, as in
// "is the [schema] owner in pgschema.toml".
func MissingRoleError(name, use string) error {
	return fmt.Errorf("role %s %s but does not exist on the target database; create it on the target first, or add a [cluster.roles] section for it in pgschema.toml, see https://www.pgschema.com/docs/cli/roles-memberships", ir.QuoteIdentifier(name), use)
}

// GenerateClusterMigration compares the [cluster] table with the target's
// roles and memberships. Unlike the schema, the desired side is the config
// itself: role attributes and memberships compare directly with the catalogs,
// and nothing is run on a plan database.
//
// first goes before the schema's steps (CREATE ROLE, ALTER ROLE, GRANT), so
// the schema can grant to and be owned by a role the same plan creates. last
// reduces memberships after the schema has finished using the old privileges.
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
		if !exists {
			statement := "CREATE ROLE " + ir.QuoteIdentifier(name)
			if options := roleOptions(role, nil); len(options) > 0 {
				statement += " WITH " + strings.Join(options, " ")
			}
			creates = append(creates, roleStep(DiffOperationCreate, &ir.Role{Name: name}, statement+";"))
			continue
		}
		options := roleOptions(role, existing)
		if len(options) == 0 {
			continue
		}
		if name == current.CurrentUser || name == current.SessionUser {
			return nil, nil, fmt.Errorf("the plan would alter role %s, which is the role running it; connect as another role to alter it", ir.QuoteIdentifier(name))
		}
		alters = append(alters, roleStep(DiffOperationAlter, existing,
			fmt.Sprintf("ALTER ROLE %s WITH %s;", ir.QuoteIdentifier(name), strings.Join(options, " "))))
	}

	rows := make(map[ir.RoleMembershipPair][]*ir.RoleMembership)
	for _, membership := range current.Memberships {
		// A grant between two roles without a section is not managed.
		if !config.Creates(membership.Role) && !config.Creates(membership.Member) {
			continue
		}
		pair := membership.Pair()
		rows[pair] = append(rows[pair], membership)
	}
	options := config.MembershipOptions()
	var grants, reductions []Diff
	demotions := make(map[ir.RoleMembershipPair]bool)
	for _, pair := range config.Memberships() {
		for _, name := range []string{pair.Member, pair.Role} {
			if !current.Existing[name] && !config.Creates(name) {
				return nil, nil, MissingRoleError(name, "is named in a membership under [cluster] in pgschema.toml")
			}
		}
		existing := rows[pair]
		delete(rows, pair)
		declared := options[pair]
		if !current.MultipleGrantors && (declared.Inherit != nil || declared.Set != nil) {
			return nil, nil, fmt.Errorf("membership of %s in %s: INHERIT and SET require PostgreSQL 16 or later", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
		}
		if len(existing) == 0 {
			grants = append(grants, createMembership(current, pair, declared, false))
			continue
		}
		// The creator's automatic ADMIN grant is never edited.
		protected := slices.ContainsFunc(existing, current.CreatorAdmin)
		if protected && declared.Admin != nil && !*declared.Admin {
			return nil, nil, fmt.Errorf("cannot remove the automatic creator ADMIN grant for %s in %s", ir.QuoteIdentifier(pair.Member), ir.QuoteIdentifier(pair.Role))
		}
		want := plainGrantDefaults(config, current, pair.Member, declared)
		if protected {
			// That grant keeps ADMIN on the pair, and the grants the member
			// made with it. ADMIN from another grantor is then not drift.
			want.Admin = new(true)
		}
		if !slices.ContainsFunc(existing, func(row *ir.RoleMembership) bool { return !current.CreatorAdmin(row) }) {
			// That grant alone gives no access. Access takes a grant of
			// its own. A manual ADMIN-only grant looks the same.
			if *want.Inherit || *want.Set {
				grants = append(grants, createMembership(current, pair, declared, true))
			}
			continue
		}
		increase, reduction := alterMembership(current, pair, existing, want)
		if len(increase.Statements) > 0 {
			grants = append(grants, increase)
		}
		if len(reduction.Statements) > 0 {
			reductions = append(reductions, reduction)
			if !*want.Admin && slices.ContainsFunc(existing, func(m *ir.RoleMembership) bool { return m.Admin && !current.CreatorAdmin(m) }) {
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
	last = reductions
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
// grants first. Never CASCADE into a membership the user wants to keep,
// or into one between two roles without a section.
func revokeMemberships(current *ir.Cluster, extra map[ir.RoleMembershipPair][]*ir.RoleMembership, demotions map[ir.RoleMembershipPair]bool) ([]Diff, error) {
	if len(extra) == 0 && len(demotions) == 0 {
		return nil, nil
	}
	dependents := make(map[ir.RoleMembershipPair][]ir.RoleMembershipPair)
	if current.MultipleGrantors {
		for _, row := range slices.Concat(current.Memberships, current.Dependents) {
			grantor := ir.RoleMembershipPair{Role: row.Role, Member: row.Grantor}
			if row.Grantor == current.BootstrapSuperuser {
				continue
			}
			grants := extra[grantor]
			losesAdmin := demotions[grantor] || (len(grants) > 0 && !slices.ContainsFunc(grants, current.CreatorAdmin))
			if !losesAdmin {
				continue
			}
			if extra[row.Pair()] == nil || current.CreatorAdmin(row) {
				if demotions[grantor] {
					return nil, fmt.Errorf("cannot remove ADMIN OPTION on %s from %s: the grant to %s depends on that administrator. List %s with admin = true, or move the grant to another administrator first",
						ir.QuoteIdentifier(row.Role), ir.QuoteIdentifier(row.Grantor), ir.QuoteIdentifier(row.Member), ir.QuoteIdentifier(row.Grantor))
				}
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
			if current.CreatorAdmin(row) {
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
	return statementStep(DiffTypeRole, operation, Path(role.Name), statement, role)
}

// statementStep returns a step of one statement that can run in a transaction.
func statementStep(diffType DiffType, operation DiffOperation, path, statement string, source DiffSource) Diff {
	return Diff{
		Statements: []SQLStatement{{SQL: statement, CanRunInTransaction: true}},
		Type:       diffType,
		Operation:  operation,
		Path:       path,
		Source:     source,
	}
}

// roleOptions spells out the configured options on CREATE. On ALTER,
// compare every supported attribute, using CREATE ROLE defaults for
// omitted keys so a role has the same state however it was provisioned.
func roleOptions(want ir.RoleConfig, existing *ir.Role) []string {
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
	return options
}

// IsConnectedRoleChange reports whether a plan step of the given type,
// operation and path alters role. Apply checks a saved plan with it:
// the role applying a plan can differ from the one that made it.
func IsConnectedRoleChange(stepType, operation, path, role string) bool {
	if stepType != DiffTypeRole.String() {
		return false
	}
	if operation != DiffOperationAlter.String() {
		return false
	}
	names := SplitPath(path)
	return len(names) == 1 && names[0] == role
}
