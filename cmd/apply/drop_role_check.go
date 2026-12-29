package apply

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
)

// A schema migration may remove dependencies in its own database before
// dropping a role. It cannot remove dependencies in a different database.
// pg_shdepend records both objects in that database (dbid) and dependencies
// on the database itself, a shared object (dbid zero, objid the database).
func checkDropDependencies(conn *sql.DB, drops []string, schema string, p *plan.Plan) error {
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
		return checkLocalDependencies(conn, drops, schema, p)
	}
	if err != nil {
		return fmt.Errorf("check role dependencies in other databases: %w", err)
	}
	return fmt.Errorf("cannot drop role %s because it has dependencies in database %s. Resolve those dependencies before retrying. Nothing was applied", ir.QuoteIdentifier(role), ir.QuoteIdentifier(database))
}

// Local catalog OIDs only make sense in this database. Match them to
// earlier steps in the saved plan. Dependencies outside the managed schema
// can appear after planning without changing its fingerprint.
func checkLocalDependencies(conn *sql.DB, drops []string, schema string, p *plan.Plan) error {
	rows, err := conn.Query(`
		SELECT r.rolname, pg_catalog.pg_describe_object(s.classid, s.objid, s.objsubid),
		       catalog.relname, s.deptype = 'o', COALESCE(n.nspname, ''),
		       COALESCE(c.relname, f.proname, t.typname, pg_catalog.pg_get_userbyid(a.defaclrole), ''),
		       COALESCE(parent.relname, base.typname, ''), COALESCE(pol.polname, ''), COALESCE(col.attname, '')
		FROM pg_catalog.pg_shdepend s
		JOIN pg_catalog.pg_roles r ON r.oid = s.refobjid
		JOIN pg_catalog.pg_class catalog ON catalog.oid = s.classid
		JOIN pg_catalog.pg_database d ON d.datname = current_database()
		LEFT JOIN pg_catalog.pg_policy pol ON catalog.relname = 'pg_policy' AND pol.oid = s.objid
		LEFT JOIN pg_catalog.pg_class c ON c.oid = CASE WHEN catalog.relname = 'pg_class' THEN s.objid ELSE pol.polrelid END
		LEFT JOIN pg_catalog.pg_proc f ON catalog.relname = 'pg_proc' AND f.oid = s.objid
		LEFT JOIN pg_catalog.pg_type t ON catalog.relname = 'pg_type' AND t.oid = s.objid
		LEFT JOIN pg_catalog.pg_range rng ON rng.rngmultitypid = t.oid
		LEFT JOIN pg_catalog.pg_type base ON base.oid = rng.rngtypid
		LEFT JOIN pg_catalog.pg_default_acl a ON catalog.relname = 'pg_default_acl' AND a.oid = s.objid
		LEFT JOIN pg_catalog.pg_namespace n ON n.oid = CASE WHEN catalog.relname = 'pg_namespace'
			THEN s.objid ELSE COALESCE(c.relnamespace, f.pronamespace, t.typnamespace, a.defaclnamespace) END
		-- Attached sequences change owner or disappear with their table.
		LEFT JOIN pg_catalog.pg_depend dep ON c.relkind = 'S' AND dep.classid = s.classid AND dep.objid = c.oid
			AND dep.refclassid = s.classid AND dep.refobjsubid > 0 AND dep.deptype IN ('a','i')
		LEFT JOIN pg_catalog.pg_class parent ON parent.oid = dep.refobjid
		LEFT JOIN pg_catalog.pg_attribute col ON col.attrelid = COALESCE(parent.oid, c.oid)
			AND col.attnum = COALESCE(dep.refobjsubid, s.objsubid) AND col.attnum > 0
		WHERE s.refclassid = 'pg_catalog.pg_authid'::regclass
		  AND r.rolname = ANY($1::text[])
		  AND (s.dbid = d.oid OR (s.dbid = 0 AND s.classid = 'pg_catalog.pg_database'::regclass AND s.objid = d.oid))
		ORDER BY r.rolname, s.classid, s.objid, s.objsubid`, drops)
	if err != nil {
		return fmt.Errorf("check local role dependencies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var dep roleDependency
		if err := rows.Scan(&dep.role, &dep.description, &dep.catalog, &dep.owned, &dep.schema, &dep.name, &dep.parent, &dep.policy, &dep.column); err != nil {
			return err
		}
		if !dep.canClear(p, schema) {
			return fmt.Errorf("cannot drop role %s because %s depends on it. Resolve the dependency before retrying. Nothing was applied", ir.QuoteIdentifier(dep.role), dep.description)
		}
	}
	return rows.Err()
}

type roleDependency struct {
	role, description, catalog           string
	owned                                bool
	schema, name, parent, policy, column string
}

// Reject definite blockers. PostgreSQL makes the final decision for objects
// a plan can change, e.g. overloads with the same path or grants on a column.
func (d roleDependency) canClear(p *plan.Plan, schema string) bool {
	if d.schema != "" && d.schema != schema {
		return false
	}
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type == "role" && step.Operation == "drop" && step.Path == diff.Path(d.role) {
				return false
			}
			if d.clearedBy(step) {
				return true
			}
		}
	}
	return false
}

