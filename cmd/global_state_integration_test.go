package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// Adopt an existing database while leaving login and provider roles external.
// Exercise the same saved-plan workflow for adoption and each individual repair.
func TestGlobalStateAdoptionAndDrift(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
CREATE ROLE provider_admin LOGIN;
CREATE ROLE app_login LOGIN;
GRANT provider_admin TO app_login WITH ADMIN OPTION;
CREATE TABLE documents(id bigint PRIMARY KEY);
ALTER TABLE documents OWNER TO provider_admin;
ALTER SCHEMA public OWNER TO provider_admin;`)
	db.Exec(t, "ALTER DATABASE "+db.Name+" OWNER TO provider_admin;")
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	member := `{role = "app_login", admin = false}`
	membership := "GRANT app_runtime TO app_login;"
	repairAdmin := "REVOKE ADMIN OPTION FOR app_runtime FROM app_login;"
	if version >= 16 {
		member = `{role = "app_login", admin = false, inherit = true, set = false}`
		membership = "GRANT app_runtime TO app_login WITH ADMIN FALSE, INHERIT TRUE, SET FALSE;"
		repairAdmin = "GRANT app_runtime TO app_login WITH ADMIN FALSE GRANTED BY " + db.User + ";"
	}
	writeFile(t, "pgschema.toml", `[cluster.roles.app_owner]
[cluster.roles.app_runtime]
members = [`+member+`]

[database]
owner = "app_owner"
default_privileges = ["app_owner"]

[schema]
owner = "app_owner"`)
	writeFile(t, "schema.sql", `CREATE TABLE documents(id bigint PRIMARY KEY);
GRANT SELECT, INSERT ON TABLE documents TO app_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE app_owner REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;`)

	snapshot := func() string {
		t.Helper()
		var state string
		require.NoError(t, db.Conn.QueryRow(`SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(r) - 'rolpassword' ORDER BY oid) FROM pg_roles r),
			(SELECT jsonb_agg(a ORDER BY roleid, member, grantor) FROM pg_auth_members a),
			(SELECT jsonb_agg(d ORDER BY oid) FROM pg_default_acl d),
			(SELECT datdba FROM pg_database WHERE datname = current_database()),
			(SELECT nspowner FROM pg_namespace WHERE nspname = 'public'),
			(SELECT jsonb_build_array(relowner, relacl) FROM pg_class WHERE oid = 'public.documents'::regclass)
		)::text`).Scan(&state))
		return state
	}
	apply := func(want ...string) {
		t.Helper()
		before := snapshot()
		first := db.plan(t, "public")
		second := db.plan(t, "public")
		require.Equal(t, before, snapshot(), "planning changed the target")
		require.Equal(t, first.Groups, second.Groups)
		require.Equal(t, first.SourceFingerprint, second.SourceFingerprint)
		saved := reload(t, first)
		require.Equal(t, strings.Join(want, "\n\n"), strings.TrimSpace(sqlOf(saved)))
		db.apply(t, "public", saved)
		db.requireNoChanges(t, "public")
	}

	database := "ALTER DATABASE " + db.Name + " OWNER TO app_owner;"
	defaults := "ALTER DEFAULT PRIVILEGES FOR ROLE app_owner REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;"
	schema := "ALTER SCHEMA public OWNER TO app_owner;"
	grants := "GRANT INSERT, SELECT ON TABLE documents TO app_runtime;"
	apply("CREATE ROLE app_owner;", "CREATE ROLE app_runtime;", membership, database, defaults, schema, grants)

	for _, drift := range []struct{ change, repair string }{
		{"ALTER ROLE app_runtime LOGIN", "ALTER ROLE app_runtime WITH NOLOGIN;"},
		{"REVOKE app_runtime FROM app_login", membership},
		{"GRANT app_runtime TO app_login WITH ADMIN OPTION", repairAdmin},
		{"ALTER DATABASE " + db.Name + " OWNER TO provider_admin", database},
		{"ALTER SCHEMA public OWNER TO provider_admin", schema},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE app_owner GRANT EXECUTE ON FUNCTIONS TO PUBLIC", defaults},
		{"REVOKE INSERT, SELECT ON TABLE documents FROM app_runtime", grants},
	} {
		db.Exec(t, drift.change)
		apply(drift.repair)
	}

	if version >= 16 {
		db.Exec(t, "GRANT app_runtime TO app_login WITH SET TRUE")
		apply("GRANT app_runtime TO app_login WITH SET FALSE GRANTED BY " + db.User + ";")
		db.Exec(t, "GRANT app_runtime TO app_login WITH INHERIT FALSE")
		apply("GRANT app_runtime TO app_login WITH INHERIT TRUE GRANTED BY " + db.User + ";")
	}
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_tables
		WHERE schemaname = 'public' AND tablename = 'documents' AND tableowner = 'provider_admin'`))
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members a
		JOIN pg_roles r ON r.oid = a.roleid JOIN pg_roles m ON m.oid = a.member
		WHERE r.rolname = 'provider_admin' AND m.rolname = 'app_login'
		  AND r.rolcanlogin AND m.rolcanlogin AND a.admin_option`))
}

func TestRoleAuthorityBeforeConcurrentIndex(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE team;
CREATE ROLE old_member;
GRANT team TO old_member;
CREATE ROLE limited_deploy LOGIN PASSWORD 'pw';
GRANT CREATE ON SCHEMA public TO limited_deploy;
CREATE TABLE documents(id bigint PRIMARY KEY, label text);
ALTER TABLE documents OWNER TO limited_deploy;`)
	writeFile(t, "pgschema.toml", "[cluster.roles.team]")
	writeFile(t, "schema.sql", `CREATE TABLE documents(id bigint PRIMARY KEY, label text);
CREATE INDEX search_by_label ON documents (label);`)
	saved := reload(t, db.plan(t, "public"))
	require.Greater(t, len(saved.Groups), 1)
	sql := sqlOf(saved)
	require.Contains(t, sql, "CREATE INDEX CONCURRENTLY")
	require.Greater(t, strings.Index(sql, "REVOKE team FROM old_member"), strings.Index(sql, "CREATE INDEX CONCURRENTLY"))

	err := db.as("limited_deploy", "pw").tryApply("public", saved)
	require.ErrorContains(t, err, "ADMIN OPTION")
	require.ErrorContains(t, err, "Nothing was applied")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname='search_by_label'"))
	// An authorized user can retry the original saved plan.
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
}

