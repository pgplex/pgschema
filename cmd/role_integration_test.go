package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/apply"
	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// TestClusterRoles covers [cluster]: managed roles are created, reconciled on
// the keys that are written and dropped only when declared absent, declared
// memberships are granted and never revoked, and the next plan is empty.
func TestClusterRoles(t *testing.T) {
	db := newTargetDB(t)
	majorVersion, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	exec := func(statement string) { t.Helper(); db.Exec(t, statement) }
	count := func(query string, args ...any) int { t.Helper(); return db.Count(t, query, args...) }
	roleExists := func(name string) bool {
		t.Helper()
		return count("SELECT count(*) FROM pg_roles WHERE rolname = $1", name) == 1
	}
	isMember := func(role, member string) bool {
		t.Helper()
		return count(`SELECT count(*) FROM pg_auth_members am
			JOIN pg_roles r ON r.oid = am.roleid JOIN pg_roles m ON m.oid = am.member
			WHERE r.rolname = $1 AND m.rolname = $2`, role, member) > 0
	}

	// Roles that exist before pgschema manages any. The two logins are only
	// ever named as members, and one shares a prefix with a managed role.
	exec("CREATE ROLE role_it_deploy LOGIN")
	exec("CREATE ROLE role_it_login LOGIN")
	exec("CREATE ROLE role_it_runtime_old LOGIN")

	const schemaSQL = `
CREATE TABLE item (id integer PRIMARY KEY);
GRANT SELECT ON item TO role_it_runtime;
`
	writeFile(t, "schema.sql", schemaSQL)
	const configV1 = `
[cluster.roles.role_it_owner]
members = ["role_it_deploy"]

[cluster.roles.role_it_runtime]
members = ["role_it_login"]

[cluster.roles.role_it_report]
login = true
connection_limit = 5
member_of = ["pg_read_all_data", "role_it_runtime"]

[schema]
owner = "role_it_owner"
`
	writeFile(t, "pgschema.toml", configV1)

	// Roles first, so the schema can be handed to one and grant to another.
	first := db.plan(t, "public")
	firstSQL := sqlOf(first)
	for _, statement := range []string{
		"CREATE ROLE role_it_owner;",
		"CREATE ROLE role_it_report WITH LOGIN CONNECTION LIMIT 5;",
		"CREATE ROLE role_it_runtime;",
		"GRANT pg_read_all_data TO role_it_report;",
		"GRANT role_it_owner TO role_it_deploy;",
		"GRANT role_it_runtime TO role_it_login;",
		"GRANT role_it_runtime TO role_it_report;",
		"ALTER TABLE item OWNER TO role_it_owner;",
		"GRANT SELECT ON TABLE item TO role_it_runtime;",
	} {
		require.Contains(t, firstSQL, statement)
	}
	require.NotContains(t, firstSQL, "role_it_runtime_old")
	require.Less(t, strings.Index(firstSQL, "GRANT role_it_runtime TO role_it_report;"), strings.Index(firstSQL, "ALTER SCHEMA public OWNER TO role_it_owner;"))
	require.Less(t, strings.Index(firstSQL, "CREATE ROLE role_it_runtime;"), strings.Index(firstSQL, "GRANT role_it_owner TO role_it_deploy;"))

	// The summary lists roles and memberships, and a plan read back from its
	// file lists the same.
	loaded := reload(t, first)
	for _, summary := range []string{first.HumanColored(false), loaded.HumanColored(false)} {
		require.Contains(t, summary, "roles: 3 to add\n")
		require.Contains(t, summary, "memberships: 4 to add\n")
		require.Contains(t, summary, "  + role_it_report\n")
		require.Contains(t, summary, "  + role_it_login in role_it_runtime\n")
	}
	db.apply(t, "public", loaded)
	require.True(t, isMember("role_it_owner", "role_it_deploy"))
	require.True(t, isMember("pg_read_all_data", "role_it_report"))
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_report' AND rolcanlogin AND rolconnlimit = 5 AND NOT rolcreatedb"))
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_owner' AND NOT rolcanlogin AND rolinherit"), "a created role gets PostgreSQL's defaults")
	require.Empty(t, ownersOtherThan(t, db.Conn, "role_it_owner"))
	db.requireNoChanges(t, "public")

	// A written key is reconciled; one that is not written is left alone.
	exec("ALTER ROLE role_it_report CREATEDB CONNECTION LIMIT 9")
	second := db.plan(t, "public")
	require.Equal(t, "ALTER ROLE role_it_report WITH CONNECTION LIMIT 5;", strings.TrimSpace(sqlOf(second)))
	require.Contains(t, second.HumanColored(false), "roles: 1 to modify\n")
	db.apply(t, "public", second)
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_report' AND rolcreatedb AND rolconnlimit = 5"))
	db.requireNoChanges(t, "public")

	// An empty section adopts a role as it is. Removing a section, or a name
	// from a list, stops managing it and takes nothing away.
	writeFile(t, "pgschema.toml", `
[cluster.roles.role_it_owner]

[cluster.roles.role_it_login]

[cluster.roles.role_it_report]
login = true

[schema]
owner = "role_it_owner"
`)
	db.requireNoChanges(t, "public")
	require.True(t, roleExists("role_it_runtime"))
	require.True(t, isMember("role_it_owner", "role_it_deploy"))
	require.True(t, isMember("role_it_runtime", "role_it_login"))
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_login' AND rolcanlogin"))

	// A managed role changed behind a saved plan is a concurrent change.
	writeFile(t, "pgschema.toml", `
[cluster.roles.role_it_report]
login = true
connection_limit = 3
`)
	saved := db.plan(t, "public")
	exec("ALTER ROLE role_it_report NOINHERIT")
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	exec("ALTER ROLE role_it_report INHERIT")
	db.apply(t, "public", db.plan(t, "public"))
	db.requireNoChanges(t, "public")

	// Only state = "absent" drops a role, and only the one it names. The role
	// goes after the schema's steps, which take its grants away first.
	exec("CREATE ROLE role_it_report_2")
	exec("REVOKE pg_read_all_data, role_it_runtime FROM role_it_report")
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer PRIMARY KEY);\n")
	writeFile(t, "pgschema.toml", `
[cluster.roles.role_it_runtime]
state = "absent"

[cluster.roles.role_it_gone]
state = "absent"
`)
	retire := db.plan(t, "public")
	retireSQL := sqlOf(retire)
	require.Contains(t, retireSQL, "REVOKE SELECT ON TABLE item FROM role_it_runtime;")
	require.True(t, strings.HasSuffix(strings.TrimSpace(retireSQL), "DROP ROLE role_it_runtime;"), retireSQL)
	require.NotContains(t, retireSQL, "role_it_gone")
	require.Contains(t, retire.HumanColored(false), "roles: 1 to drop\n")
	db.apply(t, "public", retire)
	require.False(t, roleExists("role_it_runtime"))
	require.True(t, roleExists("role_it_runtime_old"))
	require.True(t, roleExists("role_it_report_2"))
	db.requireNoChanges(t, "public")

	// A schema file may not grant to a role the same run retires.
	writeFile(t, "schema.sql", schemaSQL)
	exec("CREATE ROLE role_it_runtime")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "declares it absent")
	exec("DROP ROLE role_it_runtime")
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer PRIMARY KEY);\n")

	// Roles the target cannot satisfy are reported before anything is planned.
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_team]\nmembers = [\"role_it_nobody\"]\n")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "role_it_nobody")
	// PostgreSQL would shorten a longer name and create another role.
	writeFile(t, "pgschema.toml", "[cluster.roles."+strings.Repeat("r", 64)+"]\n")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "is 64 bytes long, and the target keeps 63")
	writeFile(t, "pgschema.toml", "[cluster.roles."+db.User+"]\n")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "cannot be managed")

	// The connected role may be declared, but a plan may not alter or drop it:
	// neither the role that plans nor, for a saved plan, the one that applies.
	exec("CREATE ROLE role_it_admin LOGIN SUPERUSER PASSWORD 'role_it_admin_pw'")
	admin := db.as("role_it_admin", "role_it_admin_pw")
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_admin]\nsuperuser = true\n")
	admin.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_admin]\ncreatedb = true\n")
	_, err = admin.tryPlan("public")
	require.ErrorContains(t, err, "which is the role running it")
	byOther := db.plan(t, "public")
	require.ErrorContains(t, admin.tryApply("public", byOther), "which is the role applying it")
	db.apply(t, "public", byOther)
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_admin]\nstate = \"absent\"\n")
	_, err = admin.tryPlan("public")
	require.ErrorContains(t, err, "which is the role running it")

	// An administrator that is not a superuser creates a role and makes
	// itself a member, which is what lets it hand objects to the role later.
	exec("CREATE ROLE role_it_cradmin LOGIN CREATEROLE PASSWORD 'role_it_cradmin_pw'")
	exec("GRANT ALL ON SCHEMA public TO role_it_cradmin")
	exec("ALTER TABLE item OWNER TO role_it_cradmin")
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_app]\nmembers = [\"role_it_cradmin\"]\n")
	cradmin := db.as("role_it_cradmin", "role_it_cradmin_pw")
	cradmin.apply(t, "public", cradmin.plan(t, "public"))
	cradmin.requireNoChanges(t, "public")

	// A membership that exists but lets the member do nothing with the role
	// is reported with the statement that repairs it. Before PostgreSQL 16
	// a membership has no such options.
	if majorVersion >= 16 {
		exec("CREATE ROLE role_it_team")
		exec("CREATE ROLE role_it_bob")
		exec("GRANT role_it_team TO role_it_bob WITH INHERIT FALSE, SET FALSE")
		writeFile(t, "pgschema.toml", "[cluster.roles.role_it_team]\nmembers = [\"role_it_bob\"]\n")
		_, err = db.tryPlan("public")
		require.ErrorContains(t, err, "GRANT role_it_team TO role_it_bob WITH INHERIT TRUE, SET TRUE;")

		// So is the row a role's creator gets, which carries ADMIN alone.
		asCreator, err := util.Connect(cradmin.connection())
		require.NoError(t, err)
		_, err = asCreator.Exec("CREATE ROLE role_it_made")
		require.NoError(t, err)
		require.NoError(t, asCreator.Close())
		writeFile(t, "pgschema.toml", "[cluster.roles.role_it_made]\nmembers = [\"role_it_cradmin\"]\n")
		_, err = db.tryPlan("public")
		require.ErrorContains(t, err, "GRANT role_it_made TO role_it_cradmin WITH INHERIT TRUE, SET TRUE;")
	}
}

