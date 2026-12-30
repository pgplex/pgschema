package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGlobalDefaultPrivileges(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE global_reader; CREATE ROLE global_other")
	const (
		revoke  = "ALTER DEFAULT PRIVILEGES FOR ROLE global_creator REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;"
		grant   = "ALTER DEFAULT PRIVILEGES FOR ROLE global_creator GRANT SELECT ON TABLES TO global_reader;"
		restore = "ALTER DEFAULT PRIVILEGES FOR ROLE global_creator GRANT EXECUTE ON FUNCTIONS TO PUBLIC;"
	)
	writeFile(t, "schema.sql", revoke+"\n"+grant+"\n")
	// Without an explicit list of creators the statements are skipped.
	db.requireNoChanges(t, "public")

	writeFile(t, "pgschema.toml", `
[database]
default_privileges = ["global_creator"]
[cluster.roles.global_creator]
`)
	saved := reload(t, db.plan(t, "public"))
	sql := sqlOf(saved)
	require.Contains(t, sql, "CREATE ROLE global_creator;")
	require.Contains(t, sql, revoke)
	require.Contains(t, sql, grant)
	require.Equal(t, 2, strings.Count(sql, "ALTER DEFAULT PRIVILEGES"))
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'global_creator'"))
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclnamespace = 0"))

	// Changes to an unlisted creator neither invalidate the plan nor get managed.
	db.Exec(t, "ALTER DEFAULT PRIVILEGES FOR ROLE global_other GRANT INSERT ON TABLES TO global_reader")
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")

	// The defaults must take effect outside the managed schema, too.
	db.Exec(t, `
		CREATE SCHEMA global_probe AUTHORIZATION global_creator;
		SET ROLE global_creator;
		CREATE TABLE global_probe.item (id integer);
		CREATE FUNCTION global_probe.f() RETURNS integer LANGUAGE sql AS 'SELECT 1';
		RESET ROLE;
	`)
	require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('global_reader', 'global_probe.item', 'SELECT')::int"))
	require.Zero(t, db.Count(t, "SELECT has_function_privilege('global_reader', 'global_probe.f()', 'EXECUTE')::int"))

	dump, err := db.cli(t, "dump")
	require.NoError(t, err)
	require.Contains(t, dump, revoke)
	require.Contains(t, dump, grant)
	require.NotContains(t, dump, "global_other")
	writeFile(t, "schema.sql", dump)
	db.requireNoChanges(t, "public")
	writeFile(t, "schema.sql", "")
	_, err = db.cli(t, "dump", "--multi-file", "--file", "schema.sql")
	require.NoError(t, err)
	db.requireNoChanges(t, "public")

	// One drift produces one repair. Another change to the same creator's
	// defaults invalidates the saved plan before that repair can run.
	db.Exec(t, restore)
	repair := reload(t, db.plan(t, "public"))
	require.Equal(t, revoke, strings.TrimSpace(sqlOf(repair)))
	db.Exec(t, "ALTER DEFAULT PRIVILEGES FOR ROLE global_creator GRANT INSERT ON TABLES TO global_reader")
	require.ErrorContains(t, db.tryApply("public", repair), "schema fingerprint mismatch")
	fresh := db.plan(t, "public")
	require.Contains(t, sqlOf(fresh), revoke)
	db.apply(t, "public", reload(t, fresh))
	db.requireNoChanges(t, "public")

	// Keeping the creator but removing the SQL restores PostgreSQL's defaults.
	writeFile(t, "schema.sql", "")
	reset := db.plan(t, "public")
	require.Contains(t, sqlOf(reset), restore)
	require.Contains(t, sqlOf(reset), "REVOKE SELECT ON TABLES FROM global_reader;")
	db.apply(t, "public", reset)
	db.requireNoChanges(t, "public")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclrole = 'global_creator'::regrole"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclrole = 'global_other'::regrole AND defaclnamespace = 0"))
}