// An unrelated grant cannot confer SET on the intended schema owner.
// Check the transfer before executing any step of the multi-group plan.
func TestOwnershipBeforeEnumCommit(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if version < 16 {
		t.Skip("requires separate INHERIT and SET options")
	}
	db.Exec(t, `
CREATE ROLE app_owner;
CREATE ROLE limited_deploy LOGIN CREATEROLE PASSWORD 'pw';
ALTER SCHEMA public OWNER TO limited_deploy;
GRANT CREATE ON DATABASE `+db.Name+` TO limited_deploy;
GRANT app_owner TO limited_deploy WITH INHERIT TRUE, SET FALSE;
CREATE TYPE status AS ENUM ('draft');
ALTER TYPE status OWNER TO app_owner;`)
	writeFile(t, "pgschema.toml", `[cluster.roles.unrelated]
members = ["limited_deploy"]
[schema]
owner = "app_owner"`)
	writeFile(t, "schema.sql", `CREATE TYPE status AS ENUM ('draft','published');
CREATE TABLE documents(id bigint PRIMARY KEY, state status DEFAULT 'published');`)

	saved := reload(t, db.plan(t, "public"))
	require.Greater(t, len(saved.Groups), 1)
	require.Contains(t, sqlOf(saved), "ALTER SCHEMA public OWNER TO app_owner;")
	limited := db.as("limited_deploy", "pw")
	err = limited.tryApply("public", saved)
	require.ErrorContains(t, err, "cannot SET ROLE to app_owner")
	require.ErrorContains(t, err, "Nothing was applied")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'unrelated'"))
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_enum WHERE enumtypid = 'status'::regtype AND enumlabel = 'published'"))

	db.Exec(t, "GRANT app_owner TO limited_deploy WITH SET TRUE")
	limited.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
}

