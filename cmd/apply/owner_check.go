package apply

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
)

// maxListedObjects is how many objects one problem names before "and N more".
const maxListedObjects = 5

// ownerChange is an ownership step of a plan.
type ownerChange struct {
	kind     string // what changes hands: "table", "function", "schema", "database"
	path     string
	names    []string // the names in path
	existing bool     // it was there before the plan, with an owner of its own
	owner    string   // the new owner
}

// refuseForbiddenOwnerChange rejects a plan with ownership changes the role
// applying it may not make. PostgreSQL would refuse them too, but by then an
// earlier group of the plan can already be committed.
//
// It reports only what is certain to fail. What depends on a role or a
// membership the plan itself creates is left to PostgreSQL, as are the
// privileges the steps between two ownership changes need.
func refuseForbiddenOwnerChange(migrationPlan *plan.Plan, target *util.ConnectionConfig) error {
	changes, roles := ownerChanges(migrationPlan)
	if len(changes) == 0 {
		return nil
	}
	conn, err := util.Connect(target)
	if err != nil {
		return fmt.Errorf("connect to check the ownership changes: %w", err)
	}
	defer conn.Close()
	return checkOwnerChanges(context.Background(), conn, changes, roles)
}

// Role steps can change which owners the applying role can reach. Creating
// an unrelated role, for example, cannot give it access to an existing one.
type plannedRoles struct {
	created map[string]bool
	altered bool
	members []string // recipients of planned grants
}

func ownerChanges(migrationPlan *plan.Plan) (changes []ownerChange, roles plannedRoles) {
	roles.created = make(map[string]bool)
	for _, group := range migrationPlan.Groups {
		for _, step := range group.Steps {
			switch step.Type {
			case diff.DiffTypeRole.String():
				switch step.Operation {
				case diff.DiffOperationCreate.String():
					roles.created[diff.SplitPath(step.Path)[0]] = true
				case diff.DiffOperationAlter.String():
					roles.altered = true
				}
				continue
			case diff.DiffTypeRoleMembership.String():
				if names := diff.SplitPath(step.Path); step.Operation == diff.DiffOperationCreate.String() && len(names) == 2 {
					roles.members = append(roles.members, names[1])
				}
				continue
			}
			kind, ok := strings.CutSuffix(step.Type, ".owner")
			if !ok {
				continue
			}
			owner, ok := diff.NewOwner(step.SQL)
			if !ok {
				continue
			}
			changes = append(changes, ownerChange{
				kind:     strings.ReplaceAll(kind, "_", " "),
				path:     step.Path,
				names:    diff.SplitPath(step.Path),
				existing: step.Operation == diff.DiffOperationAlter.String(),
				owner:    owner,
			})
		}
	}
	return changes, roles
}

// applyingRole answers what the role applying the plan may do, and remembers
// the answers: a first plan with an owner asks the same for every object.
type applyingRole struct {
	conn         *sql.DB
	name         string
	setRole      string // the privilege that lets a member SET ROLE
	inheritsFrom map[string]bool
}

// hasPrivilegesOf reports whether the role holds the privileges of owner, which
// is what PostgreSQL asks for to change something owner owns. A role that does
// not exist any more owns nothing.
func (r *applyingRole) hasPrivilegesOf(ctx context.Context, owner string) (bool, error) {
	if has, known := r.inheritsFrom[owner]; known {
		return has, nil
	}
	var has bool
	err := r.conn.QueryRowContext(ctx, "SELECT pg_catalog.pg_has_role(oid, 'USAGE') FROM pg_catalog.pg_roles WHERE rolname = $1", owner).Scan(&has)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check the privileges of role %s: %w", ir.QuoteIdentifier(owner), err)
	}
	r.inheritsFrom[owner] = has
	return has, nil
}