func TestGlobalDefaultPrivilegesOnCreation(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE global_object_reader")
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
	// Even when the declarations come last in the file, they must apply
	// before CREATE. Replanning must not reopen access to the function.
	writeFile(t, "schema.sql", `
CREATE TABLE g_item (id integer);
CREATE TABLE g_secret (id integer);
REVOKE GRANT OPTION FOR SELECT ON g_item FROM global_object_reader;
REVOKE GRANT OPTION FOR SELECT ON g_secret FROM global_object_reader;
REVOKE SELECT ON g_secret FROM global_object_reader;
CREATE FUNCTION g_open() RETURNS integer LANGUAGE sql AS 'SELECT 1';
GRANT EXECUTE ON FUNCTION g_open() TO PUBLIC;
CREATE FUNCTION g_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT SELECT ON TABLES TO global_object_reader WITH GRANT OPTION;
`)
	saved := reload(t, db.plan(t, "public"))
	require.Contains(t, saved.HumanColored(false), "global default privileges:")
	db.apply(t, "public", saved)
	require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('global_object_reader','g_item','SELECT')::int"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('global_object_reader','g_item','SELECT WITH GRANT OPTION')::int"))
	require.Zero(t, db.Count(t, "SELECT has_function_privilege('global_object_reader','g_fn()','EXECUTE')::int"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('global_object_reader','g_secret','SELECT')::int"))
	require.Equal(t, 1, db.Count(t, "SELECT has_function_privilege('global_object_reader','g_open()','EXECUTE')::int"))
	db.requireNoChanges(t, "public")
	db.Exec(t, "GRANT SELECT ON g_secret TO global_object_reader; REVOKE EXECUTE ON FUNCTION g_open() FROM PUBLIC")
	repair := db.plan(t, "public")
	require.Contains(t, sqlOf(repair), "REVOKE SELECT ON TABLE g_secret")
	require.Contains(t, sqlOf(repair), "GRANT EXECUTE ON FUNCTION g_open() TO PUBLIC")
	db.apply(t, "public", repair)
	db.requireNoChanges(t, "public")
	dump, err := db.cli(t, "dump")
	require.NoError(t, err)
	require.Contains(t, dump, "REVOKE SELECT ON TABLE g_secret FROM global_object_reader;")
	require.Contains(t, dump, "GRANT EXECUTE ON FUNCTION g_open() TO PUBLIC;")
	writeFile(t, "schema.sql", dump)
	db.requireNoChanges(t, "public")
	db.Exec(t, "DROP TABLE g_item, g_secret; DROP FUNCTION g_fn(), g_open()")
	db.apply(t, "public", db.plan(t, "public"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('global_object_reader','g_secret','SELECT')::int"))
	require.Equal(t, 1, db.Count(t, "SELECT has_function_privilege('global_object_reader','g_open()','EXECUTE')::int"))
	db.requireNoChanges(t, "public")
}

func TestGlobalDefaultPrivilegesClasses(t *testing.T) {
	db := newTargetDB(t)
	major, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, `CREATE ROLE "acl.a  b"; CREATE ROLE "acl.target"; CREATE ROLE acl_outside;`)
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["acl.a  b", "acl.a  b"]`)
	const base = `
ALTER DEFAULT PRIVILEGES FOR USER "acl.a  b", acl_outside GRANT ALL ON TABLES TO "acl.target" WITH GRANT OPTION;
ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" REVOKE GRANT OPTION FOR INSERT ON TABLES FROM "acl.target";
ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" GRANT ALL ON SEQUENCES TO "acl.target";
ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" GRANT CREATE ON SCHEMAS TO "acl.target";
ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" REVOKE USAGE ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" REVOKE ALL ON ROUTINES FROM PUBLIC, "acl.a  b";
ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" IN SCHEMA public GRANT UPDATE ON TABLES TO "acl.target";
`
	const large = `ALTER DEFAULT PRIVILEGES FOR ROLE "acl.a  b" GRANT SELECT ON LARGE OBJECTS TO "acl.target";`
	writeFile(t, "schema.sql", base+large)
	file := base
	if major < 18 {
		_, err := db.tryPlan("public")
		require.ErrorContains(t, err, "LARGE OBJECTS")
	} else {
		file += large
	}
	writeFile(t, "schema.sql", file)
	saved := reload(t, db.plan(t, "public"))
	require.NotContains(t, sqlOf(saved), "acl_outside")
	require.Equal(t, major >= 17, strings.Contains(sqlOf(saved), "MAINTAIN"))
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	dump, err := db.cli(t, "dump")
	require.NoError(t, err)
	writeFile(t, "schema.sql", dump)
	db.requireNoChanges(t, "public")

	writeFile(t, "schema.sql", strings.Replace(file, " WITH GRANT OPTION", "", 1))
	downgrade := db.plan(t, "public")
	require.Contains(t, sqlOf(downgrade), "REVOKE GRANT OPTION FOR SELECT ON TABLES")
	db.apply(t, "public", downgrade)
	db.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", "[database]")
	require.Zero(t, strings.Count(sqlOf(db.plan(t, "public")), "ALTER DEFAULT PRIVILEGES"))
}

func TestGlobalDefaultPrivilegesValidation(t *testing.T) {
	db := newTargetDB(t)
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\"validation_creator\"]")
	writeFile(t, "schema.sql", "")
	_, err := db.tryPlan("public")
	require.ErrorContains(t, err, "role validation_creator is a [database] default_privileges creator in pgschema.toml but does not exist on the target database; create it on the target first, or add a [cluster.roles] section for it in pgschema.toml")
	db.Exec(t, `
CREATE ROLE validation_creator;
CREATE ROLE validation_reader;
-- May create the unrelated role below, but cannot act as validation_creator.
CREATE ROLE validation_deploy LOGIN CREATEROLE PASSWORD 'pw';
`)
	writeFile(t, "schema.sql", "ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO validation_reader;")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "explicit FOR ROLE")
	writeFile(t, "schema.sql", "ALTER DEFAULT PRIVILEGES FOR ROLE validation_creator GRANT UPDATE ON TYPES TO validation_reader;")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "invalid default privilege")
	writeFile(t, "schema.sql", "ALTER DEFAULT PRIVILEGES FOR ROLE validation_creator GRANT SELECT ON TABLES TO validation_reader;")
	saved := reload(t, db.plan(t, "public"))
	limited := db.as("validation_deploy", "pw")
	require.ErrorContains(t, limited.tryApply("public", saved), "cannot change database default privileges for validation_creator")
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["validation_creator"]
[cluster.roles.unrelated]
members = ["validation_deploy"]`)
	unrelated := reload(t, db.plan(t, "public"))
	require.ErrorContains(t, limited.tryApply("public", unrelated), "cannot change database default privileges for validation_creator")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'unrelated'"))
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["validation_creator"]`)
	db.Exec(t, "DROP ROLE validation_reader")
	require.ErrorContains(t, db.tryApply("public", saved), "validation_reader, which no longer exists")
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "validation_reader is referenced")
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["validation_creator"]
[ignore]
default_privileges = ["validation_reader"]`)
	db.requireNoChanges(t, "public")
	require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclnamespace = 0"))
}

