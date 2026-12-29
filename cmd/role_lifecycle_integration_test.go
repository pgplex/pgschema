package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func newApplicationProject(t *testing.T) (db, deploy *targetDB) {
	t.Helper()
	db = newTargetDB(t)
	db.Exec(t, `CREATE ROLE app_login LOGIN INHERIT;
CREATE ROLE deployer LOGIN INHERIT CREATEDB CREATEROLE PASSWORD 'pw';
ALTER DATABASE `+db.Name+` OWNER TO deployer`)
	return db, db.as("deployer", "pw")
}

// Exercise the application role workflow with an externally provisioned login.
// Check the access PostgreSQL gives the login at each step, including handoff.
func TestApplicationRoleLifecycle(t *testing.T) {
	db, deploy := newApplicationProject(t)
	const roles = `[database]
owner = "app_owner"
[schema]
owner = "app_owner"
[cluster.roles.app_owner]
members = ["deployer"]
[cluster.roles.app_runtime]
`
	const table = "CREATE TABLE documents (id bigint PRIMARY KEY);\n"
	apply := func() {
		t.Helper()
		saved := reload(t, deploy.plan(t, "public"))
		deploy.apply(t, "public", saved)
		deploy.requireNoChanges(t, "public")
	}
	checkOwner := func(owner string) {
		t.Helper()
		// On a fresh database public follows pg_database_owner.
		require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_database d
			JOIN pg_namespace n ON n.nspname = 'public'
			JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = 'documents'
			WHERE d.datname = current_database() AND pg_get_userbyid(d.datdba) = $1
			  AND n.nspowner IN (d.datdba, 'pg_database_owner'::regrole)
			  AND c.relowner = 'deployer'::regrole`, owner))
	}
	checkAccess := func(member, read, write bool) {
		t.Helper()
		require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_roles
			WHERE rolname = 'app_login' AND rolcanlogin
			  AND pg_has_role('app_login', 'app_runtime', 'MEMBER') = $1
			  AND has_table_privilege('app_login', 'public.documents', 'SELECT') = $2
			  AND has_table_privilege('app_login', 'public.documents', 'INSERT') = $3`, member, read, write))
	}

	const initial = roles + `members = ["app_login"]`
	writeFile(t, "pgschema.toml", initial)
	writeFile(t, "schema.sql", table+"GRANT SELECT, INSERT ON TABLE documents TO app_runtime;")
	apply()
	checkOwner("app_owner")
	checkAccess(true, true, true)

	// The dump carries object grants. The project keeps its role declarations.
	dump, err := deploy.cli(t, "dump")
	require.NoError(t, err)
	writeFile(t, "schema.sql", dump)
	deploy.requireNoChanges(t, "public")

	// Repair drift using the dump and the original TOML.
	db.Exec(t, "REVOKE INSERT ON TABLE documents FROM app_runtime")
	checkAccess(true, true, false)
	apply()
	checkAccess(true, true, true)

	writeFile(t, "schema.sql", table+"GRANT SELECT ON TABLE documents TO app_runtime;")
	apply()
	checkAccess(true, true, false)

	// Offboarding a login leaves the group's own privileges intact.
	const groupAccess = "SELECT has_table_privilege('app_runtime','public.documents','SELECT')::int"
	writeFile(t, "pgschema.toml", roles+"members = []")
	apply()
	checkAccess(false, false, false)
	require.Equal(t, 1, db.Count(t, groupAccess))

	writeFile(t, "schema.sql", table)
	apply()
	require.Zero(t, db.Count(t, groupAccess))

	// Hand back the database and schema before retiring the roles.
	writeFile(t, "pgschema.toml", `[database]
owner = "deployer"
[schema]
owner = "deployer"
[cluster.roles.app_owner]
members = ["deployer"]
[cluster.roles.app_runtime]
members = []`)
	apply()
	writeFile(t, "pgschema.toml", "")
	deploy.requireNoChanges(t, "public")
	checkOwner("deployer")
	checkAccess(false, false, false)
	require.Equal(t, 2, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname IN ('app_owner', 'app_runtime') AND NOT rolcanlogin"))

	// A DBA can now drop the roles. Rebuild from the two saved files,
	// leaving the externally provisioned login in place.
	db.Exec(t, "DROP ROLE app_owner, app_runtime; DROP TABLE documents")
	writeFile(t, "pgschema.toml", initial)
	writeFile(t, "schema.sql", dump)
	apply()
	checkOwner("app_owner")
	checkAccess(true, true, true)
}

// The deployment login owns the function even when app_owner owns public.
// Exercise both handing off the default and actually resetting it while
// keeping the existing function private.
func TestApplicationDefaultPrivilegesLifecycle(t *testing.T) {
	db, deploy := newApplicationProject(t)
	const project = `[cluster.roles.app_owner]
members = ["deployer"]
[schema]
owner = "app_owner"
[database]
owner = "app_owner"
`
	const managed = project + `default_privileges = ["deployer"]`
	const function = "CREATE FUNCTION private_report() RETURNS integer LANGUAGE sql AS 'SELECT 1';\n"
	const rule = "ALTER DEFAULT PRIVILEGES FOR ROLE deployer REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;"
	const exception = "REVOKE EXECUTE ON FUNCTION private_report() FROM PUBLIC;"
	conn := deploy.Connect(t)
	checkAccess := func(futurePublic bool) {
		t.Helper()
		require.Zero(t, db.Count(t, "SELECT has_function_privilege('app_login','private_report()','EXECUTE')::int"))
		require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_proc WHERE oid='private_report()'::regprocedure AND proowner='deployer'::regrole"))

		// Check the actual default on a new function, then discard it.
		tx, err := conn.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		_, err = tx.Exec("CREATE FUNCTION next_report() RETURNS integer LANGUAGE sql AS 'SELECT 2'")
		require.NoError(t, err)
		var execute bool
		require.NoError(t, tx.QueryRow("SELECT has_function_privilege('app_login','next_report()','EXECUTE')").Scan(&execute))
		require.Equal(t, futurePublic, execute)
	}
	writeFile(t, "pgschema.toml", managed)
	writeFile(t, "schema.sql", function+rule)
	deploy.apply(t, "public", reload(t, deploy.plan(t, "public")))
	checkAccess(false)
	deploy.requireNoChanges(t, "public")
	dump, err := deploy.cli(t, "dump")
	require.NoError(t, err)
	require.Contains(t, dump, rule)
	writeFile(t, "schema.sql", dump)
	deploy.requireNoChanges(t, "public")

	// Hand off without changing either the default or the function.
	writeFile(t, "pgschema.toml", project)
	writeFile(t, "schema.sql", function)
	deploy.requireNoChanges(t, "public")
	checkAccess(false)

	// Reset the creator's default for future functions. Explicitly
	// retain the restriction on the existing function.
	writeFile(t, "pgschema.toml", managed)
	writeFile(t, "schema.sql", function+exception)
	reset := reload(t, deploy.plan(t, "public"))
	require.Equal(t, "ALTER DEFAULT PRIVILEGES FOR ROLE deployer GRANT EXECUTE ON FUNCTIONS TO PUBLIC;\n", sqlOf(reset))
	deploy.apply(t, "public", reset)
	checkAccess(true)
	deploy.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", project)
	deploy.requireNoChanges(t, "public")
}
