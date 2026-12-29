package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/apply"
	"github.com/stretchr/testify/require"
)

// Transferring a schema must not transfer the objects inside it. In particular
// a SECURITY DEFINER function must keep running as its original owner.
func TestSchemaOwner(t *testing.T) {
	db := newTargetDB(t)
	const definitions = `
CREATE TABLE legacy (id integer PRIMARY KEY, note text);
CREATE FUNCTION identity_check() RETURNS name LANGUAGE sql SECURITY DEFINER AS $$ SELECT current_user $$;
`
	db.Exec(t, `CREATE ROLE data_owner;
CREATE ROLE security_admin;
CREATE ROLE schema_owner;
CREATE SCHEMA tenant;
SET search_path = tenant;
`+definitions+`
ALTER TABLE legacy OWNER TO data_owner;
ALTER FUNCTION identity_check() OWNER TO security_admin;
RESET search_path;`)
	writeFile(t, "schema.sql", definitions)
	db.requireNoChanges(t, "tenant")
	writeFile(t, "pgschema.toml", "[schema]\nowner = 'missing_owner'")
	_, err := db.tryPlan("tenant")
	require.ErrorContains(t, err, "missing_owner")

	writeFile(t, "pgschema.toml", "[schema]\nowner = 'schema_owner'")
	p := db.plan(t, "tenant")
	require.Equal(t, "ALTER SCHEMA tenant OWNER TO schema_owner;", strings.TrimSpace(sqlOf(p)))
	saved := reload(t, p)
	for _, summary := range []string{p.HumanColored(false), saved.HumanColored(false)} {
		require.Contains(t, summary, "schemas: 1 to modify")
	}
	db.apply(t, "tenant", saved)
	db.requireNoChanges(t, "tenant")
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_namespace WHERE nspname='tenant' AND nspowner='schema_owner'::regrole"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname='tenant' AND tablename='legacy' AND tableowner='data_owner'"))
	require.Equal(t, 1, db.Count(t, "SELECT (tenant.identity_check() = 'security_admin')::int"))

	// The schema owner still needs grants on other roles' objects.
	writeFile(t, "schema.sql", definitions+`
CREATE TABLE added (id integer);
GRANT SELECT ON TABLE legacy TO schema_owner;
GRANT UPDATE (note) ON TABLE legacy TO schema_owner;`)
	add := reload(t, db.plan(t, "tenant"))
	require.NotContains(t, sqlOf(add), "OWNER TO")
	db.apply(t, "tenant", add)
	db.requireNoChanges(t, "tenant")
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname='tenant' AND tablename='added' AND tableowner=$1", db.User))
	require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('schema_owner','tenant.legacy','SELECT')::int"))
	require.Equal(t, 1, db.Count(t, "SELECT has_column_privilege('schema_owner','tenant.legacy','note','UPDATE')::int"))
	require.Zero(t, db.Count(t, "SELECT has_column_privilege('schema_owner','tenant.legacy','id','UPDATE')::int"))

	writeFile(t, "schema.sql", definitions+"CREATE TABLE added (id integer);")
	db.apply(t, "tenant", db.plan(t, "tenant"))
	db.requireNoChanges(t, "tenant")
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('schema_owner','tenant.legacy','SELECT')::int"))
	require.Zero(t, db.Count(t, "SELECT has_column_privilege('schema_owner','tenant.legacy','note','UPDATE')::int"))
}

// A previous release may already have transferred a table to the schema
// owner. Compare its real ACL, even when the role owns both.
func TestSchemaOwnerExistingOwnerGrant(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE schema_owner;
CREATE SCHEMA tenant AUTHORIZATION schema_owner;
CREATE TABLE tenant.item(id integer);
ALTER TABLE tenant.item OWNER TO schema_owner;
REVOKE SELECT ON tenant.item FROM schema_owner;`)
	writeFile(t, "pgschema.toml", "[schema]\nowner = 'schema_owner'")
	const table = "CREATE TABLE item(id integer);"
	writeFile(t, "schema.sql", table+"GRANT SELECT ON TABLE item TO schema_owner;")
	p := db.plan(t, "tenant")
	require.Contains(t, sqlOf(p), "GRANT SELECT ON TABLE item TO schema_owner;")
	db.apply(t, "tenant", p)
	db.requireNoChanges(t, "tenant")
	writeFile(t, "schema.sql", table)
	db.requireNoChanges(t, "tenant")
}

func TestSchemaOwnerDrift(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE schema_owner;
CREATE ROLE table_owner;
CREATE SCHEMA tenant AUTHORIZATION schema_owner;
CREATE TABLE tenant.item(id integer);`)
	writeFile(t, "pgschema.toml", "[schema]\nowner = 'schema_owner'")
	writeFile(t, "schema.sql", "CREATE TABLE item(id integer, note text);")
	saved := reload(t, db.plan(t, "tenant"))
	db.Exec(t, "ALTER TABLE tenant.item OWNER TO table_owner")
	after := db.plan(t, "tenant")
	require.Equal(t, saved.SourceFingerprint, after.SourceFingerprint)
	require.Equal(t, sqlOf(saved), sqlOf(after))
	db.apply(t, "tenant", saved)
	db.requireNoChanges(t, "tenant")
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname='tenant' AND tablename='item' AND tableowner='table_owner'"))

	// A change to the managed schema itself still invalidates saved plans.
	writeFile(t, "schema.sql", "CREATE TABLE item(id integer, note text, flag boolean);")
	saved = reload(t, db.plan(t, "tenant"))
	db.Exec(t, "ALTER SCHEMA tenant OWNER TO table_owner")
	require.ErrorContains(t, db.tryApply("tenant", saved), "schema fingerprint mismatch")
	repair := db.plan(t, "tenant")
	require.Contains(t, sqlOf(repair), "ALTER SCHEMA tenant OWNER TO schema_owner;")
	db.apply(t, "tenant", repair)
	db.requireNoChanges(t, "tenant")
	writeFile(t, "pgschema.toml", "")
	db.Exec(t, "ALTER SCHEMA tenant OWNER TO table_owner")
	db.requireNoChanges(t, "tenant")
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
		CREATE SCHEMA app AUTHORIZATION owner_uf_deploy;
		GRANT CREATE ON DATABASE `+db.Name+` TO owner_uf_deploy;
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