func TestGlobalDefaultExceptionsAfterRecreation(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE recreation_reader")
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
	for _, typ := range []string{"integer", "bigint"} {
		writeFile(t, "schema.sql", `
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT SELECT ON TABLES TO recreation_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
CREATE VIEW restricted_view AS SELECT 1::`+typ+` AS n;
REVOKE SELECT ON restricted_view FROM recreation_reader;
CREATE FUNCTION visible_fn() RETURNS `+typ+` LANGUAGE sql AS 'SELECT 1';
GRANT EXECUTE ON FUNCTION visible_fn() TO PUBLIC;
`)
		db.apply(t, "public", db.plan(t, "public"))
		require.Zero(t, db.Count(t, "SELECT has_table_privilege('recreation_reader','restricted_view','SELECT')::int"))
		require.Equal(t, 1, db.Count(t, "SELECT has_function_privilege('recreation_reader','visible_fn()','EXECUTE')::int"))
		db.requireNoChanges(t, "public")
	}
}

func TestGlobalDefaultExceptionsWithIgnore(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE selected_reader")
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]\n[ignore]\nprivileges = ['*', '!selected_reader']")
	writeFile(t, "schema.sql", `
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT SELECT ON TABLES TO selected_reader;
CREATE TABLE restricted_item (id integer);
REVOKE SELECT ON restricted_item FROM selected_reader;
`)
	db.apply(t, "public", db.plan(t, "public"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('selected_reader','restricted_item','SELECT')::int"))
	db.requireNoChanges(t, "public")
}

func TestGlobalDefaultPrivilegesWithSchemaOwner(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE transfer_reader; CREATE ROLE transfer_owner")
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["`+db.User+`"]
[schema]
owner = "transfer_owner"`)
	sql := `
CREATE TABLE transfer_item (id integer);
ALTER DEFAULT PRIVILEGES FOR ROLE ` + db.User + ` GRANT SELECT ON TABLES TO transfer_reader;`
	writeFile(t, "schema.sql", sql)
	db.apply(t, "public", reload(t, db.plan(t, "public")))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_tables WHERE tablename='transfer_item' AND tableowner=current_user"))
	require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('transfer_reader','transfer_item','SELECT')::int"))
	db.requireNoChanges(t, "public")
	// An explicit revoke still overrides the creator’s default grant.
	writeFile(t, "schema.sql", sql+"\nREVOKE SELECT ON transfer_item FROM transfer_reader;")
	db.apply(t, "public", db.plan(t, "public"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('transfer_reader','transfer_item','SELECT')::int"))
	db.requireNoChanges(t, "public")
}

func TestGlobalDefaultPrivilegesAdoptOptionRevoke(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE option_reader; CREATE TABLE existing_item (id integer); GRANT SELECT ON existing_item TO option_reader WITH GRANT OPTION")
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
	writeFile(t, "schema.sql", `
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT SELECT ON TABLES TO option_reader WITH GRANT OPTION;
CREATE TABLE existing_item (id integer);
REVOKE GRANT OPTION FOR SELECT ON existing_item FROM option_reader;
`)
	db.apply(t, "public", db.plan(t, "public"))
	require.Equal(t, 1, db.Count(t, "SELECT has_table_privilege('option_reader','existing_item','SELECT')::int"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('option_reader','existing_item','SELECT WITH GRANT OPTION')::int"))
	db.requireNoChanges(t, "public")
}

// Changing only the grant option of a default leaves the privilege on existing
// objects. A grant with the option loses just the option once the default no
// longer gives it.
func TestGlobalDefaultPrivilegesGrantOptionChange(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE option_change_reader")
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
	has := func(table, privilege string) int {
		return db.Count(t, "SELECT has_table_privilege('option_change_reader','"+table+"','"+privilege+"')::int")
	}
	rule := "ALTER DEFAULT PRIVILEGES FOR ROLE " + db.User + " GRANT SELECT ON TABLES TO option_change_reader"
	writeFile(t, "schema.sql", "CREATE TABLE option_old (id integer);\n"+rule+";\n")
	db.apply(t, "public", db.plan(t, "public"))
	require.Equal(t, 1, has("option_old", "SELECT"))

	tables := "CREATE TABLE option_old (id integer);\nCREATE TABLE option_new (id integer);\n"
	writeFile(t, "schema.sql", tables+rule+" WITH GRANT OPTION;\n")
	upgrade := db.plan(t, "public")
	require.Contains(t, sqlOf(upgrade), "TO option_change_reader WITH GRANT OPTION;")
	require.NotContains(t, sqlOf(upgrade), "REVOKE")
	db.apply(t, "public", upgrade)
	require.Equal(t, 1, has("option_old", "SELECT"))
	require.Zero(t, has("option_old", "SELECT WITH GRANT OPTION"))
	require.Equal(t, 1, has("option_new", "SELECT WITH GRANT OPTION"))
	db.requireNoChanges(t, "public")

	writeFile(t, "schema.sql", tables+rule+";\n")
	downgrade := db.plan(t, "public")
	require.Contains(t, sqlOf(downgrade), "REVOKE GRANT OPTION FOR SELECT ON TABLES FROM option_change_reader;")
	require.Contains(t, sqlOf(downgrade), "REVOKE GRANT OPTION FOR SELECT ON TABLE option_new FROM option_change_reader;")
	require.NotContains(t, sqlOf(downgrade), "REVOKE SELECT")
	db.apply(t, "public", downgrade)
	for _, table := range []string{"option_old", "option_new"} {
		require.Equal(t, 1, has(table, "SELECT"), table)
		require.Zero(t, has(table, "SELECT WITH GRANT OPTION"), table)
	}
	db.requireNoChanges(t, "public")
}

// A schema-level default can give the grant option the database-wide one
// doesn't. A table declared before that rule has no grant on the plan database.
func TestGlobalDefaultPrivilegesSchemaGrantOption(t *testing.T) {
	db := newTargetDB(t)
	global := "ALTER DEFAULT PRIVILEGES FOR ROLE " + db.User + " GRANT SELECT ON TABLES TO schema_option_reader"
	inSchema := "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO schema_option_reader WITH GRANT OPTION"
	for _, statement := range []string{"CREATE ROLE schema_option_reader", global, inSchema, "CREATE TABLE schema_option_item (id integer)"} {
		db.Exec(t, statement)
	}
	hasOption := func() int {
		return db.Count(t, "SELECT has_table_privilege('schema_option_reader','schema_option_item','SELECT WITH GRANT OPTION')::int")
	}
	require.Equal(t, 1, hasOption())
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
	writeFile(t, "schema.sql", "CREATE TABLE schema_option_item (id integer);\n"+global+";\n"+inSchema+";\n")
	db.requireNoChanges(t, "public")

	// Nor does the table lose it when the database-wide default does.
	db.Exec(t, global+" WITH GRANT OPTION")
	downgrade := db.plan(t, "public")
	require.Equal(t, "ALTER DEFAULT PRIVILEGES FOR ROLE "+db.User+" REVOKE GRANT OPTION FOR SELECT ON TABLES FROM schema_option_reader;", strings.TrimSpace(sqlOf(downgrade)))
	db.apply(t, "public", downgrade)
	require.Equal(t, 1, hasOption())
	db.requireNoChanges(t, "public")
}

// Check the interpretation of database-wide SQL against PostgreSQL itself.
// Execute the original input only in this isolated test database, then plan
// the same declarations against its catalogs, without applying a generated plan.
func TestGlobalDefaultsMatchPostgres(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE parity_creator; CREATE ROLE parity_reader; CREATE ROLE parity_writer")
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["parity_creator"]`)
	sql := `
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator GRANT ALL ON TABLES TO parity_reader, parity_writer WITH GRANT OPTION;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator REVOKE GRANT OPTION FOR SELECT ON TABLES FROM parity_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator REVOKE UPDATE, DELETE ON TABLES FROM parity_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator GRANT USAGE ON SEQUENCES TO parity_writer;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator REVOKE EXECUTE ON ROUTINES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator GRANT EXECUTE ON FUNCTIONS TO parity_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator REVOKE ALL ON TYPES FROM PUBLIC, parity_creator;
ALTER DEFAULT PRIVILEGES FOR ROLE parity_creator GRANT CREATE ON SCHEMAS TO parity_writer;
`
	db.Exec(t, sql)
	writeFile(t, "schema.sql", sql)
	db.requireNoChanges(t, "public")
}