func (d roleDependency) clearedBy(step plan.Step) bool {
	switch d.catalog {
	case "pg_database":
		return d.owned && step.Type == "database.owner"
	case "pg_default_acl":
		if d.schema != "" {
			return step.Type == "default_privilege" && (d.owned || strings.HasSuffix(step.Path, "."+d.role))
		}
		if step.Type != "global_default_privilege" {
			return false
		}
		path := diff.SplitPath(step.Path)
		return len(path) == 4 && path[0] == d.name && (d.owned || path[2] == d.role)
	case "pg_namespace":
		return d.owned && step.Type == "schema.owner" && step.Path == diff.Path(d.schema)
	case "pg_policy":
		return (step.Type == "table.policy" && step.Path == diff.Path(d.schema, d.name, d.policy)) ||
			(step.Type == "table" && step.Operation == "drop" && step.Path == diff.Path(d.schema, d.name))
	}

	// Dropping a column removes its grants and any attached sequence.
	if d.column != "" && step.Type == "table.column" && step.Operation == "drop" {
		table := d.name
		if d.parent != "" {
			table = d.parent
		}
		return step.Path == diff.Path(d.schema, table, d.column)
	}

	// Privilege paths predate diff.Path. They use the raw object and
	// grantee names, including any dots and routine arguments.
	if !d.owned && step.Operation != "create" && strings.HasSuffix(step.Path, "."+d.role) {
		if step.Type == "column_privilege" && strings.HasPrefix(step.Path, "column_privileges.TABLE."+d.name+".") {
			return true
		}
		if step.Type == "privilege" {
			_, object, _ := strings.Cut(strings.TrimPrefix(step.Path, "privileges."), ".")
			if d.catalog == "pg_proc" {
				return strings.HasPrefix(object, d.name+"(") || strings.HasPrefix(object, ir.QuoteIdentifier(d.name)+"(")
			}
			return object == d.name+"."+d.role
		}
	}

	kind, transfer := strings.CutSuffix(step.Type, ".owner")
	if !(transfer && d.owned) && step.Operation != "drop" {
		return false
	}
	switch kind {
	case "table", "view", "materialized_view", "sequence":
		if d.catalog != "pg_class" {
			return false
		}
	case "function", "procedure", "aggregate":
		if d.catalog != "pg_proc" {
			return false
		}
	case "type", "domain":
		if d.catalog != "pg_type" {
			return false
		}
	default:
		return false
	}
	return step.Path == diff.Path(d.schema, d.name) || (d.parent != "" && step.Path == diff.Path(d.schema, d.parent))
}
