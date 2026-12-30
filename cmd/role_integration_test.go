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

// Managed roles converge on explicit attributes and PostgreSQL defaults.
// Removing a section stops management and preserves the role and its members.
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

	// The first two logins start as external members. The third shares a
	// prefix with a managed role but is never named in the config.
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
members = ["role_it_login", "role_it_report"]

[cluster.roles.role_it_report]
login = true
connection_limit = 5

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
		"GRANT role_it_owner TO role_it_deploy;",
		"GRANT role_it_runtime TO role_it_login;",
		"GRANT role_it_runtime TO role_it_report;",
		"ALTER SCHEMA public OWNER TO role_it_owner;",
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
		require.Contains(t, summary, "memberships: 3 to add\n")
		require.Contains(t, summary, "  + role_it_report (LOGIN, CONNECTION LIMIT 5)\n")
		require.Contains(t, summary, "  + role_it_login in role_it_runtime\n")
	}
	db.apply(t, "public", loaded)
	require.True(t, isMember("role_it_owner", "role_it_deploy"))
	require.True(t, isMember("role_it_runtime", "role_it_report"))
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_report' AND rolcanlogin AND rolconnlimit = 5 AND NOT rolcreatedb"))
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_owner' AND NOT rolcanlogin AND rolinherit"), "a created role gets PostgreSQL's defaults")
	require.Equal(t, 1, count("SELECT count(*) FROM pg_namespace WHERE nspname = 'public' AND nspowner = 'role_it_owner'::regrole"))
	require.Equal(t, 1, count("SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = 'item' AND tableowner = $1", db.User))
	db.requireNoChanges(t, "public")

	// Drift is repaired on both declared and defaulted attributes.
	exec("ALTER ROLE role_it_report CREATEDB CONNECTION LIMIT 9")
	second := db.plan(t, "public")
	require.Equal(t, "ALTER ROLE role_it_report WITH NOCREATEDB CONNECTION LIMIT 5;", strings.TrimSpace(sqlOf(second)))
	require.Contains(t, second.HumanColored(false), "roles: 1 to modify\n")
	require.Contains(t, second.HumanColored(false), "  ~ role_it_report (NOCREATEDB, CONNECTION LIMIT 5)\n")
	db.apply(t, "public", second)
	require.Equal(t, 1, count("SELECT count(*) FROM pg_roles WHERE rolname = 'role_it_report' AND NOT rolcreatedb AND rolconnlimit = 5"))
	db.requireNoChanges(t, "public")

	// Removing the role sections stops managing those roles. The grants
	// that roles with a section hold in them are now those roles' member_of,
	// and are revoked unless listed there.
	withoutSections := func(memberOf string) {
		writeFile(t, "pgschema.toml", `
[cluster.roles.role_it_login]
login = true
`+memberOf+`
[cluster.roles.role_it_report]
login = true
connection_limit = 5
`+memberOf+`
[schema]
owner = "role_it_owner"
`)
	}
	withoutSections("")
	unlisted := db.plan(t, "public")
	require.Contains(t, unlisted.HumanColored(false), "memberships: 2 to drop\n")
	require.Contains(t, sqlOf(unlisted), "REVOKE role_it_runtime FROM role_it_login")
	require.Contains(t, sqlOf(unlisted), "REVOKE role_it_runtime FROM role_it_report")
	require.NotContains(t, sqlOf(unlisted), "role_it_owner FROM")
	withoutSections(`member_of = ["role_it_runtime"]`)
	db.requireNoChanges(t, "public")
	require.True(t, roleExists("role_it_runtime"))
	require.True(t, roleExists("role_it_runtime_old"))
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

	// Removing a grant in schema SQL still manages that object privilege.
	// Leave the external role and its members intact.
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer PRIMARY KEY);\n")
	revoke := reload(t, db.plan(t, "public"))
	require.Equal(t, "REVOKE SELECT ON TABLE item FROM role_it_runtime;", strings.TrimSpace(sqlOf(revoke)))
	db.apply(t, "public", revoke)
	require.True(t, roleExists("role_it_runtime"))
	require.True(t, isMember("role_it_runtime", "role_it_login"))
	db.requireNoChanges(t, "public")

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

	// The connected role may be declared, but a plan may not alter it:
	// neither the role that plans nor, for a saved plan, the one that applies.
	exec("CREATE ROLE role_it_admin LOGIN SUPERUSER PASSWORD 'role_it_admin_pw'")
	admin := db.as("role_it_admin", "role_it_admin_pw")
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_admin]\nlogin = true\nsuperuser = true\n")
	admin.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_admin]\nlogin = true\nsuperuser = true\ncreatedb = true\n")
	_, err = admin.tryPlan("public")
	require.ErrorContains(t, err, "which is the role running it")
	byOther := db.plan(t, "public")
	require.ErrorContains(t, admin.tryApply("public", byOther), "which is the role applying it")
	db.apply(t, "public", byOther)

	// An administrator that is not a superuser creates a role and makes
	// itself a member, which is what lets it hand objects to the role later.
	exec("CREATE ROLE role_it_cradmin LOGIN CREATEROLE PASSWORD 'role_it_cradmin_pw'")
	exec("GRANT ALL ON SCHEMA public TO role_it_cradmin")
	exec("ALTER TABLE item OWNER TO role_it_cradmin")
	writeFile(t, "pgschema.toml", "[cluster.roles.role_it_app]\nmembers = [\"role_it_cradmin\"]\n")
	cradmin := db.as("role_it_cradmin", "role_it_cradmin_pw")
	cradmin.apply(t, "public", cradmin.plan(t, "public"))
	cradmin.requireNoChanges(t, "public")

	// A bare name means a plain grant. A grant that gives no access, or
	// more than a plain one would, is drift.
	if majorVersion >= 16 {
		exec("CREATE ROLE role_it_team")
		exec("CREATE ROLE role_it_bob")
		exec("CREATE ROLE role_it_loner NOINHERIT")
		exec("GRANT role_it_team TO role_it_bob WITH INHERIT FALSE, SET FALSE")
		exec("GRANT role_it_team TO role_it_loner WITH ADMIN TRUE, INHERIT TRUE")
		writeFile(t, "pgschema.toml", "[cluster.roles.role_it_team]\nmembers = [\"role_it_bob\", \"role_it_loner\"]\n")
		repair := db.plan(t, "public")
		require.Contains(t, sqlOf(repair), "GRANT role_it_team TO role_it_bob WITH INHERIT TRUE, SET TRUE GRANTED BY "+db.User+";")
		// An external member's own INHERIT attribute decides the default.
		require.Contains(t, sqlOf(repair), "GRANT role_it_team TO role_it_loner WITH ADMIN FALSE, INHERIT FALSE GRANTED BY "+db.User+";")
		// The repair spells that attribute out, so a saved plan is stale
		// once the member's attribute changes.
		exec("ALTER ROLE role_it_bob NOINHERIT")
		require.ErrorContains(t, db.tryApply("public", reload(t, repair)), "schema fingerprint mismatch")
		exec("ALTER ROLE role_it_bob INHERIT")
		db.apply(t, "public", repair)
		db.requireNoChanges(t, "public")
		// The creator's automatic ADMIN grant gives no access, so the plan
		// adds a grant of its own in the creator's name.
		asCreator, err := util.Connect(cradmin.connection())
		require.NoError(t, err)
		_, err = asCreator.Exec("CREATE ROLE role_it_made")
		require.NoError(t, err)
		require.NoError(t, asCreator.Close())
		writeFile(t, "pgschema.toml", "[cluster.roles.role_it_made]\nmembers = [\"role_it_cradmin\"]\n")
		access := db.plan(t, "public")
		require.Equal(t, "GRANT role_it_made TO role_it_cradmin GRANTED BY role_it_cradmin;", strings.TrimSpace(sqlOf(access)))
		db.apply(t, "public", access)
		db.requireNoChanges(t, "public")
		cradmin.requireNoChanges(t, "public")
		require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
			WHERE roleid='role_it_made'::regrole AND member='role_it_cradmin'::regrole
			AND grantor=10 AND admin_option AND NOT inherit_option AND NOT set_option`))
		// ADMIN cannot be taken from the creator, so a bare name leaves the
		// ADMIN another grantor gave it as well.
		db.Exec(t, `CREATE ROLE role_it_second;
GRANT role_it_made TO role_it_second WITH ADMIN TRUE;
SET ROLE role_it_second;
GRANT role_it_made TO role_it_cradmin WITH ADMIN TRUE;
RESET ROLE;`)
		writeFile(t, "pgschema.toml", "[cluster.roles.role_it_made]\nmembers = [\"role_it_cradmin\", {role = \"role_it_second\", admin = true}]\n")
		db.requireNoChanges(t, "public")
	} else {
		exec("CREATE ROLE role_it_team")
		exec("CREATE ROLE role_it_bob")
		exec("GRANT role_it_team TO role_it_bob WITH ADMIN OPTION")
		writeFile(t, "pgschema.toml", "[cluster.roles.role_it_team]\nmembers = [\"role_it_bob\"]\n")
		demote := db.plan(t, "public")
		require.Equal(t, "REVOKE ADMIN OPTION FOR role_it_team FROM role_it_bob;", strings.TrimSpace(sqlOf(demote)))
		db.apply(t, "public", demote)
		db.requireNoChanges(t, "public")
	}
}

func TestClusterRoles_EmptySection(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE reset_managed SUPERUSER CREATEDB CREATEROLE NOINHERIT LOGIN REPLICATION BYPASSRLS CONNECTION LIMIT 3;
		CREATE ROLE reset_external LOGIN CREATEDB;
		GRANT reset_managed TO reset_external;
		ALTER ROLE reset_managed SET work_mem = '8MB';
	`)
	writeFile(t, "schema.sql", "")
	// An omitted section leaves attributes and grants alone. An empty
	// section manages both, exactly like an explicit empty member list.
	writeFile(t, "pgschema.toml", "[cluster]")
	db.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", "[cluster.roles.reset_managed]\nmembers = []")
	explicit := db.plan(t, "public")
	writeFile(t, "pgschema.toml", "[cluster.roles.reset_managed]")
	saved := reload(t, db.plan(t, "public"))
	require.Equal(t, explicit.Groups, saved.Groups)
	require.Contains(t, sqlOf(saved), "ALTER ROLE reset_managed WITH NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT NOLOGIN NOREPLICATION NOBYPASSRLS CONNECTION LIMIT -1;")
	require.Contains(t, sqlOf(saved), "REVOKE reset_managed FROM reset_external")
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `
		SELECT count(*) FROM pg_roles WHERE rolname = 'reset_managed'
		AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND rolinherit
		AND NOT rolcanlogin AND NOT rolreplication AND NOT rolbypassrls AND rolconnlimit = -1
		AND 'work_mem=8MB' = ANY(rolconfig)`))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'reset_external' AND rolcanlogin AND rolcreatedb"))
}