// A missing ACL entry for an object's actual owner isn't an exception
// to restore. Dump must consult the object even without a schema owner.
func TestGlobalDefaultsDumpOwnerGrant(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE view_owner;
ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO view_owner;
CREATE VIEW owner_view AS SELECT 1 AS n;
ALTER VIEW owner_view OWNER TO view_owner;`)
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = ['"+db.User+"']")
	dump, err := db.cli(t, "dump")
	require.NoError(t, err)
	require.Contains(t, dump, "GRANT SELECT ON TABLES TO view_owner")
	require.NotContains(t, dump, "REVOKE SELECT ON TABLE owner_view FROM view_owner")
	require.NotContains(t, dump, "OWNER TO")
}

func TestGlobalDefaultsGrantToSchemaOwner(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE default_view_owner")
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["`+db.User+`"]
[schema]
owner = "default_view_owner"`)
	writeFile(t, "schema.sql", `
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT SELECT ON TABLES TO default_view_owner;
CREATE VIEW owner_view AS SELECT 1::integer AS n;`)
	db.apply(t, "public", db.plan(t, "public"))
	dump, err := db.cli(t, "dump")
	require.NoError(t, err)
	require.NotContains(t, dump, "OWNER TO")
	const revoke = "REVOKE SELECT ON TABLE owner_view FROM default_view_owner;"
	assert.NotContains(t, dump, revoke)
	// The schema owner is an ordinary grantee on this view. An explicit
	// exception must survive a drop and recreation.
	writeFile(t, "schema.sql", `
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT SELECT ON TABLES TO default_view_owner;
CREATE VIEW owner_view AS SELECT 1::bigint AS n;
`+revoke)
	p := db.plan(t, "public")
	require.NotContains(t, sqlOf(p), "OWNER TO")
	require.Contains(t, sqlOf(p), revoke)
	db.apply(t, "public", p)
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('default_view_owner','owner_view','SELECT')::int"))
	db.requireNoChanges(t, "public")
}

