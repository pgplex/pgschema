package apply

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
)

// Membership revokes generally come last, possibly after a committed
// concurrent index build. Check the actual applying login before group one.
// Read the saved steps, not today's desired attributes in pgschema.toml.
func checkRolePermissions(p *plan.Plan, target *util.ConnectionConfig, project *util.Config) error {
	type checkedStep struct {
		plan.Step
		owner            string
		creator, grantee string // database-wide default privilege
		membership       postgres.MembershipChange
	}
	var hasDefaults, hasMemberships bool
	declared := project.Cluster.MembershipOptions()
	var steps []checkedStep
	var names []string
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type == diff.DiffTypeRole.String() || step.Type == diff.DiffTypeRoleMembership.String() {
				// Older plans could retire roles even if the current config
				// no longer manages them. Refuse before any group runs.
				if step.Type == diff.DiffTypeRole.String() && step.Operation == diff.DiffOperationDrop.String() {
					return fmt.Errorf("saved plan contains DROP ROLE for %s, which is no longer supported. Regenerate the plan and drop the role separately if needed. Nothing was applied", step.Path)
				}
				// A missing role leaves no catalog row in the fingerprint.
				// Check scope even for superusers applying a saved plan.
				path := diff.SplitPath(step.Path)
				membership := step.Type == diff.DiffTypeRoleMembership.String()
				if (membership && len(path) != 2) || (!membership && len(path) != 1) {
					return fmt.Errorf("invalid %s path %s", step.Type, step.Path)
				}
				// A grant in a role without a section belongs to the member's
				// member_of list.
				if !project.Cluster.Creates(path[0]) && !(membership && project.Cluster.Creates(path[1])) {
					return fmt.Errorf("saved plan changes role %s outside the configured [cluster.roles]. Regenerate the plan. Nothing was applied", ir.QuoteIdentifier(path[0]))
				}
				if membership {
					_, listed := declared[ir.RoleMembershipPair{Role: path[0], Member: path[1]}]
					wantListed := step.Operation != diff.DiffOperationDrop.String()
					if listed != wantListed {
						return fmt.Errorf("saved plan conflicts with the configured members and member_of for %s. Regenerate the plan. Nothing was applied", step.Path)
					}
					hasMemberships = true
				}
				steps = append(steps, checkedStep{Step: step})
				names = append(names, path...)
			} else if step.Type == diff.DiffTypeGlobalDefaultPrivilege.String() {
				path := diff.SplitPath(step.Path)
				if len(path) != 4 || path[2] == "" || !slices.Contains(project.DefaultPrivilegeCreators(), path[0]) {
					return fmt.Errorf("database default privilege %s is outside the configured [database] default_privileges", step.Path)
				}
				hasDefaults = true
				steps = append(steps, checkedStep{Step: step, creator: path[0], grantee: path[2]})
				names = append(names, path[0])
				if path[2] != "PUBLIC" {
					names = append(names, path[2])
				}
			} else if strings.HasSuffix(step.Type, ".owner") {
				// Older plans transferred the schema's objects too. Refuse the
				// entire plan before any earlier group can commit.
				if step.Type != diff.DiffTypeDatabaseOwner.String() && step.Type != diff.DiffTypeSchemaOwner.String() {
					return fmt.Errorf("saved plan contains unsupported object ownership step %s for %s. Regenerate the plan. Nothing was applied", step.Type, step.Path)
				}
				owner, ok := postgres.NewOwner(step.SQL)
				if !ok || owner == "" || len(diff.SplitPath(step.Path)) != 1 {
					return fmt.Errorf("invalid ownership step %s for %s", step.Type, step.Path)
				}
				steps = append(steps, checkedStep{Step: step, owner: owner})
				names = append(names, owner)
			}
		}
	}
	if len(steps) == 0 {
		return nil
	}
	conn, err := util.Connect(target)
	if err != nil {
		return fmt.Errorf("connect to check role changes: %w", err)
	}
	defer conn.Close()

	var a roleAuthority
	var session string
	var super bool
	err = conn.QueryRow(`SELECT current_user, session_user, rolsuper, rolcreaterole, rolcreatedb,
		rolreplication, rolbypassrls, current_setting('server_version_num')::int >= 160000, pg_catalog.pg_get_userbyid(10),
		lower(coalesce(current_setting('createrole_self_grant', true), '')),
		(SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = current_database())
		FROM pg_catalog.pg_roles WHERE rolname = current_user`).
		Scan(&a.user, &session, &super, &a.createRole, &a.createDB, &a.replication, &a.bypassRLS, &a.pg16, &a.bootstrap, &a.selfGrant, &a.databaseOwner)
	if err != nil {
		return fmt.Errorf("check the applying role: %w", err)
	}
	for i, step := range steps {
		if step.Type == diff.DiffTypeRoleMembership.String() {
			path := diff.SplitPath(step.Path)
			change, err := postgres.ParseMembershipStep(step.SQL, step.Operation, path[0], path[1], a.pg16)
			if err != nil {
				return fmt.Errorf("invalid membership change %s: %w. Nothing was applied", step.Path, err)
			}
			steps[i].membership = change
			if change.Grantor != "" {
				names = append(names, change.Grantor)
			}
		}
		for _, role := range []string{a.user, session} {
			if diff.IsConnectedRoleChange(step.Type, step.Operation, step.Path, role) {
				return fmt.Errorf("the plan would %s role %s, which is the role applying it; apply as another role", step.Operation, ir.QuoteIdentifier(role))
			}
		}
	}
	if super && !hasDefaults && !hasMemberships {
		return nil
	}
	if err := a.load(conn, names); err != nil {
		return fmt.Errorf("check authority for role changes: %w", err)
	}

	// Check ownership and defaults with the grants in effect at that point.
	// A later revoke cannot remove authority from an earlier step, nor can
	// a later grant enable it.
	for _, step := range steps {
		if step.Type == diff.DiffTypeGlobalDefaultPrivilege.String() {
			if err := a.checkGlobalDefault(step.creator, step.grantee, super); err != nil {
				return err
			}
			continue
		}
		if super && step.Type != diff.DiffTypeRoleMembership.String() {
			// Even a superuser needs the creator and grantee to exist.
			if step.Type == diff.DiffTypeRole.String() && step.Operation == diff.DiffOperationCreate.String() {
				name := diff.SplitPath(step.Path)[0]
				a.roles[name] = &ir.Role{Name: name}
			}
			continue
		}
		if step.owner != "" {
			if err := a.checkOwner(conn, step.Step, step.owner); err != nil {
				return err
			}
			continue
		}
		kind := "role"
		if step.Type == diff.DiffTypeRoleMembership.String() {
			kind = "membership"
			err = a.membership(step.Step, step.membership, project.Cluster, super)
		} else {
			err = a.check(step.Step)
		}
		if err != nil {
			// A user-edited statement may include a password. Describe it
			// using plan metadata instead of echoing the SQL.
			return fmt.Errorf("applying role %s cannot %s %s %s (%w). Nothing was applied", ir.QuoteIdentifier(a.user), step.Operation, kind, step.Path, err)
		}
	}
	return nil
}