func TestClusterRoles_ExactMembers(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE exact_team;
		CREATE ROLE exact_keep;
		CREATE ROLE exact_old;
		CREATE ROLE exact_new;
		CREATE ROLE exact_late;
		CREATE ROLE exact_other;
		GRANT exact_team TO exact_keep, exact_old;
	`)
	members := func(role string) string {
		t.Helper()
		var names string
		require.NoError(t, db.Conn.QueryRow(`
			SELECT coalesce(string_agg(m.rolname, ',' ORDER BY m.rolname), '')
			FROM pg_auth_members am JOIN pg_roles m ON m.oid = am.member
			WHERE am.roleid = $1::text::regrole`, role).Scan(&names))
		return names
	}

	writeFile(t, "schema.sql", "")
	const roles = "[cluster.roles.exact_team]\n"

	// The list keeps one member, replaces another and names no other roles.
	writeFile(t, "pgschema.toml", roles+`members = ["exact_keep", "exact_new"]`)
	saved := reload(t, db.plan(t, "public"))
	grantor := ""
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if version >= 16 {
		grantor = " GRANTED BY " + db.User
	}
	var statements []string
	for _, group := range saved.Groups {
		for _, step := range group.Steps {
			statements = append(statements, step.SQL)
		}
	}
	require.ElementsMatch(t, []string{
		"GRANT exact_team TO exact_new;",
		"REVOKE exact_team FROM exact_old" + grantor + ";",
	}, statements)
	require.Contains(t, saved.HumanColored(false), "  - exact_old in exact_team\n")
	require.Equal(t, "exact_keep,exact_old", members("exact_team"))

	// Neither exact_old nor exact_late appears in the file. Losing or gaining
	// either membership must invalidate the saved list before anything runs.
	db.Exec(t, "REVOKE exact_team FROM exact_old")
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	require.Equal(t, "exact_keep", members("exact_team"))
	db.Exec(t, "GRANT exact_team TO exact_old, exact_late")
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	require.Equal(t, "exact_keep,exact_late,exact_old", members("exact_team"))

	// A grant of a role without a section neither invalidates the plan
	// nor gets revoked by it.
	db.Exec(t, "REVOKE exact_team FROM exact_late; GRANT exact_other TO exact_keep")
	db.apply(t, "public", saved)
	require.Equal(t, "exact_keep,exact_new", members("exact_team"))
	db.requireNoChanges(t, "public")

	writeFile(t, "pgschema.toml", roles+"members = []")
	explicit := db.plan(t, "public")
	writeFile(t, "pgschema.toml", roles)
	clearMembers := reload(t, db.plan(t, "public"))
	require.Equal(t, sqlOf(explicit), sqlOf(clearMembers))
	require.Contains(t, clearMembers.HumanColored(false), "memberships: 2 to drop\n")
	db.apply(t, "public", clearMembers)
	require.Empty(t, members("exact_team"))
	require.Equal(t, "exact_keep", members("exact_other"))
	db.requireNoChanges(t, "public")
}

// A missing grantee on a sibling database must not trigger even a temporary
// CREATE ROLE or a GRANT to the plan user during apply --file.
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
	applyFile := func() error {
		t.Helper()
		provider, err := planCmd.CreateDesiredStateProvider(&planCmd.PlanConfig{
			TargetConnection: target, PlanDBConnection: planTarget, Schema: "public", File: "schema.sql",
		})
		require.NoError(t, err)
		defer provider.Stop()
		return apply.ApplyMigration(&apply.ApplyConfig{
			TargetConnection: target, PlanDBConnection: planTarget,
			Schema: "public", File: "schema.sql", AutoApprove: true, Quiet: true,
		}, provider)
	}
	err := applyFile()
	require.ErrorContains(t, err, "missing from the external plan database")
	require.ErrorContains(t, err, "embedded plan database")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname IN ('role_sc_owner', 'role_sc_reader')"))
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename='item'"))

	// Existing roles can still be reconciled. A second run must converge.
	db.Exec(t, "CREATE ROLE role_sc_owner; CREATE ROLE role_sc_reader")
	for range 2 {
		require.NoError(t, applyFile())
		require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'role_sc_reader' AND rolcanlogin"))
		require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('role_sc_reader', 'item', 'SELECT')::int"))
		require.Zero(t, planDB.Count(t, `SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pgschema\_tmp\_%'`))
	}
	db.requireNoChanges(t, "public")
}