// A plain grant to a NOINHERIT member permits SET ROLE. Starting with
// PostgreSQL 16 that is insufficient for ALTER DEFAULT PRIVILEGES.
func TestGlobalDefaultPrivilegesPlannedMembership(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, "CREATE ROLE defaults_deploy LOGIN CREATEROLE NOINHERIT PASSWORD 'pw'")
	writeFile(t, "pgschema.toml", `[cluster.roles.defaults_owner]
members = ["defaults_deploy"]
[database]
default_privileges = ["defaults_owner"]`)
	writeFile(t, "schema.sql", "ALTER DEFAULT PRIVILEGES FOR ROLE defaults_owner REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;")
	// Split the saved plan at a transaction boundary. If the check ran
	// too late, the role and grant would already be committed.
	p := db.plan(t, "public")
	require.Len(t, p.Groups, 1)
	steps := p.Groups[0].Steps
	require.Len(t, steps, 3)
	require.Equal(t, "GRANT defaults_owner TO defaults_deploy;", steps[1].SQL)
	p.Groups = []plan.ExecutionGroup{{Steps: steps[:2]}, {Steps: steps[2:]}}
	saved := reload(t, p)
	deploy := db.as("defaults_deploy", "pw")
	if version >= 16 {
		err := deploy.tryApply("public", saved)
		require.ErrorContains(t, err, "defaults_deploy cannot change database default privileges for defaults_owner")
		require.ErrorContains(t, err, "must inherit")
		require.ErrorContains(t, err, "Nothing was applied")
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'defaults_owner'"))
		// This external login's INHERIT setting controls the new grant.
		db.Exec(t, "ALTER ROLE defaults_deploy INHERIT")
	}
	deploy.apply(t, "public", saved)
	deploy.requireNoChanges(t, "public")
}

