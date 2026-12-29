package cmd

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/apply"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// ownersOtherThan lists what in the public schema is not owned by owner.
func ownersOtherThan(t *testing.T, conn *sql.DB, owner string) []string {
	t.Helper()
	return ownersInSchemaOtherThan(t, conn, "public", owner)
}

// ownersInSchemaOtherThan lists what in a schema is not owned by owner: the
// schema itself, relations (indexes and attached sequences included, which
// follow their table), types and routines. Left out are members of an
// extension, which pgschema does not manage, and the constructor functions of a
// range type, which ALTER TYPE ... OWNER TO leaves with the role that created
// the type, as pg_dump does.
func ownersInSchemaOtherThan(t *testing.T, conn *sql.DB, schema, owner string) []string {
	t.Helper()
	rows, err := conn.Query(`
		SELECT kind || ' ' || name || ' is owned by ' || pg_get_userbyid(owner)
		FROM (
			SELECT 'schema' AS kind, nspname::text AS name, nspowner AS owner, 'pg_namespace'::regclass AS catalog, oid FROM pg_namespace WHERE nspname = $2
			UNION ALL
			SELECT 'relation', relname::text, relowner, 'pg_class'::regclass, oid FROM pg_class WHERE relnamespace = $2::regnamespace
			UNION ALL
			SELECT 'type', typname::text, typowner, 'pg_type'::regclass, oid FROM pg_type WHERE typnamespace = $2::regnamespace
			UNION ALL
			SELECT 'routine', oid::regprocedure::text, proowner, 'pg_proc'::regclass, oid FROM pg_proc WHERE pronamespace = $2::regnamespace
		) objects
		WHERE pg_get_userbyid(owner) <> $1
		  AND NOT EXISTS (
		      SELECT 1 FROM pg_depend d
		      WHERE d.classid = objects.catalog AND d.objid = objects.oid
		        AND (d.deptype = 'e' OR (d.deptype = 'i' AND objects.kind = 'routine')))
		ORDER BY 1`, owner, schema)
	require.NoError(t, err)
	defer rows.Close()
	var others []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		others = append(others, line)
	}
	require.NoError(t, rows.Err())
	return others
}

