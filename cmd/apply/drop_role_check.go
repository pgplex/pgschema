package apply

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/pgplex/pgschema/ir"
)

// A schema migration may remove dependencies in its own database before
// dropping a role. It cannot remove dependencies in a different database.
// pg_shdepend records both objects in that database (dbid) and dependencies
// on the database itself, a shared object (dbid zero, objid the database).
func checkOtherDatabaseDependencies(conn *sql.DB, drops []string) error {
	if len(drops) == 0 {
		return nil
	}
	var role, database string
	err := conn.QueryRow(`
		SELECT r.rolname, d.datname
		FROM pg_catalog.pg_shdepend s
		JOIN pg_catalog.pg_roles r ON r.oid = s.refobjid
		JOIN pg_catalog.pg_database d ON d.oid = CASE
			WHEN s.dbid <> 0 THEN s.dbid
			WHEN s.classid = 'pg_catalog.pg_database'::regclass THEN s.objid
		END
		WHERE s.refclassid = 'pg_catalog.pg_authid'::regclass
		  AND r.rolname = ANY($1::text[]) AND d.datname <> current_database()
		ORDER BY r.rolname, d.datname LIMIT 1`, drops).Scan(&role, &database)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check role dependencies in other databases: %w", err)
	}
	return fmt.Errorf("cannot drop role %s because it has dependencies in database %s. Resolve those dependencies before retrying. Nothing was applied", ir.QuoteIdentifier(role), ir.QuoteIdentifier(database))
}