// Stopping management must not turn an inherited restriction into a public
// grant, or revoke a reader's access. The objects remain in schema.sql.
func TestGlobalDefaultPrivilegesOptOut(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE ROLE opt_reader; CREATE ROLE other_creator")
	objects := `CREATE TABLE opt_item(id integer);
CREATE FUNCTION opt_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
CREATE TYPE opt_color AS ENUM ('green');
`
	rules := `ALTER DEFAULT PRIVILEGES FOR ROLE ` + db.User + ` REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE ` + db.User + ` REVOKE USAGE ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE ` + db.User + ` GRANT SELECT ON TABLES TO opt_reader;`
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["`+db.User+`"]`)
	writeFile(t, "schema.sql", objects+rules)
	db.apply(t, "public", reload(t, db.plan(t, "public")))
	db.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", "")
	db.requireNoChanges(t, "public")
	writeFile(t, "schema.sql", objects)
	db.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", `[database]
default_privileges = ["other_creator"]`)
	db.requireNoChanges(t, "public")
	dump, err := db.cli(t, "dump")
	require.NoError(t, err)
	require.NotContains(t, dump, "ALTER DEFAULT PRIVILEGES")
	// An explicit change to an existing object still wins. A separate
	// privilege on that same table must still be reconciled.
	db.Exec(t, "GRANT UPDATE ON opt_item TO opt_reader")
	require.Equal(t, "REVOKE UPDATE ON TABLE opt_item FROM opt_reader;", strings.TrimSpace(sqlOf(db.plan(t, "public"))))
	writeFile(t, "schema.sql", objects+`GRANT EXECUTE ON FUNCTION opt_fn() TO PUBLIC;
GRANT USAGE ON TYPE opt_color TO PUBLIC;
REVOKE SELECT ON opt_item FROM opt_reader;`)
	p := reload(t, db.plan(t, "public"))
	require.NotContains(t, sqlOf(p), "ALTER DEFAULT PRIVILEGES")
	db.apply(t, "public", p)
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, "SELECT has_function_privilege('opt_reader','opt_fn()','EXECUTE')::int"))
	require.Equal(t, 1, db.Count(t, "SELECT has_type_privilege('opt_reader','opt_color','USAGE')::int"))
	require.Zero(t, db.Count(t, "SELECT has_table_privilege('opt_reader','opt_item','SELECT')::int"))
}

// The same ACL can be implicit for one owner and ordinary drift for another.
func TestGlobalDefaultPrivilegesObservedOwners(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE observed_owner;
CREATE ROLE observed_reader;
GRANT CREATE ON SCHEMA public TO observed_owner;
ALTER DEFAULT PRIVILEGES FOR ROLE observed_owner REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE observed_owner GRANT SELECT ON TABLES TO observed_reader;
SET ROLE observed_owner;
CREATE FUNCTION private_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
CREATE TABLE private_item(id integer);
RESET ROLE;
CREATE FUNCTION ordinary_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
CREATE TABLE ordinary_item(id integer);
REVOKE EXECUTE ON FUNCTION ordinary_fn() FROM PUBLIC;
GRANT SELECT ON ordinary_item TO observed_reader;`)
	writeFile(t, "schema.sql", `CREATE FUNCTION private_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
CREATE TABLE private_item(id integer);
CREATE FUNCTION ordinary_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
CREATE TABLE ordinary_item(id integer);`)
	p := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(p), "GRANT EXECUTE ON FUNCTION ordinary_fn() TO PUBLIC;")
	require.Contains(t, sqlOf(p), "REVOKE SELECT ON TABLE ordinary_item FROM observed_reader;")
	require.NotContains(t, sqlOf(p), "private_")
	require.NotContains(t, sqlOf(p), "ALTER DEFAULT PRIVILEGES")
	db.apply(t, "public", p)
	db.requireNoChanges(t, "public")
}