// TestSchemaOwner covers [schema] owner: the schema and every object pgschema
// manages end up owned by the configured role, whoever applies the plan, and
// the next plan is empty.
func TestSchemaOwner(t *testing.T) {
	db := newTargetDB(t)
	exec := func(statement string) { t.Helper(); db.Exec(t, statement) }

	const (
		owner          = "owner_it_app"
		reader         = "owner_it_reader"
		deploy         = "owner_it_deploy"
		deployPassword = "owner_it_deploy_pw"
	)
	exec("CREATE ROLE " + owner)
	exec("CREATE ROLE " + reader)
	exec("CREATE ROLE " + deploy + " LOGIN PASSWORD '" + deployPassword + "'")
	exec("GRANT " + owner + " TO " + deploy)

	limited := db.as(deploy, deployPassword)

	// Objects that exist before ownership is managed, owned by whoever made
	// them. The grant to the future owner must not be revoked, before or after
	// the transfer.
	exec("CREATE TABLE legacy (id integer PRIMARY KEY, note text)")
	exec("CREATE VIEW legacy_notes AS SELECT note FROM legacy")
	exec("CREATE SEQUENCE legacy_seq")
	exec("GRANT SELECT ON legacy TO " + owner)

	const schemaV1 = `
CREATE TYPE mood AS ENUM ('happy', 'sad');
CREATE TYPE pair AS (a integer, b integer);
CREATE DOMAIN positive AS integer CHECK (VALUE > 0);
CREATE SEQUENCE legacy_seq;
CREATE SEQUENCE ticket_seq;
CREATE TABLE legacy (id integer PRIMARY KEY, note text);
CREATE TABLE item (
    id serial PRIMARY KEY,
    code integer GENERATED ALWAYS AS IDENTITY,
    ticket integer DEFAULT nextval('ticket_seq'),
    feeling mood,
    amount positive
);
ALTER SEQUENCE ticket_seq OWNED BY item.ticket;
CREATE INDEX item_feeling_idx ON item (feeling);
CREATE TABLE event (id integer, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE event_2026 PARTITION OF event FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE FUNCTION double(n integer) RETURNS integer LANGUAGE sql IMMUTABLE AS $$ SELECT n * 2 $$;
CREATE FUNCTION double(n bigint) RETURNS bigint LANGUAGE sql IMMUTABLE AS $$ SELECT n * 2 $$;
CREATE PROCEDURE touch(INOUT n integer) LANGUAGE plpgsql AS $$ BEGIN n := n + 1; END $$;
CREATE PROCEDURE touch(INOUT n bigint DEFAULT 0) LANGUAGE plpgsql AS $$ BEGIN n := n + 1; END $$;
CREATE AGGREGATE total(integer) (SFUNC = int4pl, STYPE = integer, INITCOND = '0');
CREATE VIEW legacy_notes AS SELECT note FROM legacy;
CREATE MATERIALIZED VIEW item_codes AS SELECT code FROM item;
GRANT SELECT ON legacy TO owner_it_app;
GRANT SELECT ON item TO owner_it_app;
GRANT SELECT ON item TO owner_it_reader;
`
	writeFile(t, "schema.sql", schemaV1)

	// Without the setting nothing about ownership is planned or fingerprinted.
	unmanaged := db.plan(t, "public")
	require.NotContains(t, sqlOf(unmanaged), "OWNER TO")

	writeFile(t, "pgschema.toml", "[schema]\nowner = \""+owner+"\"\n")
	first := db.plan(t, "public")
	firstSQL := sqlOf(first)
	require.Contains(t, firstSQL, "ALTER SCHEMA public OWNER TO "+owner+";")
	require.Contains(t, firstSQL, "ALTER TABLE legacy OWNER TO "+owner+";")
	require.Contains(t, firstSQL, "ALTER FUNCTION double(n bigint) OWNER TO "+owner+";")
	require.NotContains(t, firstSQL, "REVOKE", "a grant to the future owner is left for the transfer to absorb")
	require.NotContains(t, firstSQL, "TO "+owner+";\nGRANT SELECT ON TABLE item TO "+owner, "a grant to the owner is never planned")

	// The summary counts an ownership change as a change of its object, and
	// does not repeat a new object as a change of owner.
	summary := first.HumanColored(false)
	require.Contains(t, summary, "schemas: 1 to modify")
	require.Contains(t, summary, "sequences: 1 to add, 1 to modify")
	require.Contains(t, summary, "tables: 3 to add, 1 to modify")
	require.Contains(t, summary, "  ~ legacy\n    ~ legacy (owner)\n")
	require.NotContains(t, summary, "+ item (owner)")
	require.Contains(t, summary, "functions: 2 to add\n")

	// A saved plan keeps its ownership steps.
	first = reload(t, first)
	require.Equal(t, firstSQL, sqlOf(first))
	db.apply(t, "public", first)
	require.Empty(t, ownersOtherThan(t, db.Conn, owner))
	db.requireNoChanges(t, "public")

	// A limited role that is a member of the owner deploys the next change:
	// new objects, and objects that are dropped and created again.
	const schemaV2 = `
CREATE TYPE mood AS ENUM ('happy', 'sad');
CREATE TYPE pair AS (a integer, b integer);
CREATE DOMAIN positive AS integer CHECK (VALUE > 0);
CREATE SEQUENCE legacy_seq;
CREATE SEQUENCE ticket_seq;
CREATE SEQUENCE note_seq;
CREATE TABLE legacy (id integer PRIMARY KEY, note text, note_no integer DEFAULT nextval('note_seq'));
ALTER SEQUENCE note_seq OWNED BY legacy.note_no;
ALTER SEQUENCE legacy_seq OWNED BY legacy.id;
CREATE TABLE item (
    id serial PRIMARY KEY,
    code integer GENERATED ALWAYS AS IDENTITY,
    ticket integer DEFAULT nextval('ticket_seq'),
    feeling mood,
    amount positive
);
ALTER SEQUENCE ticket_seq OWNED BY item.ticket;
CREATE INDEX item_feeling_idx ON item (feeling);
CREATE TABLE event (id integer, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE event_2026 PARTITION OF event FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE TABLE event_2027 PARTITION OF event FOR VALUES FROM ('2027-01-01') TO ('2028-01-01');
CREATE SEQUENCE audit_seq;
CREATE TABLE audit (id integer DEFAULT nextval('audit_seq') PRIMARY KEY, item_id integer REFERENCES item (id));
ALTER SEQUENCE audit_seq OWNED BY audit.id;
CREATE FUNCTION double(n integer) RETURNS bigint LANGUAGE sql IMMUTABLE AS $$ SELECT n::bigint * 2 $$;
CREATE FUNCTION double(n bigint) RETURNS bigint LANGUAGE sql IMMUTABLE AS $$ SELECT n * 3 $$;
CREATE PROCEDURE touch(INOUT n integer) LANGUAGE plpgsql AS $$ BEGIN n := n + 2; END $$;
CREATE PROCEDURE touch(INOUT n bigint) LANGUAGE plpgsql AS $$ BEGIN n := n + 1; END $$;
CREATE AGGREGATE total(integer) (SFUNC = int4pl, STYPE = integer, INITCOND = '0');
CREATE VIEW legacy_notes AS SELECT note, id FROM legacy;
CREATE MATERIALIZED VIEW item_codes AS SELECT code, id FROM item;
GRANT SELECT ON legacy TO owner_it_app;
GRANT SELECT ON item TO owner_it_app;
GRANT SELECT ON item TO owner_it_reader;
GRANT SELECT ON audit TO owner_it_reader;
`
	writeFile(t, "schema.sql", schemaV2)
	third := limited.plan(t, "public")
	thirdSQL := sqlOf(third)
	require.Contains(t, thirdSQL, "ALTER TABLE audit OWNER TO "+owner+";")
	require.Contains(t, thirdSQL, "ALTER FUNCTION double(n integer) OWNER TO "+owner+";", "a function dropped and created again")
	require.NotContains(t, thirdSQL, "ALTER FUNCTION double(n bigint) OWNER TO", "CREATE OR REPLACE keeps the owner")
	require.NotContains(t, thirdSQL, "ALTER PROCEDURE touch(INOUT n integer) OWNER TO", "CREATE OR REPLACE keeps the owner")
	require.Contains(t, thirdSQL, "ALTER PROCEDURE touch(INOUT n bigint) OWNER TO "+owner+";", "removing a parameter default requires dropping and recreating the procedure")
	require.NotContains(t, thirdSQL, "ALTER VIEW legacy_notes OWNER TO", "CREATE OR REPLACE keeps the owner")
	require.NotContains(t, thirdSQL, "ALTER SCHEMA")
	limited.apply(t, "public", third)
	require.Empty(t, ownersOtherThan(t, db.Conn, owner))
	limited.requireNoChanges(t, "public")

	// An owner changed behind a saved plan is a concurrent change.
	writeFile(t, "schema.sql", schemaV2+"CREATE TABLE late (id integer);\n")
	saved := db.plan(t, "public")
	exec("ALTER TABLE audit OWNER TO " + db.User)
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	fixed := db.plan(t, "public")
	require.Contains(t, sqlOf(fixed), "ALTER TABLE audit OWNER TO "+owner+";")
	db.apply(t, "public", fixed)
	require.Empty(t, ownersOtherThan(t, db.Conn, owner))

	// A function whose owner and body both change is one changed function,
	// in a fresh plan and in one read back from its file.
	exec("ALTER FUNCTION double(bigint) OWNER TO " + db.User)
	writeFile(t, "schema.sql", strings.Replace(schemaV2, "SELECT n * 3", "SELECT n * 4", 1)+"CREATE TABLE late (id integer);\n")
	both := db.plan(t, "public")
	require.Contains(t, sqlOf(both), "ALTER FUNCTION double(n bigint) OWNER TO "+owner+";")
	for _, summary := range []string{both.HumanColored(false), reload(t, both).HumanColored(false)} {
		require.Contains(t, summary, "functions: 1 to modify\n")
		require.Equal(t, 1, strings.Count(summary, "~ double"), summary)
	}
	db.apply(t, "public", both)
	require.Empty(t, ownersOtherThan(t, db.Conn, owner))

	// A role the target does not have is reported before anything is planned.
	writeFile(t, "pgschema.toml", "[schema]\nowner = \"owner_it_missing\"\n")
	_, err := db.tryPlan("public")
	require.ErrorContains(t, err, "owner_it_missing")
}

