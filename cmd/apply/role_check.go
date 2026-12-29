package apply

import (
	"context"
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

// Role revokes and drops generally come last, possibly after a committed
// concurrent index build. Check the actual applying login before group one.
// Read the saved steps, not today's desired attributes in pgschema.toml.
func checkRolesAndOwners(p *plan.Plan, target *util.ConnectionConfig) error {
	type checkedStep struct {
		plan.Step
		owner string
	}
	var steps []checkedStep
	var names, drops []string
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type == diff.DiffTypeRole.String() || step.Type == diff.DiffTypeRoleMembership.String() {
				steps = append(steps, checkedStep{Step: step})
				path := diff.SplitPath(step.Path)
				names = append(names, path...)
				if step.Type == diff.DiffTypeRole.String() && step.Operation == diff.DiffOperationDrop.String() {
					drops = append(drops, path[0])
				}
			} else if strings.HasSuffix(step.Type, ".owner") {
				if owner, ok := postgres.NewOwner(step.SQL); ok {
					steps = append(steps, checkedStep{Step: step, owner: owner})
					names = append(names, owner)
				}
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
		rolreplication, rolbypassrls, current_setting('server_version_num')::int >= 160000,
		lower(coalesce(current_setting('createrole_self_grant', true), '')),
		(SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = current_database())
		FROM pg_catalog.pg_roles WHERE rolname = current_user`).
		Scan(&a.user, &session, &super, &a.createRole, &a.createDB, &a.replication, &a.bypassRLS, &a.pg16, &a.selfGrant, &a.databaseOwner)
	if err != nil {
		return fmt.Errorf("check the applying role: %w", err)
	}
	for _, step := range steps {
		for _, role := range []string{a.user, session} {
			if diff.IsConnectedRoleChange(step.Type, step.Operation, step.Path, role) {
				return fmt.Errorf("the plan would %s role %s, which is the role applying it; apply as another role", step.Operation, ir.QuoteIdentifier(role))
			}
		}
	}
	if err := checkOtherDatabaseDependencies(conn, drops); err != nil {
		return err
	}
	if super {
		return nil
	}
	if err := a.load(conn, names); err != nil {
		return fmt.Errorf("check authority for role changes: %w", err)
	}

	// Check each batch of ownership transfers with precisely the grants in
	// effect at that point. In particular a later revoke cannot remove
	// authority from an earlier transfer, nor can a later grant enable it.
	var changes []ownerChange
	for _, step := range steps {
		if kind, ok := strings.CutSuffix(step.Type, ".owner"); ok {
			changes = append(changes, ownerChange{
				kind: strings.ReplaceAll(kind, "_", " "), path: step.Path,
				names: diff.SplitPath(step.Path), owner: step.owner,
				existing: step.Operation == diff.DiffOperationAlter.String(),
			})
			continue
		}
		if len(changes) > 0 {
			if err := a.checkOwners(context.Background(), conn, changes); err != nil {
				return err
			}
			changes = nil
		}
		if err := a.check(step.Step); err != nil {
			// A user-edited statement may include a password. Describe it
			// using plan metadata instead of echoing the SQL.
			kind := "role"
			if step.Type == diff.DiffTypeRoleMembership.String() {
				kind = "membership"
			}
			return fmt.Errorf("applying role %s cannot %s %s %s (%w). Nothing was applied", ir.QuoteIdentifier(a.user), step.Operation, kind, step.Path, err)
		}
	}
	return a.checkOwners(context.Background(), conn, changes)
}

type roleAuthority struct {
	user, databaseOwner, selfGrant               string
	createRole, createDB, replication, bypassRLS bool
	pg16                                         bool // PostgreSQL 16 and later
	roles                                        map[string]*ir.Role
	parents                                      map[string][]ir.RoleMembership
}

// Start with named roles too: a planned grant can connect the applying
// role to an existing chain of memberships it cannot reach today. Walk
// even non-inheriting links: ALTER/DROP ROLE check ADMIN via any membership,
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
	if step.Type == diff.DiffTypeRoleMembership.String() {
		if len(names) != 2 || r == nil || a.roles[names[1]] == nil {
			return fmt.Errorf("membership refers to a missing role")
		}
		return a.membership(step, r, names[1], create)
	}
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
	if step.Operation == diff.DiffOperationDrop.String() {
		delete(a.roles, name)
		return nil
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
		a.parents[a.user] = append(a.parents[a.user], ir.RoleMembership{Role: name, Admin: true})
		if a.selfGrant != "" {
			a.parents[a.user] = append(a.parents[a.user], ir.RoleMembership{
				Role: name, Grantor: a.user, Inherit: strings.Contains(a.selfGrant, "inherit"), Set: strings.Contains(a.selfGrant, "set"),
			})
		}
	}
	return nil
}

func (a *roleAuthority) membership(step plan.Step, role *ir.Role, member string, grant bool) error {
	if role.Superuser {
		return fmt.Errorf("requires SUPERUSER")
	}
	if (a.pg16 || !a.createRole) && !a.has(role.Name, membershipAdmin) {
		if a.pg16 {
			return fmt.Errorf("requires ADMIN OPTION on %s directly or through an inherited role", ir.QuoteIdentifier(role.Name))
		}
		return fmt.Errorf("requires CREATEROLE or ADMIN OPTION on %s", ir.QuoteIdentifier(role.Name))
	}
	if grant {
		inherit, set := postgres.MembershipAccess(step.SQL, a.roles[member].Inherit)
		a.parents[member] = append(a.parents[member], ir.RoleMembership{Role: role.Name, Inherit: inherit, Set: set})
		return nil
	}
	grantor, explicit := postgres.MembershipGrantor(step.SQL)
	if a.pg16 && explicit && !a.has(grantor, inheritedPrivileges) {
		return fmt.Errorf("requires the privileges of grantor %s", ir.QuoteIdentifier(grantor))
	}
	a.parents[member] = slices.DeleteFunc(a.parents[member], func(m ir.RoleMembership) bool {
		return m.Role == role.Name && (!explicit || m.Grantor == grantor)
	})
	return nil
}

type roleRequirement int

const (
	roleAdmin           roleRequirement = iota // ALTER or DROP ROLE
	membershipAdmin                            // GRANT or REVOKE
	inheritedPrivileges                        // current owner or GRANTED BY
	setRole                                    // new owner
)

// ADMIN is needed on the final edge only. Even a non-inheriting final
// grant can carry ADMIN. For a named grantor, inherit the whole path.
func (a *roleAuthority) has(name string, need roleRequirement) bool {
	admin := need == roleAdmin || need == membershipAdmin
	inherit := need == inheritedPrivileges || (a.pg16 && need == membershipAdmin)
	if name == diff.DatabaseOwnerRole && !admin {
		// pg_database_owner has a single implicit member.
		name = a.databaseOwner
		if !a.pg16 && inherit && (a.roles[name] == nil || !a.roles[name].Inherit) {
			return false
		}
	}
	if a.user == name {
		return !admin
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
				return true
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
				return true
			}
			seen[m.Role] = true
			queue = append(queue, m.Role)
		}
	}
	return false
}
