package apply

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
)

// A transfer requires SET access to its destination and the privileges of
// its current owner. Check both paths with the grants in effect at this step.
func (a *roleAuthority) checkOwner(conn *sql.DB, step plan.Step, owner string) error {
	var problems []string
	if a.roles[owner] == nil {
		problems = append(problems, fmt.Sprintf("role %s, the new owner, does not exist", ir.QuoteIdentifier(owner)))
	} else if !a.has(owner, setRole) {
		grant := fmt.Sprintf("GRANT %s TO %s", ir.QuoteIdentifier(owner), ir.QuoteIdentifier(a.user))
		if a.pg16 {
			grant += " WITH SET TRUE"
		}
		problems = append(problems, fmt.Sprintf("it cannot SET ROLE to %s, the new owner; a superuser or an admin of that role can run: %s;", ir.QuoteIdentifier(owner), grant))
	}

	current := a.databaseOwner
	if step.Type == diff.DiffTypeDatabaseOwner.String() {
		if !a.createDB {
			problems = append(problems, "changing the owner of the database takes the CREATEDB attribute")
		}
	} else {
		err := conn.QueryRow(`SELECT pg_catalog.pg_get_userbyid(nspowner)
			FROM pg_catalog.pg_namespace WHERE nspname = $1`, diff.SplitPath(step.Path)[0]).Scan(&current)
		if err != nil {
			return fmt.Errorf("read the owner of schema %s: %w", step.Path, err)
		}
		canCreate, err := a.canCreateOnDatabase(conn)
		if err != nil {
			return err
		}
		if !canCreate {
			problems = append(problems, "changing the owner of the schema takes the CREATE privilege on the database")
		}
	}
	if current != owner && !a.has(current, inheritedPrivileges) {
		if current == diff.DatabaseOwnerRole {
			current = a.databaseOwner
		}
		kind := strings.TrimSuffix(step.Type, ".owner")
		problems = append(problems, fmt.Sprintf("it does not have the privileges of %s, which owns %s %s", ir.QuoteIdentifier(current), kind, step.Path))
	}
	if len(problems) > 0 {
		return fmt.Errorf("role %s may not make the ownership changes in this plan:\n  - %s\n\nNothing was applied. Grant the role what it lacks, or apply as a role that has it",
			ir.QuoteIdentifier(a.user), strings.Join(problems, "\n  - "))
	}
	if step.Type == diff.DiffTypeDatabaseOwner.String() {
		// A later schema transfer may depend on the new implicit member
		// of pg_database_owner and the new database CREATE privileges.
		a.databaseOwner = owner
	}
	return nil
}

// A planned grant may provide CREATE on the database, and a transfer
// replaces the old owner's ACL entry with the new owner's.
func (a *roleAuthority) canCreateOnDatabase(conn *sql.DB) (bool, error) {
	rows, err := conn.Query(`
		SELECT CASE WHEN acl.grantee = 0 THEN ''
		            WHEN acl.grantee = d.datdba THEN $1::text
		            ELSE pg_catalog.pg_get_userbyid(acl.grantee) END
		FROM pg_catalog.pg_database d
		CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(d.datacl, pg_catalog.acldefault('d', d.datdba))) acl
		WHERE d.datname = current_database() AND acl.privilege_type = 'CREATE'`, a.databaseOwner)
	if err != nil {
		return false, fmt.Errorf("check CREATE on the database: %w", err)
	}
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