type roleAuthority struct {
	user, databaseOwner, selfGrant, bootstrap    string
	createRole, createDB, replication, bypassRLS bool
	pg16                                         bool // PostgreSQL 16 and later
	roles                                        map[string]*ir.Role
	parents                                      map[string][]ir.RoleMembership
}

// Start with named roles too: a planned grant can connect the applying
// role to an existing chain of memberships it cannot reach today. Walk
// even non-inheriting links: ALTER ROLE checks ADMIN via any membership,
// whereas GRANT/REVOKE require an administrator whose privileges we inherit.
func (a *roleAuthority) load(conn *sql.DB, names []string) error {
	rows, err := conn.Query(`
		WITH RECURSIVE reachable(oid) AS (
			SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user OR rolname = ANY($1::text[])
			UNION
			SELECT m.roleid FROM pg_catalog.pg_auth_members m JOIN reachable r ON m.member = r.oid
		)
		SELECT r.rolname, r.rolsuper, r.rolreplication, r.rolinherit,
		       COALESCE(parent.rolname, ''), COALESCE(grantor.rolname, ''),
		       COALESCE(m.admin_option, false), COALESCE((pg_catalog.to_jsonb(m)->>'inherit_option')::boolean, true),
		       COALESCE((pg_catalog.to_jsonb(m)->>'set_option')::boolean, true)
		FROM pg_catalog.pg_roles r
		LEFT JOIN pg_catalog.pg_auth_members m ON m.member = r.oid
		LEFT JOIN pg_catalog.pg_roles parent ON parent.oid = m.roleid
		LEFT JOIN pg_catalog.pg_roles grantor ON grantor.oid = m.grantor
		WHERE r.oid IN (SELECT oid FROM reachable)`, names)
	if err != nil {
		return err
	}
	defer rows.Close()
	a.roles = make(map[string]*ir.Role)
	a.parents = make(map[string][]ir.RoleMembership)
	for rows.Next() {
		var r ir.Role
		var m ir.RoleMembership
		if err := rows.Scan(&r.Name, &r.Superuser, &r.Replication, &r.Inherit, &m.Role, &m.Grantor, &m.Admin, &m.Inherit, &m.Set); err != nil {
			return err
		}
		a.roles[r.Name] = &r
		if m.Role != "" {
			a.parents[r.Name] = append(a.parents[r.Name], m)
		}
	}
	return rows.Err()
}