func TestGlobalDefaultPrivilegesOptOutAfterTransfer(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE original_creator;
CREATE ROLE final_owner;
GRANT CREATE ON SCHEMA public TO original_creator;
ALTER DEFAULT PRIVILEGES FOR ROLE original_creator REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
SET ROLE original_creator;
CREATE FUNCTION transferred_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';
RESET ROLE;
ALTER FUNCTION transferred_fn() OWNER TO final_owner;
ALTER SCHEMA public OWNER TO final_owner;`)
	const objects = "CREATE FUNCTION transferred_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1';"
	const owner = "[schema]\nowner = 'final_owner'\n"
	writeFile(t, "pgschema.toml", owner+"[database]\ndefault_privileges = ['original_creator']")
	writeFile(t, "schema.sql", objects+"\nALTER DEFAULT PRIVILEGES FOR ROLE original_creator REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;")
	db.requireNoChanges(t, "public")
	// The current login is neither the creator nor the new owner.
	writeFile(t, "pgschema.toml", owner)
	writeFile(t, "schema.sql", objects)
	db.requireNoChanges(t, "public")
	// A schema handoff must not restore PUBLIC access to a function an
	// older plan transferred to the former owner, even on the next plan.
	db.Exec(t, "CREATE ROLE next_owner")
	writeFile(t, "pgschema.toml", "[schema]\nowner = 'next_owner'")
	handoff := reload(t, db.plan(t, "public"))
	require.Equal(t, "ALTER SCHEMA public OWNER TO next_owner;", strings.TrimSpace(sqlOf(handoff)))
	db.apply(t, "public", handoff)
	db.requireNoChanges(t, "public")
	writeFile(t, "pgschema.toml", "")
	db.requireNoChanges(t, "public")
	require.Zero(t, db.Count(t, "SELECT has_function_privilege('next_owner','transferred_fn()','EXECUTE')::int"))
	writeFile(t, "schema.sql", objects+"\nGRANT EXECUTE ON FUNCTION transferred_fn() TO PUBLIC;")
	require.Equal(t, "GRANT EXECUTE ON FUNCTION transferred_fn() TO PUBLIC;", strings.TrimSpace(sqlOf(db.plan(t, "public"))))
}

// A saved plan stays usable on another database with the same schema and the
// same database-wide defaults, such as one made on staging for production.
// Only [database] owner ties a plan to the database's name.
func TestGlobalDefaultsPlanOnAnotherDatabase(t *testing.T) {
	db := newTargetDB(t)
	for _, statement := range []string{"CREATE ROLE portable_reader", "CREATE DATABASE portable_first", "CREATE DATABASE portable_second"} {
		db.Exec(t, statement)
	}
	first, second := db.named("portable_first"), db.named("portable_second")
	rule := "ALTER DEFAULT PRIVILEGES FOR ROLE " + db.User + " GRANT SELECT ON TABLES TO portable_reader"
	for _, target := range []*targetDB{first, second} {
		_, err := target.Connect(t).Exec(rule + "; CREATE TABLE portable_item (id integer)")
		require.NoError(t, err)
	}
	schema := "CREATE TABLE portable_item (id integer, note text);\n"

	// Without pgschema.toml the defaults are only read to explain grants.
	writeFile(t, "schema.sql", schema)
	saved := reload(t, first.plan(t, "public"))
	require.NoError(t, second.tryApply("public", saved))
	second.requireNoChanges(t, "public")

	// Managing them doesn't name the database either.
	writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
	writeFile(t, "schema.sql", schema+rule+" WITH GRANT OPTION;\n")
	saved = reload(t, second.plan(t, "public"))
	require.Contains(t, sqlOf(saved), "WITH GRANT OPTION")
	// The first database still needs the column as well.
	require.ErrorContains(t, first.tryApply("public", saved), "schema fingerprint mismatch")
	first.apply(t, "public", first.plan(t, "public"))
	first.requireNoChanges(t, "public")
}
