package ir

import (
	"context"
	"fmt"
)

// SetInspectOwners makes BuildIR also read who owns the schema, its database
// and each ownable object. Off by default: owners are part of the IR, and so of
// the plan fingerprint, only when ownership is managed ([schema] owner). Must
// be called before BuildIR.
func (i *Inspector) SetInspectOwners(inspect bool) {
	i.inspectOwners = inspect
}

// SetInspectDatabaseOwner makes BuildIR also read the name and owner of the
// database. Off by default, for the same reason as SetInspectOwners: it is on
// only when [database] owner is set. Must be called before BuildIR.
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
	if !i.inspectDatabaseOwner && database.DefaultPrivileges == nil {
		return nil
	}
	if err := i.db.QueryRowContext(ctx, `
		SELECT datname, pg_catalog.pg_get_userbyid(datdba)
		FROM pg_catalog.pg_database
		WHERE datname = pg_catalog.current_database()`).Scan(&database.Name, &database.Owner); err != nil {
		return fmt.Errorf("failed to read the database owner: %w", err)
	}
	if !i.inspectDatabaseOwner {
		database.Owner = ""
	}
	schema.Database = database
	return nil
}

// buildOwners fills in the owner of the schema, of its database and of the
// relations and types in the IR that have an owner of their own. A routine's
// owner comes with its own row instead (buildFunctions and the like): its
// arguments are spelled differently from one query to the next, so they could
// not be matched here by name. Indexes follow their table. So does a sequence
// attached to a column (serial, identity or OWNED BY), which PostgreSQL refuses
// to give another owner: it is left without one here.
func (i *Inspector) buildOwners(ctx context.Context, schema *IR, targetSchema string) error {
	dbSchema, ok := schema.GetSchema(targetSchema)
	if !ok {
		return nil
	}

	if err := i.db.QueryRowContext(ctx, `
		SELECT pg_catalog.pg_get_userbyid(n.nspowner), pg_catalog.pg_get_userbyid(d.datdba)
		FROM pg_catalog.pg_namespace n, pg_catalog.pg_database d
		WHERE n.nspname = $1 AND d.datname = pg_catalog.current_database()`,
		targetSchema).Scan(&dbSchema.Owner, &dbSchema.DatabaseOwner); err != nil {
		return fmt.Errorf("failed to read the schema owner: %w", err)
	}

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
		SELECT t.typname, pg_catalog.pg_get_userbyid(t.typowner),
		       COALESCE(pg_catalog.pg_get_userbyid(m.typowner), '')
		FROM pg_catalog.pg_type t
		JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
		LEFT JOIN pg_catalog.pg_range r ON r.rngtypid = t.oid
		LEFT JOIN pg_catalog.pg_type m ON m.oid = r.rngmultitypid
		WHERE n.nspname = $1
		  AND (t.typtype IN ('e', 'd', 'r') OR (t.typtype = 'c' AND EXISTS (
		      SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid = t.typrelid AND c.relkind = 'c')))`,
		targetSchema)
	if err != nil {
		return fmt.Errorf("failed to read type owners: %w", err)
	}
	defer types.Close()
	for types.Next() {
		var name, owner, multirangeOwner string
		if err := types.Scan(&name, &owner, &multirangeOwner); err != nil {
			return fmt.Errorf("failed to scan a type owner: %w", err)
		}
		if customType, ok := dbSchema.Types[name]; ok {
			customType.Owner = owner
			if multirangeOwner != owner {
				customType.MultirangeOwner = multirangeOwner
			}
		}
	}
	if err := types.Err(); err != nil {
		return fmt.Errorf("failed to read type owners: %w", err)
	}

	return nil
}