// A connection can start with SET ROLE already in effect. Both the login and
// its effective role are protected, including when applying another user's plan.
func TestClusterRoles_SessionUser(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE role_session_login LOGIN PASSWORD 'pw';
		CREATE ROLE role_session_admin SUPERUSER;
		GRANT role_session_admin TO role_session_login;
		ALTER ROLE role_session_login SET role TO role_session_admin;
	`)
	login := db.as("role_session_login", "pw")
	writeFile(t, "schema.sql", "")
	for _, role := range []string{"role_session_login", "role_session_admin"} {
		writeFile(t, "pgschema.toml", "[cluster.roles."+role+"]\ncreatedb = true\n")
		_, err := login.tryPlan("public")
		require.ErrorContains(t, err, role+", which is the role running it")
		saved := reload(t, db.plan(t, "public"))
		require.ErrorContains(t, login.tryApply("public", saved), role+", which is the role applying it")
	}
}

// A missing grant has no pg_auth_members row to fingerprint. The external
// role still has to exist when a saved plan grants the membership.
func TestClusterRoles_ExternalMemberDisappears(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE role_external_login LOGIN")
	writeFile(t, "schema.sql", "")
	writeFile(t, "pgschema.toml", `
[cluster.roles.role_external_team]
members = ["role_external_login"]
`)
	saved := reload(t, db.plan(t, "public"))
	db.Exec(t, "DROP ROLE role_external_login")
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'role_external_team'"))
}

// Exercise the supported parts of #627 together, including an external login
// and an unrelated provider membership. Planning twice must see the same drift.
func TestClusterRoles_OwnershipDrift(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE drift_provider LOGIN;
		CREATE ROLE drift_login LOGIN;
		GRANT drift_provider TO drift_login WITH ADMIN OPTION;
		CREATE ROLE drift_owner;
		CREATE ROLE drift_reader LOGIN;
		CREATE TABLE documents(id integer PRIMARY KEY);
		ALTER TABLE documents OWNER TO drift_provider;
		ALTER SCHEMA public OWNER TO drift_provider;
	`)
	writeFile(t, "pgschema.toml", `
[cluster.roles.drift_reader]
login = false
members = ["drift_login"]
[database]
owner = "drift_owner"
[schema]
owner = "drift_owner"
`)
	writeFile(t, "schema.sql", `
CREATE TABLE documents(id integer PRIMARY KEY);
ALTER DEFAULT PRIVILEGES IN SCHEMA public FOR ROLE drift_owner GRANT SELECT ON TABLES TO drift_reader;
`)
	saved := reload(t, db.plan(t, "public"))
	var statements []string
	for _, group := range saved.Groups {
		for _, step := range group.Steps {
			statements = append(statements, step.SQL)
		}
	}
	require.ElementsMatch(t, []string{
		"ALTER ROLE drift_reader WITH NOLOGIN;",
		"GRANT drift_reader TO drift_login;",
		"ALTER DATABASE " + db.Name + " OWNER TO drift_owner;",
		"ALTER SCHEMA public OWNER TO drift_owner;",
		"ALTER DEFAULT PRIVILEGES FOR ROLE drift_owner IN SCHEMA public GRANT SELECT ON TABLES TO drift_reader;",
	}, statements)
	require.Equal(t, sqlOf(saved), sqlOf(db.plan(t, "public")))
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `
		SELECT count(*) FROM pg_auth_members am
		JOIN pg_roles r ON r.oid = am.roleid JOIN pg_roles m ON m.oid = am.member
		WHERE r.rolname = 'drift_provider' AND m.rolname = 'drift_login'
			AND r.rolcanlogin AND m.rolcanlogin AND am.admin_option`))
}