// TestSchemaOwner_MultirangeLeftBehind covers PostgreSQL before 17, where a
// range type handed over by hand leaves its multirange type with the old
// owner: the plan gives the multirange alone to the owner.
func TestSchemaOwner_MultirangeLeftBehind(t *testing.T) {
	db := newTargetDB(t)
	majorVersion, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if majorVersion >= 17 {
		t.Skipf("PostgreSQL %d hands the multirange type over with its range type", majorVersion)
	}
	exec := func(statement string) { t.Helper(); db.Exec(t, statement) }
	const owner = "owner_it_multirange"
	exec("CREATE ROLE " + owner)
	exec("ALTER SCHEMA public OWNER TO " + owner)
	exec("CREATE TYPE span AS RANGE (subtype = integer)")
	exec("ALTER TYPE span OWNER TO " + owner)
	require.NotEmpty(t, ownersOtherThan(t, db.Conn, owner), "the multirange type keeps its owner")

	writeFile(t, "schema.sql", "CREATE TYPE span AS RANGE (subtype = integer);\n")
	writeFile(t, "pgschema.toml", "[schema]\nowner = \""+owner+"\"\n")
	migration := db.plan(t, "public")
	require.Equal(t, "ALTER TYPE span_multirange OWNER TO "+owner+";", strings.TrimSpace(sqlOf(migration)))
	db.apply(t, "public", migration)
	require.Empty(t, ownersOtherThan(t, db.Conn, owner))
	db.requireNoChanges(t, "public")
}