func checkOwnerChanges(ctx context.Context, conn *sql.DB, changes []ownerChange, roles plannedRoles) error {
	role := &applyingRole{conn: conn, inheritsFrom: make(map[string]bool)}
	var superuser, createDB, createOnDatabase bool
	var databaseOwner string
	// Before PostgreSQL 16 every member of a role can SET ROLE to it.
	if err := conn.QueryRowContext(ctx, `
		SELECT r.rolname, r.rolsuper, r.rolcreatedb,
		       CASE WHEN current_setting('server_version_num')::int >= 160000 THEN 'SET' ELSE 'MEMBER' END,
		       pg_catalog.has_database_privilege(d.oid, 'CREATE'),
		       pg_catalog.pg_get_userbyid(d.datdba)
		FROM pg_catalog.pg_roles r, pg_catalog.pg_database d
		WHERE r.rolname = current_user AND d.datname = pg_catalog.current_database()`).
		Scan(&role.name, &superuser, &createDB, &role.setRole, &createOnDatabase, &databaseOwner); err != nil {
		return fmt.Errorf("check the applying role: %w", err)
	}
	if superuser {
		return nil
	}

	// For a chain of grants to help, at least one must go to the applying
	// role, a role it already belongs to, or one it creates (PostgreSQL 16+
	// can grant membership to the creator automatically).
	var gainsMembership bool
	if len(roles.members) > 0 {
		err := conn.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT FROM pg_catalog.pg_roles
				WHERE rolname = ANY($1::text[]) AND pg_catalog.pg_has_role(oid, 'MEMBER'))`,
			roles.members).Scan(&gainsMembership)
		if err != nil {
			return fmt.Errorf("check recipients of planned role grants: %w", err)
		}
		for _, member := range roles.members {
			gainsMembership = gainsMembership || roles.created[member]
		}
	}

	var problems []string

	// The new owners: the role has to be able to SET ROLE to each of them.
	var newOwners []string
	newDatabaseOwner := ""
	for _, change := range changes {
		if !slices.Contains(newOwners, change.owner) {
			newOwners = append(newOwners, change.owner)
		}
		if change.kind == "database" {
			newDatabaseOwner = change.owner
		}
	}
	if !gainsMembership {
		for _, owner := range newOwners {
			if roles.created[owner] {
				continue
			}
			var canSetRole bool
			err := conn.QueryRowContext(ctx, "SELECT pg_catalog.pg_has_role(oid, $2) FROM pg_catalog.pg_roles WHERE rolname = $1", owner, role.setRole).Scan(&canSetRole)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				problems = append(problems, fmt.Sprintf("role %s, the new owner, does not exist", ir.QuoteIdentifier(owner)))
			case err != nil:
				return fmt.Errorf("check membership in role %s: %w", ir.QuoteIdentifier(owner), err)
			case !canSetRole:
				grant := fmt.Sprintf("GRANT %s TO %s", ir.QuoteIdentifier(owner), ir.QuoteIdentifier(role.name))
				if role.setRole == "SET" {
					grant += " WITH SET TRUE"
				}
				problems = append(problems, fmt.Sprintf("it cannot SET ROLE to %s, the new owner; a superuser or an admin of that role can run: %s;", ir.QuoteIdentifier(owner), grant))
			}
		}
	}

	if newDatabaseOwner != "" && !createDB {
		problems = append(problems, "changing the owner of the database takes the CREATEDB attribute")
	}

	// The current owners: the role has to own what changes hands, or hold the
	// privileges of the role that does.
	// Before PostgreSQL 16, ALTER ROLE ... INHERIT on an intermediate
	// role can make privileges available without a new membership.
	mayInherit := gainsMembership || (roles.altered && role.setRole == "MEMBER")
	if !mayInherit {
		if roles.created[newDatabaseOwner] {
			// The implicit owner of public will be a role not yet created.
			role.inheritsFrom[newDatabaseOwner] = true
		}
		foreign, err := role.foreignOwners(ctx, changes, databaseOwner, newDatabaseOwner)
		if err != nil {
			return err
		}
		problems = append(problems, foreign...)

		// CREATE on the database can come with owning it, so once the plan has
		// given the database away this no longer tells what will hold.
		changesSchema := slices.ContainsFunc(changes, func(change ownerChange) bool { return change.kind == "schema" })
		if changesSchema && newDatabaseOwner == "" && !createOnDatabase {
			problems = append(problems, "changing the owner of the schema takes the CREATE privilege on the database")
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("role %s may not make the ownership changes in this plan:\n  - %s\n\nNothing was applied. Grant the role what it lacks, or apply as a role that has it",
		ir.QuoteIdentifier(role.name), strings.Join(problems, "\n  - "))
}

// foreignOwners describes what the plan takes from owners whose privileges the
// role does not hold, one line for each such owner.
func (r *applyingRole) foreignOwners(ctx context.Context, changes []ownerChange, databaseOwner, newDatabaseOwner string) ([]string, error) {
	objects := make(map[string][]string) // owner -> what it owns
	var owners []string
	for path, group := range groupByObject(changes) {
		current, err := currentOwners(ctx, r.conn, group[0], databaseOwner)
		if err != nil {
			return nil, err
		}
		var foreign []string
		candidates := 0
		for _, owner := range current {
			if owner == group[0].owner {
				continue
			}
			candidates++
			effective := owner
			// The database changes hands first, and with it whatever
			// belongs to pg_database_owner.
			if owner == diff.DatabaseOwnerRole && newDatabaseOwner != "" {
				effective = newDatabaseOwner
			}
			has, err := r.hasPrivilegesOf(ctx, effective)
			if err != nil {
				return nil, err
			}
			if !has {
				foreign = append(foreign, effective)
			}
		}
		// Overloads share a path, and one that the plan drops needs no
		// ownership change. There are enough the role may change unless the
		// plan changes more of them than that.
		if candidates-len(foreign) >= len(group) {
			continue
		}
		for _, owner := range foreign {
			if objects[owner] == nil {
				owners = append(owners, owner)
			}
			if !slices.Contains(objects[owner], path) {
				objects[owner] = append(objects[owner], path)
			}
		}
	}
	slices.Sort(owners)
	var problems []string
	for _, owner := range owners {
		listed := objects[owner]
		slices.Sort(listed)
		more := ""
		if extra := len(listed) - maxListedObjects; extra > 0 {
			listed = listed[:maxListedObjects]
			more = fmt.Sprintf(" and %d more", extra)
		}
		problems = append(problems, fmt.Sprintf("it does not have the privileges of %s, which owns %s%s", ir.QuoteIdentifier(owner), strings.Join(listed, ", "), more))
	}
	return problems, nil
}

// groupByObject groups the changes of existing objects by kind and path, which
// tell objects apart except for the overloads of a routine.
func groupByObject(changes []ownerChange) map[string][]ownerChange {
	groups := make(map[string][]ownerChange)
	for _, change := range changes {
		if change.existing {
			key := change.kind + " " + change.path
			groups[key] = append(groups[key], change)
		}
	}
	return groups
}

// currentOwners returns the owners of what a change is about: one, or one for
// each overload of a routine.
func currentOwners(ctx context.Context, conn *sql.DB, change ownerChange, databaseOwner string) ([]string, error) {
	const byName = " WHERE n.nspname = $1 AND "
	var query string
	args := make([]any, len(change.names))
	for i, name := range change.names {
		args[i] = name
	}
	wantNames := 2
	switch change.kind {
	case "database":
		return []string{databaseOwner}, nil
	case "schema":
		wantNames = 1
		query = "SELECT pg_catalog.pg_get_userbyid(n.nspowner) FROM pg_catalog.pg_namespace n WHERE n.nspname = $1"
	case "table", "view", "materialized view", "sequence":
		query = "SELECT pg_catalog.pg_get_userbyid(c.relowner) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace" + byName + "c.relname = $2"
	case "type", "domain":
		query = "SELECT pg_catalog.pg_get_userbyid(t.typowner) FROM pg_catalog.pg_type t JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace" + byName + "t.typname = $2"
	case "function", "procedure", "aggregate":
		prokinds := map[string]string{"function": "'f', 'w'", "procedure": "'p'", "aggregate": "'a'"}
		query = "SELECT pg_catalog.pg_get_userbyid(p.proowner) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace" + byName + "p.proname = $2 AND p.prokind IN (" + prokinds[change.kind] + ")"
	default:
		return nil, nil
	}
	if len(args) != wantNames {
		return nil, nil
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the owner of %s %s: %w", change.kind, change.path, err)
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, fmt.Errorf("read the owner of %s %s: %w", change.kind, change.path, err)
		}
		owners = append(owners, owner)
	}
	return owners, rows.Err()
}
