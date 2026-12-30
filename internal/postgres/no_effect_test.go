package postgres

import (
	"reflect"
	"strings"
	"testing"
)

func TestStripNoEffectStatements(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want []NoEffectStatement
		// kept lists fragments that must survive; gone lists fragments that must not.
		kept []string
		gone []string
	}{
		{
			name: "owner to on each object kind",
			sql: `CREATE TABLE item (id int);
ALTER TABLE public.item OWNER TO eval_other;
ALTER VIEW item_view OWNER TO eval_other;
ALTER MATERIALIZED VIEW item_mv OWNER TO eval_other;
ALTER FUNCTION calculate(integer, text) OWNER TO eval_other;
ALTER SEQUENCE counter OWNER TO CURRENT_USER;
ALTER TYPE mood OWNER TO "Mixed Role";`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER TABLE public.item OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER VIEW item_view OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER MATERIALIZED VIEW item_mv OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER FUNCTION calculate(integer, text) OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER SEQUENCE counter OWNER TO CURRENT_USER`},
				{Kind: NoEffectOwner, SQL: `ALTER TYPE mood OWNER TO "Mixed Role"`},
			},
			kept: []string{"CREATE TABLE item (id int);"},
			gone: []string{"OWNER TO"},
		},
		{
			name: "role statements and membership grants",
			sql: `CREATE ROLE app_owner NOLOGIN;
create user app_login password 'secret';
ALTER GROUP app_team ADD USER app_login;
ALTER ROLE app_login SET search_path TO app;
DROP ROLE IF EXISTS app_legacy;
GRANT app_owner, app_team TO app_login WITH ADMIN OPTION;
REVOKE ADMIN OPTION FOR app_owner FROM app_login;
GRANT "on" TO app_login;`,
			want: []NoEffectStatement{
				{Kind: NoEffectRole, SQL: `CREATE ROLE app_owner NOLOGIN`},
				{Kind: NoEffectRole, SQL: `create user app_login password`},
				{Kind: NoEffectRole, SQL: `ALTER GROUP app_team ADD USER app_login`},
				{Kind: NoEffectRole, SQL: `ALTER ROLE app_login SET search_path TO app`},
				{Kind: NoEffectRole, SQL: `DROP ROLE IF EXISTS app_legacy`},
				{Kind: NoEffectRole, SQL: `GRANT app_owner, app_team TO app_login WITH ADMIN OPTION`},
				{Kind: NoEffectRole, SQL: `REVOKE ADMIN OPTION FOR app_owner FROM app_login`},
				{Kind: NoEffectRole, SQL: `GRANT "on" TO app_login`},
			},
			gone: []string{"app_owner", "app_login", "app_legacy"},
		},
		{
			name: "role metadata and operations on everything a role owns",
			sql: `DROP OWNED BY legacy CASCADE;
REASSIGN OWNED BY legacy, old TO app;
COMMENT ON ROLE legacy IS 'secret';
SECURITY LABEL ON ROLE legacy IS NULL;
SECURITY LABEL FOR 'my provider' ON ROLE legacy IS 'label';
SECURITY LABEL FOR "my provider" ON ROLE legacy IS 'label';
COMMENT ON TABLE app IS 'on role';
SECURITY LABEL FOR x ON TABLE app IS NULL;`,
			want: []NoEffectStatement{
				{Kind: NoEffectRole, SQL: "DROP OWNED BY legacy CASCADE"},
				{Kind: NoEffectRole, SQL: "REASSIGN OWNED BY legacy, old TO app"},
				{Kind: NoEffectRole, SQL: "COMMENT ON ROLE legacy IS"},
				{Kind: NoEffectRole, SQL: "SECURITY LABEL ON ROLE legacy IS NULL"},
				{Kind: NoEffectRole, SQL: "SECURITY LABEL FOR ON ROLE legacy IS"},
				{Kind: NoEffectRole, SQL: `SECURITY LABEL FOR "my provider" ON ROLE legacy IS`},
			},
			gone: []string{"legacy", "secret"},
			kept: []string{"COMMENT ON TABLE", "SECURITY LABEL FOR x ON TABLE"},
		},
		{
			name: "a role named mapping is not a user mapping",
			sql: `CREATE USER mapping;
ALTER USER mapping NOLOGIN;
DROP USER mapping, app_login;
CREATE USER MAPPING IF NOT EXISTS FOR app_login SERVER files;`,
			want: []NoEffectStatement{
				{Kind: NoEffectRole, SQL: `CREATE USER mapping`},
				{Kind: NoEffectRole, SQL: `ALTER USER mapping NOLOGIN`},
				{Kind: NoEffectRole, SQL: `DROP USER mapping, app_login`},
			},
			kept: []string{"CREATE USER MAPPING IF NOT EXISTS FOR app_login SERVER files;"},
		},
		{
			name: "names with letters outside ASCII are one identifier",
			sql: `GRANT léon TO bob;
REVOKE Éon FROM bob;
GRANT SELECT ON item TO léon;`,
			want: []NoEffectStatement{
				{Kind: NoEffectRole, SQL: `GRANT léon TO bob`},
				{Kind: NoEffectRole, SQL: `REVOKE Éon FROM bob`},
			},
			kept: []string{"GRANT SELECT ON item TO léon;"},
		},
		{
			name: "a nested block comment ends at its own end",
			sql: `/* outer /* inner */ still outer */ DROP ROLE retired;
/* outer /* inner */ ALTER TABLE item OWNER TO nobody; */
CREATE TABLE item (id int);`,
			want: []NoEffectStatement{{Kind: NoEffectRole, SQL: `DROP ROLE retired`}},
			kept: []string{"/* outer /* inner */ still outer */", "ALTER TABLE item OWNER TO nobody; */", "CREATE TABLE item (id int);"},
			gone: []string{"DROP ROLE"},
		},
		{
			name: "object grants and user mappings are not role statements",
			sql: `GRANT SELECT ON item TO app_login;
GRANT SELECT (id, note), UPDATE (note) ON TABLE item TO app_login;
REVOKE ALL ON SEQUENCE counter FROM PUBLIC;
CREATE USER MAPPING FOR app_login SERVER files;
ALTER USER MAPPING FOR app_login SERVER files OPTIONS (SET password 'x');
DROP USER MAPPING IF EXISTS FOR app_login SERVER files;
CREATE TABLE "role" ("user" text);`,
			kept: []string{
				"GRANT SELECT ON item TO app_login;",
				"GRANT SELECT (id, note), UPDATE (note) ON TABLE item TO app_login;",
				"REVOKE ALL ON SEQUENCE counter FROM PUBLIC;",
				"CREATE USER MAPPING FOR app_login SERVER files;",
				"ALTER USER MAPPING FOR app_login SERVER files OPTIONS (SET password 'x');",
				"DROP USER MAPPING IF EXISTS FOR app_login SERVER files;",
				`CREATE TABLE "role" ("user" text);`,
			},
		},
		{
			name: "global default privileges, schema-scoped form is kept",
			sql: `ALTER DEFAULT PRIVILEGES FOR ROLE eval_owner
  GRANT SELECT ON TABLES TO eval_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE eval_owner IN SCHEMA public GRANT SELECT ON TABLES TO eval_reader;
alter default privileges revoke execute on functions from public;`,
			want: []NoEffectStatement{
				{Kind: NoEffectGlobalDefaultPrivileges, SQL: `ALTER DEFAULT PRIVILEGES FOR ROLE eval_owner GRANT SELECT ON TABLES TO eval_reader`,
					RawSQL: "ALTER DEFAULT PRIVILEGES FOR ROLE eval_owner\n  GRANT SELECT ON TABLES TO eval_reader"},
				{Kind: NoEffectGlobalDefaultPrivileges, SQL: `alter default privileges revoke execute on functions from public`,
					RawSQL: "\nalter default privileges revoke execute on functions from public"},
			},
			kept: []string{"IN SCHEMA public GRANT SELECT ON TABLES TO eval_reader;"},
			gone: []string{"eval_owner\n", "revoke execute"},
		},
		{
			name: "identifiers named owner are not the OWNER TO action",
			sql: `ALTER TABLE item RENAME COLUMN owner TO proprietor;
ALTER TABLE item RENAME owner TO proprietor;
ALTER TABLE item RENAME CONSTRAINT owner TO item_owner;
ALTER TYPE pair RENAME ATTRIBUTE owner TO proprietor;
ALTER TABLE "owner" ADD COLUMN "to" int;
ALTER SEQUENCE counter OWNED BY item.id;`,
			want: nil,
			kept: []string{"RENAME COLUMN owner", "RENAME owner", "RENAME CONSTRAINT owner", "RENAME ATTRIBUTE owner", "OWNED BY item.id"},
		},
		{
			name: "table named owner still reports its OWNER TO",
			sql:  `ALTER TABLE owner OWNER TO eval_other;`,
			want: []NoEffectStatement{{Kind: NoEffectOwner, SQL: `ALTER TABLE owner OWNER TO eval_other`}},
			gone: []string{"eval_other"},
		},
		{
			name: "owner to among other actions: only that action is dropped",
			sql: `ALTER TABLE item OWNER TO eval_other, ADD COLUMN note text;
ALTER TABLE item ADD COLUMN a int, OWNER TO eval_other;
ALTER TABLE item ADD COLUMN b numeric(10, 2), OWNER TO eval_other, ADD COLUMN c int;`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER TABLE item OWNER TO eval_other, ADD COLUMN note text`, Partial: true},
				{Kind: NoEffectOwner, SQL: `ALTER TABLE item ADD COLUMN a int, OWNER TO eval_other`, Partial: true},
				{Kind: NoEffectOwner, SQL: `ALTER TABLE item ADD COLUMN b numeric(10, 2), OWNER TO eval_other, ADD COLUMN c int`, Partial: true},
			},
			kept: []string{"ADD COLUMN note text;", "ADD COLUMN a int", "ADD COLUMN b numeric(10, 2),", "ADD COLUMN c int;"},
			gone: []string{"eval_other", "int,  "},
		},
		{
			name: "index owner and two-word kinds",
			sql: `ALTER INDEX item_idx OWNER TO eval_other;
ALTER FOREIGN TABLE remote_item OWNER TO eval_other;
ALTER MATERIALIZED VIEW mv OWNER TO eval_other;`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER INDEX item_idx OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER FOREIGN TABLE remote_item OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER MATERIALIZED VIEW mv OWNER TO eval_other`},
			},
			gone: []string{"eval_other"},
		},
		{
			// Ownership is not managed for any kind of object. Several of
			// these live outside the temporary schema, so the statement would
			// change a real object of the plan database.
			name: "OWNER TO on every other kind of object",
			sql: `ALTER LANGUAGE plpgsql OWNER TO eval_other;
ALTER PROCEDURAL LANGUAGE plpgsql OWNER TO eval_other;
ALTER FOREIGN DATA WRAPPER fdw OWNER TO eval_other;
ALTER SERVER remote OWNER TO eval_other;
ALTER EVENT TRIGGER audit OWNER TO eval_other;
ALTER PUBLICATION pub OWNER TO eval_other;
ALTER SUBSCRIPTION sub OWNER TO eval_other;
ALTER LARGE OBJECT 16400 OWNER TO eval_other;
ALTER STATISTICS item_stats OWNER TO eval_other;
ALTER COLLATION german OWNER TO eval_other;
ALTER CONVERSION conv OWNER TO eval_other;
ALTER OPERATOR === (integer, integer) OWNER TO eval_other;
ALTER OPERATOR CLASS ops USING btree OWNER TO eval_other;
ALTER OPERATOR FAMILY fam USING btree OWNER TO eval_other;
ALTER TEXT SEARCH CONFIGURATION english2 OWNER TO eval_other;
alter text search dictionary dict owner to SESSION_USER;`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER LANGUAGE plpgsql OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER PROCEDURAL LANGUAGE plpgsql OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER FOREIGN DATA WRAPPER fdw OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER SERVER remote OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER EVENT TRIGGER audit OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER PUBLICATION pub OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER SUBSCRIPTION sub OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER LARGE OBJECT 16400 OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER STATISTICS item_stats OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER COLLATION german OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER CONVERSION conv OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER OPERATOR === (integer, integer) OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER OPERATOR CLASS ops USING btree OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER OPERATOR FAMILY fam USING btree OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER TEXT SEARCH CONFIGURATION english2 OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `alter text search dictionary dict owner to SESSION_USER`},
			},
			gone: []string{"eval_other", "SESSION_USER", "plpgsql"},
		},
		{
			name: "other statements that name owner are kept",
			sql: `ALTER PUBLICATION owner RENAME TO pub;
ALTER SERVER remote RENAME TO owner;
ALTER TRIGGER owner ON item RENAME TO item_owner;
ALTER POLICY item_policy ON item TO owner;
ALTER RULE owner ON item RENAME TO item_rule;
ALTER STATISTICS owner SET STATISTICS 100;
ALTER FUNCTION calculate(owner text, "to" text) STRICT;
ALTER FUNCTION calculate() SET app.owner TO on;
ALTER PROCEDURE refresh() SET app.owner TO DEFAULT;
ALTER USER MAPPING FOR owner SERVER remote OPTIONS (SET password 'x');`,
			want: nil,
			kept: []string{
				"ALTER PUBLICATION owner RENAME TO pub;",
				"ALTER SERVER remote RENAME TO owner;",
				"ALTER TRIGGER owner ON item RENAME TO item_owner;",
				"ALTER POLICY item_policy ON item TO owner;",
				"ALTER RULE owner ON item RENAME TO item_rule;",
				"ALTER STATISTICS owner SET STATISTICS 100;",
				`ALTER FUNCTION calculate(owner text, "to" text) STRICT;`,
				"ALTER FUNCTION calculate() SET app.owner TO on;",
				"ALTER PROCEDURE refresh() SET app.owner TO DEFAULT;",
				"ALTER USER MAPPING FOR owner SERVER remote OPTIONS (SET password 'x');",
			},
		},
		{
			name: "E-string with a backslash-escaped quote stays one literal",
			sql:  `COMMENT ON TABLE item IS E'prefix \'; ALTER TABLE victim OWNER TO app_owner; suffix';`,
			want: nil,
			kept: []string{`E'prefix \'; ALTER TABLE victim OWNER TO app_owner; suffix'`},
		},
		{
			name: "trailing comment before the terminator",
			sql:  "ALTER TABLE item OWNER TO eval_other /* later */ ;\nCREATE TABLE t (id int);",
			want: []NoEffectStatement{{Kind: NoEffectOwner, SQL: `ALTER TABLE item OWNER TO eval_other`}},
			kept: []string{"CREATE TABLE t (id int);"},
			gone: []string{"eval_other", ";\nCREATE"},
		},
		{
			name: "literals, comments and dollar-quoted bodies are not scanned",
			sql: `-- ALTER TABLE item OWNER TO commented;
/* ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO commented; */
COMMENT ON TABLE item IS 'run ALTER TABLE item OWNER TO literal; later';
DO $$ BEGIN
  ALTER TABLE item OWNER TO in_body;
END $$;`,
			want: nil,
			kept: []string{"OWNER TO commented", "OWNER TO literal", "OWNER TO in_body"},
		},
		{
			name: "comment inside the statement and a leading comment",
			sql: `-- hand ownership to the app role
ALTER TABLE item /* why */ OWNER TO eval_other;
CREATE INDEX idx ON item (id);`,
			want: []NoEffectStatement{{Kind: NoEffectOwner, SQL: `ALTER TABLE item OWNER TO eval_other`}},
			kept: []string{"-- hand ownership to the app role", "CREATE INDEX idx ON item (id);"},
			gone: []string{"eval_other"},
		},
		{
			// Both name their object, so on an external plan database they would
			// change a real schema's or database's owner.
			name: "schema and database owner",
			sql: `ALTER SCHEMA app OWNER TO eval_other;
ALTER DATABASE app OWNER TO eval_other;
alter schema "App Schema" owner to CURRENT_USER;
ALTER DATABASE owner OWNER TO "Eval Other";`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER SCHEMA app OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `ALTER DATABASE app OWNER TO eval_other`},
				{Kind: NoEffectOwner, SQL: `alter schema "App Schema" owner to CURRENT_USER`},
				{Kind: NoEffectOwner, SQL: `ALTER DATABASE owner OWNER TO "Eval Other"`},
			},
			gone: []string{"OWNER TO", "owner to", "eval_other", "Eval Other"},
		},
		{
			// Each names a schema itself, so it reaches past the temporary one.
			name: "schema privileges, comments and renames",
			sql: `GRANT USAGE ON SCHEMA public TO app_runtime;
REVOKE ALL ON SCHEMA public, "App Schema" FROM PUBLIC CASCADE;
grant create, usage on schema app to app_owner with grant option;
COMMENT ON SCHEMA public IS 'the app';
SECURITY LABEL FOR selinux ON SCHEMA app IS 'secret';
ALTER SCHEMA app RENAME TO owner;`,
			want: []NoEffectStatement{
				{Kind: NoEffectSchema, SQL: `GRANT USAGE ON SCHEMA public TO app_runtime`},
				{Kind: NoEffectSchema, SQL: `REVOKE ALL ON SCHEMA public, "App Schema" FROM PUBLIC CASCADE`},
				{Kind: NoEffectSchema, SQL: `grant create, usage on schema app to app_owner with grant option`},
				{Kind: NoEffectSchema, SQL: `COMMENT ON SCHEMA public IS`},
				{Kind: NoEffectSchema, SQL: `SECURITY LABEL FOR selinux ON SCHEMA app IS`},
				{Kind: NoEffectSchema, SQL: `ALTER SCHEMA app RENAME TO owner`},
			},
			gone: []string{"app_runtime", "App Schema", "app_owner", "the app", "selinux", "RENAME"},
		},
		{
			// Each names a database, on an external plan database a real one.
			name: "database privileges, comments and settings",
			sql: `GRANT CONNECT, TEMPORARY ON DATABASE app TO app_runtime;
REVOKE ALL ON DATABASE app FROM PUBLIC;
COMMENT ON DATABASE app IS 'the app';
ALTER DATABASE app SET search_path TO owner, public;
ALTER DATABASE app SET app.owner TO alice;
ALTER DATABASE app RESET ALL;
ALTER DATABASE app WITH CONNECTION LIMIT 10;
ALTER DATABASE app RENAME TO owner;`,
			want: []NoEffectStatement{
				{Kind: NoEffectDatabase, SQL: `GRANT CONNECT, TEMPORARY ON DATABASE app TO app_runtime`},
				{Kind: NoEffectDatabase, SQL: `REVOKE ALL ON DATABASE app FROM PUBLIC`},
				{Kind: NoEffectDatabase, SQL: `COMMENT ON DATABASE app IS`},
				{Kind: NoEffectDatabase, SQL: `ALTER DATABASE app SET search_path TO owner, public`},
				{Kind: NoEffectDatabase, SQL: `ALTER DATABASE app SET app.owner TO alice`},
				{Kind: NoEffectDatabase, SQL: `ALTER DATABASE app RESET ALL`},
				{Kind: NoEffectDatabase, SQL: `ALTER DATABASE app WITH CONNECTION LIMIT 10`},
				{Kind: NoEffectDatabase, SQL: `ALTER DATABASE app RENAME TO owner`},
			},
			gone: []string{"app_runtime", "the app", "search_path", "alice", "RESET", "LIMIT", "RENAME"},
		},
		{
			// pgschema compares no privileges on these, and each names an
			// object of the plan database or of its whole cluster.
			name: "grants on objects outside the schema",
			sql: `GRANT SET, ALTER SYSTEM ON PARAMETER work_mem, app.flag TO app_runtime;
REVOKE CREATE ON TABLESPACE pg_default FROM app_runtime;
REVOKE USAGE ON LANGUAGE plpgsql FROM PUBLIC;
GRANT USAGE ON FOREIGN DATA WRAPPER files_fdw TO app_runtime;
grant usage on foreign server files to app_runtime with grant option;
GRANT SELECT, UPDATE ON LARGE OBJECT 16401, 16402 TO app_runtime;`,
			want: []NoEffectStatement{
				{Kind: NoEffectPrivilege, SQL: `GRANT SET, ALTER SYSTEM ON PARAMETER work_mem, app.flag TO app_runtime`},
				{Kind: NoEffectPrivilege, SQL: `REVOKE CREATE ON TABLESPACE pg_default FROM app_runtime`},
				{Kind: NoEffectPrivilege, SQL: `REVOKE USAGE ON LANGUAGE plpgsql FROM PUBLIC`},
				{Kind: NoEffectPrivilege, SQL: `GRANT USAGE ON FOREIGN DATA WRAPPER files_fdw TO app_runtime`},
				{Kind: NoEffectPrivilege, SQL: `grant usage on foreign server files to app_runtime with grant option`},
				{Kind: NoEffectPrivilege, SQL: `GRANT SELECT, UPDATE ON LARGE OBJECT 16401, 16402 TO app_runtime`},
			},
			gone: []string{"app_runtime", "PUBLIC", "work_mem", "pg_default", "plpgsql", "files", "16401"},
		},
		{
			// The words are unreserved, so each can name a table or a schema.
			// Other statements on these objects are not grants.
			name: "objects named like an unmanaged grant target are kept",
			sql: `GRANT SELECT ON language TO app_runtime;
GRANT SELECT ON parameter, tablespace TO app_runtime;
REVOKE SELECT ON large.item FROM app_runtime;
GRANT SELECT ON TABLE parameter TO app_runtime;
GRANT SELECT ON "language" TO app_runtime;
GRANT USAGE ON TYPE language TO app_runtime;
COMMENT ON LANGUAGE plpgsql IS 'procedural';
CREATE SERVER files FOREIGN DATA WRAPPER file_fdw;`,
			want: nil,
			kept: []string{
				"GRANT SELECT ON language TO app_runtime;",
				"GRANT SELECT ON parameter, tablespace TO app_runtime;",
				"REVOKE SELECT ON large.item FROM app_runtime;",
				"GRANT SELECT ON TABLE parameter TO app_runtime;",
				`GRANT SELECT ON "language" TO app_runtime;`,
				"GRANT USAGE ON TYPE language TO app_runtime;",
				"COMMENT ON LANGUAGE plpgsql IS 'procedural';",
				"CREATE SERVER files FOREIGN DATA WRAPPER file_fdw;",
			},
		},
		{
			// A schema file is only loaded into the plan database, so a role
			// switch in it never reaches the target.
			name: "role switches",
			sql: `SET ROLE app_owner;
set session role "App Owner";
SET LOCAL ROLE app_owner;
SET ROLE 'app_owner';
SET ROLE NONE;
SET role = app_owner;
SET role TO app_owner;
SET SESSION AUTHORIZATION app_owner;
SET LOCAL SESSION AUTHORIZATION DEFAULT;
SET session_authorization = app_owner;
RESET ROLE;
reset session authorization;
RESET session_authorization;
SET "role" = app_owner;
SET SESSION "ROLE" TO app_owner;
SET LOCAL "session_authorization" = app_owner;
RESET "role";
RESET "Session_Authorization";
CREATE TABLE item (id int);`,
			want: []NoEffectStatement{
				{Kind: NoEffectSetRole, SQL: `SET ROLE app_owner`},
				{Kind: NoEffectSetRole, SQL: `set session role "App Owner"`},
				{Kind: NoEffectSetRole, SQL: `SET LOCAL ROLE app_owner`},
				{Kind: NoEffectSetRole, SQL: `SET ROLE`},
				{Kind: NoEffectSetRole, SQL: `SET ROLE NONE`},
				{Kind: NoEffectSetRole, SQL: `SET role = app_owner`},
				{Kind: NoEffectSetRole, SQL: `SET role TO app_owner`},
				{Kind: NoEffectSetRole, SQL: `SET SESSION AUTHORIZATION app_owner`},
				{Kind: NoEffectSetRole, SQL: `SET LOCAL SESSION AUTHORIZATION DEFAULT`},
				{Kind: NoEffectSetRole, SQL: `SET session_authorization = app_owner`},
				{Kind: NoEffectSetRole, SQL: `RESET ROLE`},
				{Kind: NoEffectSetRole, SQL: `reset session authorization`},
				{Kind: NoEffectSetRole, SQL: `RESET session_authorization`},
				{Kind: NoEffectSetRole, SQL: `SET "role" = app_owner`},
				{Kind: NoEffectSetRole, SQL: `SET SESSION "ROLE" TO app_owner`},
				{Kind: NoEffectSetRole, SQL: `SET LOCAL "session_authorization" = app_owner`},
				{Kind: NoEffectSetRole, SQL: `RESET "role"`},
				{Kind: NoEffectSetRole, SQL: `RESET "Session_Authorization"`},
			},
			kept: []string{"CREATE TABLE item (id int);"},
			gone: []string{"app_owner", "App Owner", "ROLE", "AUTHORIZATION", "session"},
		},
		{
			// Only a statement that switches the session's role is skipped.
			name: "other settings and role settings of a routine are kept",
			sql: `SET search_path = app, public;
SET SESSION search_path TO app;
SET LOCAL lock_timeout = '5s';
SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL READ COMMITTED;
RESET search_path;
RESET ALL;
SET role.audit = 'on';
SET "role".audit = 'on';
SET "roles" = 'x';
CREATE TABLE role (session text, "authorization" text);
CREATE FUNCTION as_owner() RETURNS integer LANGUAGE sql SET role = app_owner AS $$ SELECT 1 $$;
ALTER FUNCTION as_owner() SET role TO app_owner;
CREATE FUNCTION switch() RETURNS void LANGUAGE plpgsql AS $$ BEGIN SET ROLE app_owner; RESET ROLE; END $$;`,
			kept: []string{
				"SET search_path = app, public;", "SET SESSION search_path TO app;", "SET LOCAL lock_timeout = '5s';",
				"SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL READ COMMITTED;", "RESET search_path;", "RESET ALL;", "SET role.audit = 'on';", `SET "role".audit = 'on';`, `SET "roles" = 'x';`,
				`CREATE TABLE role (session text, "authorization" text);`, "SET role = app_owner AS", "ALTER FUNCTION as_owner() SET role TO app_owner;",
				"BEGIN SET ROLE app_owner; RESET ROLE; END",
			},
		},
		{
			// A tablespace belongs to the plan database's whole cluster.
			name: "tablespace statements",
			sql: `CREATE TABLESPACE fast LOCATION '/mnt/fast';
ALTER TABLESPACE fast OWNER TO eval_other;
ALTER TABLESPACE fast RENAME TO quick;
alter tablespace quick set (random_page_cost = 1.1);
COMMENT ON TABLESPACE quick IS 'ssd';
SECURITY LABEL ON TABLESPACE quick IS 'secret';
DROP TABLESPACE IF EXISTS quick;`,
			want: []NoEffectStatement{
				{Kind: NoEffectTablespace, SQL: `CREATE TABLESPACE fast LOCATION`},
				{Kind: NoEffectTablespace, SQL: `ALTER TABLESPACE fast OWNER TO eval_other`},
				{Kind: NoEffectTablespace, SQL: `ALTER TABLESPACE fast RENAME TO quick`},
				{Kind: NoEffectTablespace, SQL: `alter tablespace quick set (random_page_cost = 1.1)`},
				{Kind: NoEffectTablespace, SQL: `COMMENT ON TABLESPACE quick IS`},
				{Kind: NoEffectTablespace, SQL: `SECURITY LABEL ON TABLESPACE quick IS`},
				{Kind: NoEffectTablespace, SQL: `DROP TABLESPACE IF EXISTS quick`},
			},
			gone: []string{"fast", "quick", "eval_other", "ssd"},
		},
		{
			// Where an object is stored is part of the object.
			name: "objects that use or are named tablespace are kept",
			sql: `CREATE TABLE item (id int) TABLESPACE fast;
ALTER TABLE item SET TABLESPACE fast;
ALTER INDEX item_idx SET TABLESPACE fast;
CREATE TABLE tablespace (id int);
ALTER TABLE tablespace ADD COLUMN note text;
COMMENT ON TABLE tablespace IS 'a table';
DROP TABLE tablespace;`,
			want: nil,
			kept: []string{
				"CREATE TABLE item (id int) TABLESPACE fast;",
				"ALTER TABLE item SET TABLESPACE fast;",
				"ALTER INDEX item_idx SET TABLESPACE fast;",
				"CREATE TABLE tablespace (id int);",
				"ALTER TABLE tablespace ADD COLUMN note text;",
				"COMMENT ON TABLE tablespace IS 'a table';",
				"DROP TABLE tablespace;",
			},
		},
		{
			// schema and database are unreserved, so a table or a schema can
			// have either name. Objects inside a schema are schema-level state.
			name: "objects named schema or database are kept",
			sql: `GRANT SELECT ON schema TO app_runtime;
GRANT SELECT ON database, item TO app_runtime;
REVOKE SELECT ON schema.item FROM app_runtime;
GRANT SELECT ON TABLE database TO app_runtime;
GRANT SELECT ON "schema" TO app_runtime;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO app_runtime;
COMMENT ON TABLE schema IS 'a table';
COMMENT ON COLUMN database.id IS 'a column';
ALTER TABLE database SET (fillfactor = 70);
CREATE SCHEMA other;`,
			want: nil,
			kept: []string{
				"GRANT SELECT ON schema TO app_runtime;",
				"GRANT SELECT ON database, item TO app_runtime;",
				"REVOKE SELECT ON schema.item FROM app_runtime;",
				"GRANT SELECT ON TABLE database TO app_runtime;",
				`GRANT SELECT ON "schema" TO app_runtime;`,
				"GRANT SELECT ON ALL TABLES IN SCHEMA public TO app_runtime;",
				"COMMENT ON TABLE schema IS 'a table';",
				"COMMENT ON COLUMN database.id IS 'a column';",
				"ALTER TABLE database SET (fillfactor = 70);",
				"CREATE SCHEMA other;",
			},
		},
		{
			// rename and attribute are unreserved, so they are valid unquoted
			// names; for an object kind they introduce a name instead.
			name: "schema or database named like a rename keyword",
			sql: `ALTER DATABASE rename OWNER TO next_owner;
ALTER SCHEMA attribute OWNER TO next_owner;`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER DATABASE rename OWNER TO next_owner`},
				{Kind: NoEffectOwner, SQL: `ALTER SCHEMA attribute OWNER TO next_owner`},
			},
			gone: []string{"next_owner"},
		},
		{
			// Inside a quoted identifier an apostrophe opens no string and --
			// or /* no comment, so the statements after it are still scanned.
			name: "string and comment openers inside a quoted identifier",
			sql: `CREATE TABLE "O'Brien" (id int);
ALTER SCHEMA public OWNER TO next_owner;
ALTER SCHEMA "my--schema" OWNER TO next_owner;
ALTER TABLE "a/*b" OWNER TO next_owner;
ALTER DATABASE "it's" OWNER TO next_owner;`,
			want: []NoEffectStatement{
				{Kind: NoEffectOwner, SQL: `ALTER SCHEMA public OWNER TO next_owner`},
				{Kind: NoEffectOwner, SQL: `ALTER SCHEMA "my--schema" OWNER TO next_owner`},
				{Kind: NoEffectOwner, SQL: `ALTER TABLE "a/*b" OWNER TO next_owner`},
				{Kind: NoEffectOwner, SQL: `ALTER DATABASE "it's" OWNER TO next_owner`},
			},
			kept: []string{`CREATE TABLE "O'Brien" (id int);`},
			gone: []string{"next_owner"},
		},
		{
			name: "semicolon inside a quoted identifier does not split",
			sql:  `ALTER TABLE "odd;name" OWNER TO eval_other;`,
			want: []NoEffectStatement{{Kind: NoEffectOwner, SQL: `ALTER TABLE "odd;name" OWNER TO eval_other`}},
			gone: []string{"odd;name"},
		},
		{
			name: "last statement without a terminator",
			sql:  "CREATE TABLE item (id int);\nALTER TABLE item OWNER TO eval_other",
			want: []NoEffectStatement{{Kind: NoEffectOwner, SQL: `ALTER TABLE item OWNER TO eval_other`}},
			gone: []string{"OWNER TO"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := StripNoEffectStatements(tt.sql)
			if !reflect.DeepEqual(found, tt.want) {
				t.Errorf("found = %+v\nwant    %+v", found, tt.want)
			}
			for _, s := range tt.kept {
				if !strings.Contains(got, s) {
					t.Errorf("stripped SQL lost %q:\n%s", s, got)
				}
			}
			for _, s := range tt.gone {
				if strings.Contains(got, s) {
					t.Errorf("stripped SQL still has %q:\n%s", s, got)
				}
			}
			// Removal blanks in place, so PostgreSQL error positions and line
			// numbers still point into the user's file.
			if len(got) != len(tt.sql) || strings.Count(got, "\n") != strings.Count(tt.sql, "\n") {
				t.Errorf("stripped SQL changed shape: len %d -> %d", len(tt.sql), len(got))
			}
		})
	}
}