// PostgreSQL distinguishes the quoted role from the PUBLIC pseudo-role.
// The privilege IR represents the latter as "PUBLIC" and cannot tell them
// apart. An ambiguous grant must never turn into a grant to everyone.
func TestClusterRoles_QuotedPublicGrantee(t *testing.T) {
	db := newTargetDB(t)
	writeFile(t, "pgschema.toml", `[cluster.roles."PUBLIC"]`)
	for _, grant := range []string{
		`GRANT SELECT ON t TO "PUBLIC";`,
		`GRANT SELECT (id) ON t TO "PUBLIC";`,
		`CREATE POLICY p ON t TO "PUBLIC" USING (true);`,
		`ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO "PUBLIC";`,
	} {
		writeFile(t, "schema.sql", "CREATE TABLE t(id int); "+grant)
		_, err := db.tryPlan("public")
		require.ErrorContains(t, err, "PUBLIC pseudo-role", grant)
	}
	// Mixed-case roles in policies are unambiguous and keep their spelling.
	writeFile(t, "pgschema.toml", `[cluster.roles."Public"]
[cluster.roles."PUBLIC"]
[schema]
owner = "PUBLIC"
`)
	writeFile(t, "schema.sql", `CREATE TABLE t(id int);
		GRANT SELECT ON t TO PUBLIC;
		CREATE POLICY p ON t TO "Public" USING (true);
		CREATE POLICY everyone ON t TO PUBLIC USING (true);`)
	p := db.plan(t, "public")
	require.Contains(t, sqlOf(p), `TO "Public" USING`)
	require.Contains(t, sqlOf(p), `TO PUBLIC USING`)
	require.Contains(t, sqlOf(p), "GRANT SELECT ON TABLE t TO PUBLIC;")
	db.apply(t, "public", p)
	db.requireNoChanges(t, "public")
}

