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
	check := func(blocker string) {
		t.Helper()
		err := db.tryApply("public", saved)
		require.ErrorContains(t, err, `cannot drop role "retire.me"`)
		require.ErrorContains(t, err, blocker)
		require.ErrorContains(t, err, "Nothing was applied")
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname='search_by_label'"))
	}
	execOther(`CREATE TABLE other_data(id int); ALTER TABLE other_data OWNER TO "retire.me"`)
	check(`database "Other.DB"`)
	execOther(`DROP TABLE other_data; GRANT CONNECT ON DATABASE "Other.DB" TO "retire.me"`)
	check(`database "Other.DB"`)
	execOther(`REVOKE CONNECT ON DATABASE "Other.DB" FROM "retire.me"; ALTER DATABASE "Other.DB" OWNER TO "retire.me"`)
	check(`database "Other.DB"`)
	execOther(`ALTER DATABASE "Other.DB" OWNER TO ` + db.User)
	db.Exec(t, `CREATE SCHEMA "Other.Schema" AUTHORIZATION "retire.me"`)
	check(`Other.Schema`)
	db.Exec(t, `ALTER SCHEMA "Other.Schema" OWNER TO `+db.User+`;
		CREATE TABLE "Other.Schema".documents(id int);
		GRANT SELECT ON "Other.Schema".documents TO "retire.me"`)
	check(`documents`)
	db.Exec(t, `DROP SCHEMA "Other.Schema" CASCADE`)
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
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

func TestDropRoleWithOwnedTable(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE local_retired;
CREATE TABLE documents(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, label text);
ALTER TABLE documents OWNER TO local_retired;`)
	const config = `[cluster.roles.local_retired]
state = "absent"
`
	writeFile(t, "pgschema.toml", config)
	writeFile(t, "schema.sql", `CREATE TABLE documents(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, label text);
CREATE INDEX search_by_label ON documents (label);`)
	saved := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(saved), "CREATE INDEX CONCURRENTLY")
	require.ErrorContains(t, db.tryApply("public", saved), "cannot drop role local_retired")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname='search_by_label'"))

	// Handing off the table releases the role's ownership of its sequence too.
	writeFile(t, "pgschema.toml", config+"[schema]\nowner = \""+db.User+"\"")
	db.apply(t, "public", reload(t, db.plan(t, "public")))
	db.requireNoChanges(t, "public")
}

func TestDropRoleAfterLocalRepairs(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE retire_local;
CREATE ROLE next_owner;
ALTER DATABASE `+db.Name+` OWNER TO retire_local;
ALTER SCHEMA public OWNER TO retire_local;
CREATE TABLE docs (id int, obsolete int GENERATED BY DEFAULT AS IDENTITY);
CREATE POLICY readers ON docs TO retire_local;
GRANT SELECT (id, obsolete) ON docs TO retire_local;
ALTER DEFAULT PRIVILEGES FOR ROLE next_owner GRANT SELECT ON TABLES TO retire_local;`)
	writeFile(t, "pgschema.toml", `[cluster.roles.retire_local]
state = "absent"
[schema]
owner = "next_owner"
[database]
owner = "next_owner"
default_privileges = ["next_owner"]`)
	writeFile(t, "schema.sql", "CREATE TABLE docs (id int);")
	saved := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(saved), "DROP ROLE retire_local")
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
}