// Evaluate each step against the grants still in effect at that point. Never
// try the DDL on the target, even in a transaction intended to roll back.
func (a *roleAuthority) check(step plan.Step) error {
	names := diff.SplitPath(step.Path)
	name := names[0]
	r := a.roles[name]
	create := step.Operation == diff.DiffOperationCreate.String()
	if !a.createRole {
		return fmt.Errorf("requires CREATEROLE")
	}
	if create {
		r = &ir.Role{Name: name, Inherit: true}
		a.roles[name] = r
	} else if r == nil {
		return fmt.Errorf("role no longer exists")
	}
	if r.Superuser {
		return fmt.Errorf("requires SUPERUSER")
	}
	if !create && a.pg16 && !a.has(name, roleAdmin) {
		return fmt.Errorf("requires ADMIN OPTION on %s", ir.QuoteIdentifier(name))
	}

	flags, ok := postgres.RoleOptionKeywords(step.SQL, step.Operation, name)
	if !ok {
		return fmt.Errorf("role statement does not match the plan step")
	}
	changes := func(flag string) bool {
		return flags[flag] || (!create && flags["no"+flag])
	}
	switch {
	case changes("superuser"):
		return fmt.Errorf("requires SUPERUSER")
	case !a.pg16 && (r.Replication || changes("replication") || changes("bypassrls")):
		return fmt.Errorf("requires SUPERUSER on PostgreSQL 15")
	case a.pg16 && changes("createdb") && !a.createDB:
		return fmt.Errorf("requires CREATEDB")
	case a.pg16 && changes("replication") && !a.replication:
		return fmt.Errorf("requires REPLICATION")
	case a.pg16 && changes("bypassrls") && !a.bypassRLS:
		return fmt.Errorf("requires BYPASSRLS")
	}
	if flags["noinherit"] {
		r.Inherit = false
	} else if flags["inherit"] {
		r.Inherit = true
	}
	if create && a.pg16 {
		// The creator's automatic ADMIN grant alone conveys neither
		// SET nor INHERIT. A separate createrole_self_grant can add them.
		a.parents[a.user] = append(a.parents[a.user], ir.RoleMembership{Role: name, Grantor: a.bootstrap, Admin: true})
		if a.selfGrant != "" {
			a.parents[a.user] = append(a.parents[a.user], ir.RoleMembership{
				Role: name, Grantor: a.user, Inherit: strings.Contains(a.selfGrant, "inherit"), Set: strings.Contains(a.selfGrant, "set"),
			})
		}
	}
	return nil
}

func (a *roleAuthority) membership(step plan.Step, change postgres.MembershipChange, config *ir.ClusterConfig, super bool) error {
	path := diff.SplitPath(step.Path)
	role, member := path[0], path[1]
	drop := step.Operation == diff.DiffOperationDrop.String()
	if a.roles[role] == nil || a.roles[member] == nil {
		return fmt.Errorf("membership refers to a missing role")
	}
	if !super && a.roles[role].Superuser {
		return fmt.Errorf("requires SUPERUSER")
	}
	grantor := a.bootstrap
	if !super {
		grantor = a.holder(role, membershipAdmin)
		if grantor == "" && a.pg16 {
			return fmt.Errorf("requires ADMIN OPTION on %s directly or through an inherited role", ir.QuoteIdentifier(role))
		}
		if grantor == "" && !a.createRole {
			return fmt.Errorf("requires CREATEROLE or ADMIN OPTION on %s", ir.QuoteIdentifier(role))
		}
	}
	if change.Grantor != "" {
		grantor = change.Grantor
		if a.roles[grantor] == nil {
			return fmt.Errorf("membership grantor no longer exists")
		}
		if !super && !a.has(grantor, inheritedPrivileges) {
			return fmt.Errorf("requires the privileges of grantor %s", ir.QuoteIdentifier(grantor))
		}
		// Even a superuser may only grant on behalf of the bootstrap
		// superuser or a direct administrator of this role. REVOKE
		// can clean up a grant after its grantor has lost ADMIN.
		if !drop && grantor != a.bootstrap && !slices.ContainsFunc(a.parents[grantor], func(m ir.RoleMembership) bool {
			return m.Role == role && m.Admin
		}) {
			return fmt.Errorf("grantor %s requires ADMIN OPTION on %s", ir.QuoteIdentifier(grantor), ir.QuoteIdentifier(role))
		}
	}

	rows := a.parents[member]
	i := slices.IndexFunc(rows, func(m ir.RoleMembership) bool {
		return m.Role == role && (!a.pg16 || m.Grantor == grantor)
	})
	if i >= 0 && rows[i].Admin && a.pg16 && rows[i].Grantor == a.bootstrap && !rows[i].Usable() {
		return fmt.Errorf("cannot change protected administrator grant for the role creator")
	}
	if i >= 0 && rows[i].Admin && (drop || change.Admin != nil && !*change.Admin) {
		if err := a.checkAdminRemoval(role, member, grantor, config, drop); err != nil {
			return err
		}
	}
	if drop {
		if i >= 0 {
			a.parents[member] = slices.Delete(rows, i, i+1)
		}
		return nil
	}
	if i < 0 && step.Operation == diff.DiffOperationAlter.String() {
		return fmt.Errorf("grant to alter no longer exists")
	}
	if a.pg16 && change.Admin != nil {
		if *change.Admin && grantor == member {
			return fmt.Errorf("cannot grant ADMIN OPTION back to the grantor")
		}
		if !*change.Admin && slices.ContainsFunc(rows, func(m ir.RoleMembership) bool {
			return m.Role == role && m.Admin && m.Grantor == a.bootstrap && !m.Usable()
		}) {
			return fmt.Errorf("ADMIN FALSE conflicts with the role creator's protected administrator grant")
		}
	}
	// Both GRANT with options and REVOKE ADMIN OPTION FOR retain
	// unspecified options. A new row defaults to the member's INHERIT.
	if i < 0 {
		i = len(rows)
		rows = append(rows, ir.RoleMembership{Role: role, Grantor: grantor, Inherit: a.roles[member].Inherit, Set: true})
	}
	if change.Admin != nil {
		rows[i].Admin = *change.Admin
	}
	if change.Inherit != nil {
		rows[i].Inherit = *change.Inherit
	}
	if change.Set != nil {
		rows[i].Set = *change.Set
	}
	a.parents[member] = rows
	return nil
}