// TestSchemaOwner_SchemaItself covers the owner of the schema: a schema other
// than public, and public while it follows the owner of the database.
func TestSchemaOwner_SchemaItself(t *testing.T) {
	db := newTargetDB(t)
	exec := func(statement string) { t.Helper(); db.Exec(t, statement) }
	const owner = "owner_it_tenant"
	exec("CREATE ROLE " + owner)
	exec("CREATE SCHEMA tenant")
	exec("CREATE TABLE tenant.legacy (id serial PRIMARY KEY)")
	// Routines whose arguments name a type of the same schema: the catalog
	// spells such a type with or without the schema, depending on search_path.
	exec("CREATE TYPE tenant.kind AS ENUM ('a')")
	exec("CREATE FUNCTION tenant.label(k tenant.kind) RETURNS text LANGUAGE sql AS $$ SELECT k::text $$")
	exec("CREATE FUNCTION tenant.keep(tenant.kind, tenant.kind) RETURNS tenant.kind LANGUAGE sql AS $$ SELECT $2 $$")
	exec("CREATE PROCEDURE tenant.note(k tenant.kind) LANGUAGE sql AS $$ SELECT 1 $$")
	exec("CREATE AGGREGATE tenant.pick(tenant.kind) (SFUNC = tenant.keep, STYPE = tenant.kind)")

	writeFile(t, "pgschema.toml", "[schema]\nowner = \""+owner+"\"\n")
	writeFile(t, "schema.sql", `
CREATE TABLE legacy (id serial PRIMARY KEY);
CREATE TABLE added (id integer PRIMARY KEY, legacy_id integer REFERENCES legacy (id));
CREATE FUNCTION next_id() RETURNS integer LANGUAGE sql AS $$ SELECT max(id) + 1 FROM legacy $$;
CREATE TYPE kind AS ENUM ('a');
CREATE FUNCTION label(k kind) RETURNS text LANGUAGE sql AS $$ SELECT k::text $$;
CREATE FUNCTION keep(kind, kind) RETURNS kind LANGUAGE sql AS $$ SELECT $2 $$;
CREATE PROCEDURE note(k kind) LANGUAGE sql AS $$ SELECT 1 $$;
CREATE AGGREGATE pick(kind) (SFUNC = keep, STYPE = kind);
`)

	tenant := db.plan(t, "tenant")
	tenantSQL := sqlOf(tenant)
	require.Contains(t, tenantSQL, "ALTER SCHEMA tenant OWNER TO "+owner+";")
	require.Contains(t, tenantSQL, "ALTER TABLE legacy OWNER TO "+owner+";")
	require.Contains(t, tenantSQL, "ALTER FUNCTION label(k kind) OWNER TO "+owner+";")
	require.Contains(t, tenantSQL, "ALTER PROCEDURE note(IN k kind) OWNER TO "+owner+";")
	require.Contains(t, tenantSQL, "ALTER AGGREGATE pick(kind) OWNER TO "+owner+";")
	db.apply(t, "tenant", tenant)
	require.Empty(t, ownersInSchemaOtherThan(t, db.Conn, "tenant", owner))
	db.requireNoChanges(t, "tenant")

	// public belongs to pg_database_owner, whose only member is the owner of
	// the database. Another role must take the schema over.
	require.Contains(t, sqlOf(db.plan(t, "public")), "ALTER SCHEMA public OWNER TO "+owner+";")

	// Once the role owns the database, public is already its own.
	exec("ALTER DATABASE " + db.Name + " OWNER TO " + owner)
	public := db.plan(t, "public")
	publicSQL := sqlOf(public)
	require.NotContains(t, publicSQL, "ALTER SCHEMA")
	require.Contains(t, publicSQL, "ALTER TABLE added OWNER TO "+owner+";")
	db.apply(t, "public", public)
	require.Equal(t, []string{"schema public is owned by pg_database_owner"}, ownersInSchemaOtherThan(t, db.Conn, "public", owner))
	db.requireNoChanges(t, "public")
}