// TestClusterRoles_PlanDatabaseOnTargetCluster covers apply --file with a plan
// database on the target's own cluster. The placeholder made there for a role
// the plan creates is visible to the target, so it has to be gone before the
// plan is applied.
func TestClusterRoles_PlanDatabaseOnTargetCluster(t *testing.T) {
	db, planDB := newTargetDB(t), newTargetDB(t)

	writeFile(t, "schema.sql", `
CREATE TABLE item (id integer PRIMARY KEY);
GRANT SELECT ON item TO role_sc_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE role_sc_owner IN SCHEMA public GRANT SELECT ON TABLES TO role_sc_reader;
`)
	writeFile(t, "pgschema.toml", `
[cluster.roles.role_sc_owner]

[cluster.roles.role_sc_reader]
login = true
`)

	target, planTarget := db.connection(), planDB.connection()
	applyFile := func() {
		t.Helper()
		provider, err := planCmd.CreateDesiredStateProvider(&planCmd.PlanConfig{
			TargetConnection: target, PlanDBConnection: planTarget, Schema: "public", File: "schema.sql",
		})
		require.NoError(t, err)
		err = apply.ApplyMigration(&apply.ApplyConfig{
			TargetConnection: target, PlanDBConnection: planTarget,
			Schema: "public", File: "schema.sql", AutoApprove: true, Quiet: true,
		}, provider)
		require.NoError(t, provider.Stop())
		require.NoError(t, err)

		// Stop must not take away a role the plan has made real since.
		require.Equal(t, 2, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname IN ('role_sc_owner', 'role_sc_reader')"))
		require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname IN ('role_sc_owner', 'role_sc_reader') AND rolcanlogin"))
		require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('role_sc_reader', 'item', 'SELECT')::int"))
		require.Zero(t, planDB.Count(t, `SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pgschema\_tmp\_%'`))
	}
	applyFile()
	// The second run finds the real roles and leaves them alone.
	applyFile()
}
