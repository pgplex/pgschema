package apply

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/internal/diff"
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

// checkOwners runs after the preceding role steps have been accounted for.
// A transfer requires SET access to its destination and the privileges of
// its current owner. These can follow different membership paths.
func (a *roleAuthority) checkOwners(ctx context.Context, conn *sql.DB, changes []ownerChange) error {
	if len(changes) == 0 {
		return nil
	}
	var problems []string
	var newDatabaseOwner string
	var changesSchema bool
	checked := make(map[string]bool)
	// CREATE on a schema is checked as the recipient, using memberships
	// at this point in the plan. Only the starting role differs.
	recipient := *a
	type destination struct{ schema, owner string }
	checkedCreate := make(map[destination]bool)
	for _, change := range changes {
		owner := change.owner
		if !checked[owner] {
			checked[owner] = true
			if a.roles[owner] == nil {
				problems = append(problems, fmt.Sprintf("role %s, the new owner, does not exist", ir.QuoteIdentifier(owner)))
			} else if !a.has(owner, setRole) {
				grant := fmt.Sprintf("GRANT %s TO %s", ir.QuoteIdentifier(owner), ir.QuoteIdentifier(a.user))
				if a.pg16 {
					grant += " WITH SET TRUE"
				}
				problems = append(problems, fmt.Sprintf("it cannot SET ROLE to %s, the new owner; a superuser or an admin of that role can run: %s;", ir.QuoteIdentifier(owner), grant))
			}
		}
		switch change.kind {
		case "database":
			newDatabaseOwner = owner
			recipient.databaseOwner = owner
			clear(checkedCreate)
		case "schema":
			changesSchema = true
			if len(change.names) == 1 {
				a.schemaOwners[change.names[0]] = owner
				clear(checkedCreate)
			}
		default:
			if len(change.names) != 2 || a.roles[owner] == nil || a.roles[owner].Superuser {
				continue
			}
			dest := destination{change.names[0], owner}
			if checkedCreate[dest] {
				continue
			}
			checkedCreate[dest] = true
			recipient.user = owner
			ok, err := recipient.canCreateOnSchema(ctx, conn, dest.schema)
			if err != nil {
				return err
			}
			if !ok {
				problems = append(problems, fmt.Sprintf("%s needs CREATE on schema %s to receive objects", ir.QuoteIdentifier(owner), ir.QuoteIdentifier(dest.schema)))
			}
		}
	}
	if newDatabaseOwner != "" && !a.createDB {
		problems = append(problems, "changing the owner of the database takes the CREATEDB attribute")
	}

	foreign, err := a.foreignOwners(ctx, conn, changes, a.databaseOwner, newDatabaseOwner)
	if err != nil {
		return err
	}
	problems = append(problems, foreign...)
	if newDatabaseOwner != "" {
		a.databaseOwner = newDatabaseOwner
	}
	if changesSchema {
		canCreate, err := a.canCreateOnDatabase(ctx, conn)
		if err != nil {
			return err
		}
		if !canCreate {
			problems = append(problems, "changing the owner of the schema takes the CREATE privilege on the database")
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("role %s may not make the ownership changes in this plan:\n  - %s\n\nNothing was applied. Grant the role what it lacks, or apply as a role that has it",
		ir.QuoteIdentifier(a.user), strings.Join(problems, "\n  - "))
}

// A planned grant may provide CREATE on the database, and a transfer
// replaces the old owner's ACL entry with the new owner's.
func (a *roleAuthority) canCreateOnDatabase(ctx context.Context, conn *sql.DB) (bool, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT CASE WHEN acl.grantee = 0 THEN ''
		            WHEN acl.grantee = d.datdba THEN $1::text
		            ELSE pg_catalog.pg_get_userbyid(acl.grantee) END
		FROM pg_catalog.pg_database d
		CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(d.datacl, pg_catalog.acldefault('d', d.datdba))) acl
		WHERE d.datname = current_database() AND acl.privilege_type = 'CREATE'`, a.databaseOwner)
	if err != nil {
		return false, fmt.Errorf("check CREATE on the database: %w", err)
	}
	return a.hasCreateGrant(rows)
}

// A schema transfer reassigns the old owner's ACL entry. It does not
// restore CREATE if the old owner revoked that privilege from itself.
func (a *roleAuthority) canCreateOnSchema(ctx context.Context, conn *sql.DB, schema string) (bool, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT CASE WHEN acl.grantee = 0 THEN ''
		            WHEN acl.grantee = n.nspowner AND $2::text <> '' THEN $2::text
		            ELSE pg_catalog.pg_get_userbyid(acl.grantee) END
		FROM pg_catalog.pg_namespace n
		CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(n.nspacl, pg_catalog.acldefault('n', n.nspowner))) acl
		WHERE n.nspname = $1 AND acl.privilege_type = 'CREATE'`, schema, a.schemaOwners[schema])
	if err != nil {
		return false, fmt.Errorf("check CREATE on schema %s: %w", ir.QuoteIdentifier(schema), err)
	}
	return a.hasCreateGrant(rows)
}

func (a *roleAuthority) hasCreateGrant(rows *sql.Rows) (bool, error) {
	defer rows.Close()
	for rows.Next() {
		var grantee string
		if err := rows.Scan(&grantee); err != nil {
			return false, err
		}
		if grantee == "" || a.has(grantee, inheritedPrivileges) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// foreignOwners describes what the plan takes from owners whose privileges the
// role does not hold, one line for each such owner.
func (a *roleAuthority) foreignOwners(ctx context.Context, conn *sql.DB, changes []ownerChange, databaseOwner, newDatabaseOwner string) ([]string, error) {
	objects := make(map[string][]string) // owner -> what it owns
	var owners []string
	inherits := make(map[string]bool)
	for path, group := range groupByObject(changes) {
		current, err := currentOwners(ctx, conn, group[0], databaseOwner)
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
			if _, checked := inherits[effective]; !checked {
				inherits[effective] = a.has(effective, inheritedPrivileges)
			}
			if !inherits[effective] {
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
