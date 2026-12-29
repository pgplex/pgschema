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
	table := "ALTER TABLE documents OWNER TO app_owner;"
	grants := "GRANT INSERT, SELECT ON TABLE documents TO app_runtime;"
	apply("CREATE ROLE app_owner;", "CREATE ROLE app_runtime;", membership, database, defaults, schema, table, grants)

	for _, drift := range []struct{ change, repair string }{
		{"ALTER ROLE app_runtime LOGIN", "ALTER ROLE app_runtime WITH NOLOGIN;"},
		{"REVOKE app_runtime FROM app_login", membership},
		{"GRANT app_runtime TO app_login WITH ADMIN OPTION", repairAdmin},
		{"ALTER DATABASE " + db.Name + " OWNER TO provider_admin", database},
		{"ALTER SCHEMA public OWNER TO provider_admin", schema},
		{"ALTER TABLE documents OWNER TO provider_admin", table},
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

// An unrelated grant cannot confer SET on the intended owner. Without the
// check, ADD VALUE commits the new role and enum label before the transfer fails.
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
ALTER SCHEMA public OWNER TO app_owner;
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
	require.Contains(t, sqlOf(saved), "ALTER TABLE documents OWNER TO app_owner;")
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

// An external administrator of a managed role can also be its grantor.
// Keep the administrator while reconciling ordinary members.
func TestClusterRoles_ExternalAdministrator(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE ext_runtime;
CREATE ROLE "provider.admin";
CREATE ROLE ext_login;
CREATE ROLE ext_old;
GRANT ext_runtime TO "provider.admin" WITH ADMIN OPTION;
GRANT ext_runtime TO ext_old;`)
	writeFile(t, "pgschema.toml", `[cluster.roles.ext_runtime]
members = ["ext_login"]`)
	writeFile(t, "schema.sql", "")
	saved := reload(t, db.plan(t, "public"))
	require.NotContains(t, sqlOf(saved), "provider.admin")
	require.Contains(t, sqlOf(saved), "REVOKE ext_runtime FROM ext_old")

	// An older saved plan can have the same fingerprint and still revoke
	// the administrator. Reject it even when applying as a superuser.
	old := reload(t, saved)
	for _, group := range old.Groups {
		for i, step := range group.Steps {
			if step.Path == "ext_runtime.ext_old" {
				group.Steps[i].Path = `ext_runtime."provider.admin"`
				group.Steps[i].SQL = strings.Replace(step.SQL, "ext_old", `"provider.admin"`, 1)
			}
		}
	}
	require.ErrorContains(t, db.tryApply("public", old), "protected administrator")
	old.SourceFingerprint = nil
	require.ErrorContains(t, db.tryApply("public", old), "protected administrator")
	db.apply(t, "public", saved)
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
		WHERE roleid='ext_runtime'::regrole AND member='"provider.admin"'::regrole AND admin_option`))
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