// A legacy role drop in a later group must block even a superuser before
// an earlier CREATE INDEX CONCURRENTLY can commit.
func TestLegacyDropRoleBeforeConcurrentIndex(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE "retire.me"; CREATE TABLE documents(id bigint PRIMARY KEY, label text);`)
	writeFile(t, "schema.sql", `CREATE TABLE documents(id bigint PRIMARY KEY, label text);
CREATE INDEX search_by_label ON documents (label);`)
	p := db.plan(t, "public")
	require.Contains(t, sqlOf(p), "CREATE INDEX CONCURRENTLY")
	p.Groups = append(p.Groups, plan.ExecutionGroup{Steps: []plan.Step{{
		Type: "role", Operation: "drop", Path: `"retire.me"`, SQL: `DROP ROLE "retire.me";`,
	}}})
	saved := reload(t, p)
	err := db.tryApply("public", saved)
	require.ErrorContains(t, err, `DROP ROLE for "retire.me"`)
	require.ErrorContains(t, err, "Regenerate the plan")
	require.ErrorContains(t, err, "Nothing was applied")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname='search_by_label'"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname='retire.me'"))
}

// A missing role contributes no row to the catalog fingerprint. Removing
// its section must still prevent a saved plan creating it, even as superuser.
func TestClusterRoles_RemovedBeforeCreate(t *testing.T) {
	db := newTargetDB(t)
	writeFile(t, "schema.sql", "")
	const keep = "[cluster.roles.keep_me]\n"
	writeFile(t, "pgschema.toml", keep+`[cluster.roles."removed.login"]
login = true`)
	saved := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(saved), `CREATE ROLE "removed.login" WITH LOGIN;`)
	writeFile(t, "pgschema.toml", keep)
	fresh := db.plan(t, "public")
	require.Equal(t, saved.SourceFingerprint, fresh.SourceFingerprint)
	require.Equal(t, "CREATE ROLE keep_me;", strings.TrimSpace(sqlOf(fresh)))
	err := db.tryApply("public", saved)
	require.ErrorContains(t, err, `"removed.login" outside the configured`)
	require.ErrorContains(t, err, "Regenerate the plan")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname IN ('keep_me', 'removed.login')"))
	db.apply(t, "public", fresh)
	db.requireNoChanges(t, "public")
}

// Removing an external administrator revokes the membership, not the login.
// A saved revoke must still match the current managed member list.
func TestClusterRoles_ExternalAdministrator(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE "external.admin" LOGIN;`)
	writeFile(t, "schema.sql", "")
	const team = "[cluster.roles.ext_runtime]\n"
	const listed = team + `members = [{role = "external.admin", admin = true}]`
	writeFile(t, "pgschema.toml", listed)
	add := reload(t, db.plan(t, "public"))
	writeFile(t, "pgschema.toml", team)
	require.ErrorContains(t, db.tryApply("public", add), "configured members")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'ext_runtime'"))
	writeFile(t, "pgschema.toml", listed)
	db.apply(t, "public", add)
	db.requireNoChanges(t, "public")
	const grants = `SELECT count(*) FROM pg_auth_members
		WHERE roleid='ext_runtime'::regrole AND member='"external.admin"'::regrole`
	require.Equal(t, 1, db.Count(t, grants+" AND admin_option"))

	writeFile(t, "pgschema.toml", team+"members = []")
	saved := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(saved), `REVOKE ext_runtime FROM "external.admin"`)
	writeFile(t, "pgschema.toml", team+`members = ["external.admin"]`)
	require.ErrorContains(t, db.tryApply("public", saved), "configured members")
	require.Equal(t, 1, db.Count(t, grants+" AND admin_option"))
	db.requireNoChanges(t, "public")

	writeFile(t, "pgschema.toml", team)
	db.apply(t, "public", saved)
	require.Zero(t, db.Count(t, grants))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'external.admin' AND rolcanlogin"))
	db.requireNoChanges(t, "public")
}

func TestOwnershipTransferLeavesFormerOwner(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE former_owner;
CREATE ROLE next_owner;
ALTER DATABASE `+db.Name+` OWNER TO former_owner;
ALTER SCHEMA public OWNER TO former_owner;
CREATE TABLE docs (id int, obsolete int GENERATED BY DEFAULT AS IDENTITY);
CREATE POLICY readers ON docs TO former_owner;
GRANT SELECT (id, obsolete) ON docs TO former_owner;
ALTER DEFAULT PRIVILEGES FOR ROLE next_owner GRANT SELECT ON TABLES TO former_owner;`)
	writeFile(t, "pgschema.toml", `[schema]
owner = "next_owner"
[database]
owner = "next_owner"
default_privileges = ["next_owner"]`)
	writeFile(t, "schema.sql", "CREATE TABLE docs (id int);")
	saved := reload(t, db.plan(t, "public"))
	require.NotContains(t, sqlOf(saved), "DROP ROLE")
	db.apply(t, "public", saved)
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname='former_owner'"))
	db.requireNoChanges(t, "public")
}
