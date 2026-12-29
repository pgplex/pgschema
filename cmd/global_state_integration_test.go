package cmd

import (
	"strings"
	"testing"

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
	writeFile(t, "pgschema.toml", `[cluster.roles.app_owner]
[cluster.roles.app_runtime]
members = ["app_login"]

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

	membership := "GRANT app_runtime TO app_login;"
	database := "ALTER DATABASE " + db.Name + " OWNER TO app_owner;"
	defaults := "ALTER DEFAULT PRIVILEGES FOR ROLE app_owner REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;"
	schema := "ALTER SCHEMA public OWNER TO app_owner;"
	table := "ALTER TABLE documents OWNER TO app_owner;"
	grants := "GRANT INSERT, SELECT ON TABLE documents TO app_runtime;"
	apply("CREATE ROLE app_owner;", "CREATE ROLE app_runtime;", membership, database, defaults, schema, table, grants)

	for _, drift := range []struct{ change, repair string }{
		{"ALTER ROLE app_runtime LOGIN", "ALTER ROLE app_runtime WITH NOLOGIN;"},
		{"REVOKE app_runtime FROM app_login", membership},
		{"ALTER DATABASE " + db.Name + " OWNER TO provider_admin", database},
		{"ALTER SCHEMA public OWNER TO provider_admin", schema},
		{"ALTER TABLE documents OWNER TO provider_admin", table},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE app_owner GRANT EXECUTE ON FUNCTIONS TO PUBLIC", defaults},
		{"REVOKE INSERT, SELECT ON TABLE documents FROM app_runtime", grants},
	} {
		db.Exec(t, drift.change)
		apply(drift.repair)
	}

	// Names alone describe membership. Keep the options of a usable grant.
	db.Exec(t, "GRANT app_runtime TO app_login WITH ADMIN OPTION")
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if version >= 16 {
		db.Exec(t, "GRANT app_runtime TO app_login WITH SET FALSE")
	}
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members a
		JOIN pg_roles r ON r.oid = a.roleid JOIN pg_roles m ON m.oid = a.member
		WHERE r.rolname = 'provider_admin' AND m.rolname = 'app_login'
		  AND r.rolcanlogin AND m.rolcanlogin AND a.admin_option`))
}

func TestRoleAuthorityBeforeConcurrentIndex(t *testing.T) {
	for _, tt := range []struct{ name, config, statement, want string }{
		{"drop", "[cluster.roles.to_retire]\nstate = \"absent\"", "DROP ROLE to_retire", "CREATEROLE"},
		{"revoke", "[cluster.roles.to_retire]", "REVOKE to_retire FROM old_member", "ADMIN OPTION"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newTargetDB(t)
			db.Exec(t, `CREATE ROLE to_retire;
CREATE ROLE old_member;
GRANT to_retire TO old_member;
CREATE ROLE limited_deploy LOGIN PASSWORD 'pw';
GRANT CREATE ON SCHEMA public TO limited_deploy;
CREATE TABLE documents(id bigint PRIMARY KEY, label text);
ALTER TABLE documents OWNER TO limited_deploy;`)
			writeFile(t, "pgschema.toml", tt.config)
			writeFile(t, "schema.sql", `CREATE TABLE documents(id bigint PRIMARY KEY, label text);
CREATE INDEX search_by_label ON documents (label);`)
			saved := reload(t, db.plan(t, "public"))
			require.Greater(t, len(saved.Groups), 1)
			sql := sqlOf(saved)
			require.Contains(t, sql, "CREATE INDEX CONCURRENTLY")
			require.Greater(t, strings.Index(sql, tt.statement), strings.Index(sql, "CREATE INDEX CONCURRENTLY"))

			err := db.as("limited_deploy", "pw").tryApply("public", saved)
			require.ErrorContains(t, err, tt.want)
			require.ErrorContains(t, err, "Nothing was applied")
			require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname='search_by_label'"))
			// An authorized user can retry the original saved plan.
			db.apply(t, "public", saved)
			db.requireNoChanges(t, "public")
		})
	}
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

// Dependencies can appear outside the target after planning, without
// invalidating the target fingerprint. Check again even for a superuser.
func TestDropRoleBeforeConcurrentIndex(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE "retire.me"; CREATE TABLE documents(id bigint PRIMARY KEY, label text);`)
	db.Exec(t, `CREATE DATABASE "Other.DB"`)
	other := db.named("Other.DB").Connect(t)
	writeFile(t, "pgschema.toml", `[cluster.roles."retire.me"]
state = "absent"`)
	writeFile(t, "schema.sql", `CREATE TABLE documents(id bigint PRIMARY KEY, label text);
CREATE INDEX search_by_label ON documents (label);`)
	saved := reload(t, db.plan(t, "public"))
	require.Greater(t, len(saved.Groups), 1)
	require.Contains(t, sqlOf(saved), "CREATE INDEX CONCURRENTLY")
	require.Contains(t, sqlOf(saved), `DROP ROLE "retire.me";`)

	execOther := func(sql string) {
		t.Helper()
		_, err := other.Exec(sql)
		require.NoError(t, err)
	}
	check := func() {
		t.Helper()
		err := db.tryApply("public", saved)
		require.ErrorContains(t, err, `cannot drop role "retire.me"`)
		require.ErrorContains(t, err, `database "Other.DB"`)
		require.ErrorContains(t, err, "Nothing was applied")
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname='search_by_label'"))
	}
	execOther(`CREATE TABLE other_data(id int); ALTER TABLE other_data OWNER TO "retire.me"`)
	check()
	execOther(`DROP TABLE other_data; GRANT CONNECT ON DATABASE "Other.DB" TO "retire.me"`)
	check()
	execOther(`REVOKE CONNECT ON DATABASE "Other.DB" FROM "retire.me"; ALTER DATABASE "Other.DB" OWNER TO "retire.me"`)
	check()
	execOther(`ALTER DATABASE "Other.DB" OWNER TO ` + db.User)
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
}
