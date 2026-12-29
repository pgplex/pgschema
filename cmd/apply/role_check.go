package apply

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
)

// Role revokes and drops generally come last, possibly after a committed
// concurrent index build. Check the actual applying login before group one.
// Read the saved steps, not today's desired attributes in pgschema.toml.
func refuseForbiddenRoleChange(p *plan.Plan, target *util.ConnectionConfig) error {
	var steps []plan.Step
	var names []string
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type == diff.DiffTypeRole.String() || step.Type == diff.DiffTypeRoleMembership.String() {
				steps = append(steps, step)
				names = append(names, diff.SplitPath(step.Path)...)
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
		rolreplication, rolbypassrls, current_setting('server_version_num')::int >= 160000
		FROM pg_catalog.pg_roles WHERE rolname = current_user`).
		Scan(&a.user, &session, &super, &a.createRole, &a.createDB, &a.replication, &a.bypassRLS, &a.pg16)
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
	if super {
		return nil
	}
	if err := a.load(conn, names); err != nil {
		return fmt.Errorf("check authority for role changes: %w", err)
	}
	for _, step := range steps {
		if err := a.check(step); err != nil {
			return fmt.Errorf("applying role %s cannot run %s (%w). Nothing was applied", ir.QuoteIdentifier(a.user), strings.TrimSuffix(step.SQL, ";"), err)
		}
	}
	return nil
}

type roleAuthority struct {
	user                                         string
	createRole, createDB, replication, bypassRLS bool
	pg16                                         bool // PostgreSQL 16 and later
	roles                                        map[string]*ir.Role
	parents                                      map[string][]ir.RoleMembership
}

// Load only the named roles and the applying role's membership graph. Walk
// even non-inheriting links: ALTER/DROP ROLE check ADMIN via any membership,
// whereas GRANT/REVOKE require an administrator whose privileges we inherit.
func (a *roleAuthority) load(conn *sql.DB, names []string) error {
	rows, err := conn.Query(`
		WITH RECURSIVE reachable(oid) AS (
			SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user
			UNION
			SELECT m.roleid FROM pg_catalog.pg_auth_members m JOIN reachable r ON m.member = r.oid
		)
		SELECT r.rolname, r.rolsuper, r.rolreplication, r.rolinherit,
		       COALESCE(parent.rolname, ''), COALESCE(grantor.rolname, ''),
		       COALESCE(m.admin_option, false), COALESCE((pg_catalog.to_jsonb(m)->>'inherit_option')::boolean, true)
		FROM pg_catalog.pg_roles r
		LEFT JOIN pg_catalog.pg_auth_members m ON m.member = r.oid
		LEFT JOIN pg_catalog.pg_roles parent ON parent.oid = m.roleid
		LEFT JOIN pg_catalog.pg_roles grantor ON grantor.oid = m.grantor
		WHERE r.oid IN (SELECT oid FROM reachable) OR r.rolname = ANY($1::text[])`, names)
	if err != nil {
		return err
	}
	defer rows.Close()
	a.roles = make(map[string]*ir.Role)
	a.parents = make(map[string][]ir.RoleMembership)
	for rows.Next() {
		var r ir.Role
		var m ir.RoleMembership
		if err := rows.Scan(&r.Name, &r.Superuser, &r.Replication, &r.Inherit, &m.Role, &m.Grantor, &m.Admin, &m.Inherit); err != nil {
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

	// Strip the exact identifier first: a quoted role may itself contain
	// spaces, WITH, or an attribute name. Only canonical role DDL is emitted.
	prefix := strings.ToUpper(step.Operation) + " ROLE " + ir.QuoteIdentifier(name)
	options, ok := strings.CutPrefix(strings.TrimSuffix(step.SQL, ";"), prefix)
	if !ok {
		return fmt.Errorf("unrecognized role statement")
	}
	flags := strings.Fields(options)
	changes := func(flag string) bool {
		return slices.Contains(flags, flag) || (!create && slices.Contains(flags, "NO"+flag))
	}
	switch {
	case changes("SUPERUSER"):
		return fmt.Errorf("requires SUPERUSER")
	case !a.pg16 && (r.Replication || changes("REPLICATION") || changes("BYPASSRLS")):
		return fmt.Errorf("requires SUPERUSER on PostgreSQL 15")
	case a.pg16 && changes("CREATEDB") && !a.createDB:
		return fmt.Errorf("requires CREATEDB")
	case a.pg16 && changes("REPLICATION") && !a.replication:
		return fmt.Errorf("requires REPLICATION")
	case a.pg16 && changes("BYPASSRLS") && !a.bypassRLS:
		return fmt.Errorf("requires BYPASSRLS")
	}
	if slices.Contains(flags, "NOINHERIT") {
		r.Inherit = false
	} else if slices.Contains(flags, "INHERIT") {
		r.Inherit = true
	}
	if create && a.pg16 {
		// The creator automatically receives ADMIN, without INHERIT.
		a.parents[a.user] = append(a.parents[a.user], ir.RoleMembership{Role: name, Admin: true})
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
		a.parents[member] = append(a.parents[member], ir.RoleMembership{Role: role.Name, Inherit: a.roles[member].Inherit})
		return nil
	}
	grantor, explicit := diff.MembershipGrantor(step.SQL)
	if a.pg16 && explicit && !a.has(grantor, grantorPrivileges) {
		return fmt.Errorf("requires the privileges of grantor %s", ir.QuoteIdentifier(grantor))
	}
	a.parents[member] = slices.DeleteFunc(a.parents[member], func(m ir.RoleMembership) bool {
		return m.Role == role.Name && (!explicit || m.Grantor == grantor)
	})
	return nil
}

type roleRequirement int

const (
	roleAdmin         roleRequirement = iota // ALTER or DROP ROLE
	membershipAdmin                          // GRANT or REVOKE
	grantorPrivileges                        // GRANTED BY
)

// ADMIN is needed on the final edge only. Even a non-inheriting final
// grant can carry ADMIN. For a named grantor, inherit the whole path.
func (a *roleAuthority) has(name string, need roleRequirement) bool {
	admin := need != grantorPrivileges
	inherit := need == grantorPrivileges || (a.pg16 && need == membershipAdmin)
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
			if seen[m.Role] || (inherit && !m.Inherit) {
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