func (a *roleAuthority) checkAdminRemoval(role, member, grantor string, config *ir.ClusterConfig, drop bool) error {
	// A listed member keeps ADMIN only when its entry says admin = true.
	// An omitted member instead loses the entire membership.
	entry := config.MembershipOptions()[ir.RoleMembershipPair{Role: role, Member: member}]
	if !drop && entry.Admin != nil && *entry.Admin {
		return fmt.Errorf("cannot demote an administrator the project configuration lists with admin = true")
	}
	// An earlier GRANT may have used this administrator as its implicit
	// grantor. Keep at least one ADMIN grant while dependents remain.
	if !a.pg16 || slices.ContainsFunc(a.parents[member], func(m ir.RoleMembership) bool {
		return m.Role == role && m.Admin && m.Grantor != grantor
	}) {
		return nil
	}
	for _, grants := range a.parents {
		for _, grant := range grants {
			if grant.Role == role && grant.Grantor == member {
				return fmt.Errorf("another membership depends on this administrator")
			}
		}
	}
	return nil
}

type roleRequirement int

const (
	roleAdmin           roleRequirement = iota // ALTER ROLE
	membershipAdmin                            // GRANT or REVOKE
	inheritedPrivileges                        // current owner or GRANTED BY
	setRole                                    // new owner
)

func (a *roleAuthority) has(name string, need roleRequirement) bool {
	return a.holder(name, need) != ""
}

// holder returns the role supplying the privilege, or "" if unreachable.
// For ADMIN, the closest administrator supplies the default grantor. Only
// the final edge needs ADMIN, and that edge need not be inheriting.
func (a *roleAuthority) holder(name string, need roleRequirement) string {
	admin := need == roleAdmin || need == membershipAdmin
	inherit := need == inheritedPrivileges || (a.pg16 && need == membershipAdmin)
	if name == diff.DatabaseOwnerRole && !admin && a.user != name {
		// pg_database_owner has a single implicit member.
		name = a.databaseOwner
		if !a.pg16 && inherit && (a.roles[name] == nil || !a.roles[name].Inherit) {
			return ""
		}
	}
	if a.user == name {
		if admin {
			return ""
		}
		return name
	}
	seen := map[string]bool{a.user: true}
	queue := []string{a.user}
	for len(queue) > 0 {
		member := queue[0]
		queue = queue[1:]
		for _, m := range a.parents[member] {
			if a.roles[m.Role] == nil {
				continue
			}
			if m.Role == name && admin && m.Admin {
				return member
			}
			// In 15, INHERIT is a live attribute of the member. From 16
			// onward it only supplies the default for a new grant.
			inherits := m.Inherit
			if !a.pg16 {
				inherits = a.roles[member].Inherit
			}
			if seen[m.Role] || (inherit && !inherits) || (need == setRole && !m.Set) {
				continue
			}
			if m.Role == name && !admin {
				return name
			}
			seen[m.Role] = true
			queue = append(queue, m.Role)
		}
	}
	return ""
}