func TestClusterRoles_ReverseMembership(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE reverse_a; CREATE ROLE reverse_b; GRANT reverse_a TO reverse_b")
	writeFile(t, "schema.sql", "")
	writeFile(t, "pgschema.toml", `
[cluster.roles.reverse_a]
members = []
[cluster.roles.reverse_b]
members = ["reverse_a"]
`)
	saved := reload(t, db.plan(t, "public"))
	require.Less(t, strings.Index(sqlOf(saved), "REVOKE reverse_a"), strings.Index(sqlOf(saved), "GRANT reverse_b"))
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
}

func TestClusterRoles_RevokeMultipleGrantors(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if version < 16 {
		t.Skip("Multiple grantors and automatic creator administration require PostgreSQL 16")
	}
	// Two grants to the same member, one depending on an ADMIN grant
	// that sorts before it. The creator also has two grants, only one
	// of which should be removed.
	db.Exec(t, `
		CREATE ROLE "exact.creator" CREATEROLE;
		CREATE ROLE "exact.admin";
		CREATE ROLE "exact.login";
		SET ROLE "exact.creator";
		CREATE ROLE exact_shared;
		GRANT exact_shared TO "exact.creator";
		RESET ROLE;
		GRANT exact_shared TO "exact.admin" WITH ADMIN OPTION;
		SET ROLE "exact.admin";
		GRANT exact_shared TO "exact.login";
		RESET ROLE;
		GRANT exact_shared TO "exact.login";
	`)
	writeFile(t, "schema.sql", "")
	// Keeping a dependent grant must not implicitly cascade a revoke.
	writeFile(t, "pgschema.toml", `
[cluster.roles."exact.admin"]
[cluster.roles.exact_shared]
members = ["exact.login"]
`)
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, `cannot revoke exact_shared from "exact.admin": the grant to "exact.login" depends`)

	writeFile(t, "pgschema.toml", `[cluster.roles."exact.admin"]
[cluster.roles.exact_shared]
members = []`)
	// Unlisted administrators lose membership too. Revoke a dependent
	// grant before revoking its grantor, without touching creator ADMIN.
	db.Exec(t, `SET ROLE "exact.admin";
		GRANT exact_shared TO "exact.login" WITH ADMIN OPTION;
		RESET ROLE;`)
	saved := reload(t, db.plan(t, "public"))
	require.Contains(t, saved.HumanColored(false), "memberships: 3 to drop")
	require.Contains(t, sqlOf(saved), `REVOKE exact_shared FROM "exact.login" GRANTED BY "exact.admin";`)
	require.Equal(t, sqlOf(saved), sqlOf(db.plan(t, "public")))
	db.apply(t, "public", saved)
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_auth_members WHERE roleid = 'exact_shared'::regrole"))
	require.Equal(t, 1, db.Count(t, `
		SELECT count(*) FROM pg_auth_members WHERE roleid = 'exact_shared'::regrole
		    AND member = '"exact.creator"'::regrole AND grantor = 10
		    AND admin_option AND NOT inherit_option AND NOT set_option`))
	db.requireNoChanges(t, "public")
}

