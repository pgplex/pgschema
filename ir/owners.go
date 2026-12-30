package ir

import (
	"context"
	"fmt"
)

// SetInspectSchemaOwner includes the schema owner and the database owner
// it may follow via pg_database_owner in the target fingerprint.
func (i *Inspector) SetInspectSchemaOwner(inspect bool) {
	i.inspectSchemaOwner = inspect
}

// SetInspectDatabaseOwner includes the owner for [database] owner comparisons.
func (i *Inspector) SetInspectDatabaseOwner(inspect bool) {
	i.inspectDatabaseOwner = inspect
}

// buildDatabase reads the database the session is connected to.
func (i *Inspector) buildDatabase(ctx context.Context, schema *IR, targetSchema string) error {
	database := &Database{}
	if i.ObserveObjectDefaults || len(i.defaultPrivilegeCreators) > 0 {
		objects, _ := schema.GetSchema(targetSchema)
		if err := i.buildGlobalDefaults(ctx, database, objects); err != nil {
			return fmt.Errorf("failed to read database default privileges: %w", err)
		}
	}
	// Only ALTER DATABASE names the database, so only a managed owner puts
	// the name in the fingerprint. Default privileges change the database
	// of the session, and a saved plan stays usable on another one with the
	// same schema and defaults.
	if i.inspectDatabaseOwner {
		if err := i.db.QueryRowContext(ctx, `
			SELECT datname, pg_catalog.pg_get_userbyid(datdba)
			FROM pg_catalog.pg_database
			WHERE datname = pg_catalog.current_database()`).Scan(&database.Name, &database.Owner); err != nil {
			return fmt.Errorf("failed to read the database owner: %w", err)
		}
	} else if database.DefaultPrivileges == nil {
		return nil
	}
	schema.Database = database
	return nil
}

func (i *Inspector) buildOwners(ctx context.Context, schema *IR, targetSchema string) error {
	dbSchema, ok := schema.GetSchema(targetSchema)
	if !ok {
		return nil
	}

	if i.inspectSchemaOwner {
		if err := i.db.QueryRowContext(ctx, `
			SELECT pg_catalog.pg_get_userbyid(n.nspowner), pg_catalog.pg_get_userbyid(d.datdba)
			FROM pg_catalog.pg_namespace n, pg_catalog.pg_database d
			WHERE n.nspname = $1 AND d.datname = pg_catalog.current_database()`,
			targetSchema).Scan(&dbSchema.Owner, &dbSchema.DatabaseOwner); err != nil {
			return fmt.Errorf("failed to read the schema owner: %w", err)
		}
	}
	if i.ObserveObjectDefaults {
		if err := i.buildOtherTableOwners(ctx, dbSchema, targetSchema); err != nil {
			return err
		}
	}
	if !i.DumpObjectOwners {
		return nil
	}

	// Dump needs object owners to avoid synthesizing ACL exceptions for
	// an object's own owner. Routine owners come from the routine queries.
	relations, err := i.db.QueryContext(ctx, `
		SELECT c.relkind::text, c.relname, pg_catalog.pg_get_userbyid(c.relowner)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p', 'v', 'm', 'S')
		  AND NOT (c.relkind = 'S' AND EXISTS (
		      SELECT 1 FROM pg_catalog.pg_depend d
		      WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid
		        AND d.refclassid = 'pg_catalog.pg_class'::regclass
		        AND d.deptype IN ('a', 'i')))`,
		targetSchema)
	if err != nil {
		return fmt.Errorf("failed to read relation owners: %w", err)
	}
	defer relations.Close()
	for relations.Next() {
		var kind, name, owner string
		if err := relations.Scan(&kind, &name, &owner); err != nil {
			return fmt.Errorf("failed to scan a relation owner: %w", err)
		}
		switch kind {
		case "r", "p":
			if table, ok := dbSchema.Tables[name]; ok {
				table.Owner = owner
			}
		case "v", "m":
			if view, ok := dbSchema.Views[name]; ok {
				view.Owner = owner
			}
		case "S":
			if sequence, ok := dbSchema.Sequences[name]; ok {
				sequence.Owner = owner
			}
		}
	}
	if err := relations.Err(); err != nil {
		return fmt.Errorf("failed to read relation owners: %w", err)
	}

	// A table's row type is a composite type too; only a standalone one (its
	// pg_class entry has relkind 'c') has an owner of its own.
	types, err := i.db.QueryContext(ctx, `
		SELECT t.typname, pg_catalog.pg_get_userbyid(t.typowner)
		FROM pg_catalog.pg_type t
		JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
		WHERE n.nspname = $1
		  AND (t.typtype IN ('e', 'd', 'r') OR (t.typtype = 'c' AND EXISTS (
		      SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid = t.typrelid AND c.relkind = 'c')))`,
		targetSchema)
	if err != nil {
		return fmt.Errorf("failed to read type owners: %w", err)
	}
	defer types.Close()
	for types.Next() {
		var name, owner string
		if err := types.Scan(&name, &owner); err != nil {
			return fmt.Errorf("failed to scan a type owner: %w", err)
		}
		if customType, ok := dbSchema.Types[name]; ok {
			customType.Owner = owner
		}
	}
	if err := types.Err(); err != nil {
		return fmt.Errorf("failed to read type owners: %w", err)
	}

	return nil
}

// buildOtherTableOwners records the tables another role owns. PostgreSQL
// requires a sequence to have the owner of the table whose column it is
// OWNED BY, so a sequence created for one of these must be given to that role.
func (i *Inspector) buildOtherTableOwners(ctx context.Context, dbSchema *Schema, targetSchema string) error {
	rows, err := i.db.QueryContext(ctx, `
		SELECT c.relname, pg_catalog.pg_get_userbyid(c.relowner)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p', 'f', 'v')
		  AND pg_catalog.pg_get_userbyid(c.relowner) <> current_user`, targetSchema)
	if err != nil {
		return fmt.Errorf("failed to read table owners: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			return fmt.Errorf("failed to scan a table owner: %w", err)
		}
		if dbSchema.otherTableOwners == nil {
			dbSchema.otherTableOwners = make(map[string]string)
		}
		dbSchema.otherTableOwners[name] = owner
	}
	return rows.Err()
}