// TestSchemaOwnerApplyRefusedUpFront applies a plan as a role that may not make
// its ownership changes: apply stops before the first statement, for a saved
// plan and for one it generates itself, and the same plan goes through once
// the role is a member of the owner.
func TestSchemaOwnerApplyRefusedUpFront(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE owner_uf_owner;
		CREATE ROLE owner_uf_deploy LOGIN PASSWORD 'pw';
		CREATE SCHEMA app AUTHORIZATION owner_uf_owner;
		GRANT USAGE, CREATE ON SCHEMA app TO owner_uf_deploy;
	`)
	writeFile(t, "pgschema.toml", "[schema]\nowner = \"owner_uf_owner\"\n")
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer PRIMARY KEY);\n")

	saved := db.plan(t, "app")
	limited := db.as("owner_uf_deploy", "pw")
	for name, tryApply := range map[string]func() error{
		"saved plan": func() error { return limited.tryApply("app", saved) },
		"file": func() error {
			return apply.ApplyMigration(&apply.ApplyConfig{
				TargetConnection: limited.connection(), Schema: "app", File: "schema.sql", AutoApprove: true, Quiet: true,
			}, sharedEmbeddedPG)
		},
	} {
		err := tryApply()
		require.ErrorContains(t, err, "role owner_uf_deploy may not make the ownership changes in this plan", name)
		require.ErrorContains(t, err, "cannot SET ROLE to owner_uf_owner", name)
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname = 'app'"), name)
	}

	db.Exec(t, "GRANT owner_uf_owner TO owner_uf_deploy")
	limited.apply(t, "app", saved)
	limited.requireNoChanges(t, "app")
}

// The deployer can create the table, but a schema owner can revoke its own
// CREATE. Catch the failed handoff before the enum change has to commit.
func TestSchemaOwnerRequiresCreateBeforeEnumCommit(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE dest_owner;
		CREATE ROLE dest_deploy LOGIN CREATEROLE PASSWORD 'pw';
		ALTER SCHEMA public OWNER TO dest_owner;
		GRANT dest_owner TO dest_deploy;
		REVOKE CREATE ON SCHEMA public FROM dest_owner;
		GRANT CREATE ON SCHEMA public TO dest_deploy;
		CREATE TYPE status AS ENUM ('draft');
		ALTER TYPE status OWNER TO dest_owner;`)
	writeFile(t, "pgschema.toml", `[cluster.roles.dest_reader]
[schema]
owner = "dest_owner"`)
	writeFile(t, "schema.sql", `CREATE TYPE status AS ENUM ('draft','published');
CREATE TABLE documents(id bigint PRIMARY KEY, state status DEFAULT 'published');`)
	saved := reload(t, db.plan(t, "public"))
	require.Greater(t, len(saved.Groups), 1)
	deployer := db.as("dest_deploy", "pw")
	err := deployer.tryApply("public", saved)
	require.ErrorContains(t, err, "dest_owner needs CREATE on schema public")
	require.ErrorContains(t, err, "Nothing was applied")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname='dest_reader'"))
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_enum WHERE enumtypid='status'::regtype AND enumlabel='published'"))

	db.Exec(t, "GRANT CREATE ON SCHEMA public TO dest_owner")
	deployer.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
}