// A reversal can also pass through an external role. Its own grants
// constrain the order without becoming part of the managed member list.
func TestClusterRoles_ReverseViaExternalRole(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE chain_a;
		CREATE ROLE chain_b;
		CREATE ROLE chain_external;
		CREATE ROLE chain_middle;
		GRANT chain_a TO chain_external;
		GRANT chain_external TO chain_middle;
		GRANT chain_middle TO chain_b;
	`)
	writeFile(t, "schema.sql", "")
	writeFile(t, "pgschema.toml", `
[cluster.roles.chain_a]
[cluster.roles.chain_b]
members = ["chain_a"]
member_of = ["chain_middle"]
`)
	saved := reload(t, db.plan(t, "public"))
	// Removing the external link changes the required order, invalidating
	// the plan even though no managed role changed.
	db.Exec(t, "REVOKE chain_external FROM chain_middle")
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	db.Exec(t, "GRANT chain_external TO chain_middle")
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 2, db.Count(t, `
		SELECT count(*) FROM pg_auth_members
		WHERE (roleid = 'chain_external'::regrole AND member = 'chain_middle'::regrole)
		   OR (roleid = 'chain_middle'::regrole AND member = 'chain_b'::regrole)`))

	// Keeping the old link as well would leave a permanent cycle.
	writeFile(t, "pgschema.toml", `
[cluster.roles.chain_a]
members = ["chain_external"]
[cluster.roles.chain_b]
members = ["chain_a"]
member_of = ["chain_middle"]
`)
	_, err := db.tryPlan("public")
	require.ErrorContains(t, err, "membership cycle")

	// Without member_of the link to chain_middle is revoked, and the cycle
	// goes with it once that revoke runs first.
	writeFile(t, "pgschema.toml", `
[cluster.roles.chain_a]
members = ["chain_external"]
[cluster.roles.chain_b]
members = ["chain_a"]
`)
	reversed := reload(t, db.plan(t, "public"))
	require.Less(t, strings.Index(sqlOf(reversed), "REVOKE chain_middle FROM chain_b"), strings.Index(sqlOf(reversed), "GRANT chain_a TO chain_external"))
	db.apply(t, "public", reversed)
	db.requireNoChanges(t, "public")
}