func TestGrantsToRole(t *testing.T) {
	sql := `
CREATE TABLE item (id integer);
-- GRANT SELECT ON item TO deployer;
GRANT SELECT ON TABLE item TO deployer;
grant select, update (id) on item to reader, Deployer with grant option;
GRANT USAGE ON SEQUENCE item_id_seq TO GROUP deployer GRANTED BY admin;
GRANT EXECUTE ON FUNCTION total(integer) TO CURRENT_USER;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO session_user;
GRANT UPDATE (id), SELECT (id) ON item TO deployer;
GRANT SELECT ON item TO "Deployer";
GRANT SELECT ON item TO reader;
GRANT SELECT ON item TO reader GRANTED BY deployer;
GRANT USAGE ON SCHEMA public TO deployer;
GRANT deployer TO reader;
REVOKE SELECT ON item FROM deployer;
COMMENT ON TABLE item IS 'GRANT SELECT ON item TO deployer';
`
	want := []string{
		"GRANT SELECT ON TABLE item TO deployer",
		"grant select, update (id) on item to reader, Deployer with grant option",
		"GRANT USAGE ON SEQUENCE item_id_seq TO GROUP deployer GRANTED BY admin",
		"GRANT EXECUTE ON FUNCTION total(integer) TO CURRENT_USER",
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO session_user",
	}
	if got := GrantsToRole(sql, "deployer"); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// A name that needs quotes only matches when quoted.
	if got := GrantsToRole(sql, "Deployer"); !reflect.DeepEqual(got[0], `GRANT EXECUTE ON FUNCTION total(integer) TO CURRENT_USER`) || got[2] != `GRANT SELECT ON item TO "Deployer"` || len(got) != 3 {
		t.Errorf("quoted name: got %q", got)
	}
	if got := GrantsToRole(sql, ""); got != nil {
		t.Errorf("no role: got %q", got)
	}
}
