package plan

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	internalplan "github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// TestPlan_WarnsAboutNoEffectStatements verifies that statements pgschema never
// plans are reported instead of silently yielding an empty plan: object
// OWNER TO (issue #602) and ALTER DEFAULT PRIVILEGES without IN SCHEMA
// (issue #603).
//
// The statements name a role that exists nowhere. They are dropped before role
// validation and before the plan database, so neither rejects them.
func TestPlan_WarnsAboutNoEffectStatements(t *testing.T) {
	ctx := context.Background()

	conn, host, port, dbname, user, password := sharedTarget.CreateDatabase(t)

	_, err := conn.ExecContext(ctx, `
		CREATE TABLE item (id integer PRIMARY KEY, value integer NOT NULL);
		CREATE TABLE note (id integer PRIMARY KEY);
	`)
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE TABLE item (id integer PRIMARY KEY, value integer NOT NULL);
		ALTER TABLE item OWNER TO absent_role;
		CREATE TABLE note (id integer);
		ALTER TABLE note OWNER TO absent_role, ADD PRIMARY KEY (id);
		ALTER DEFAULT PRIVILEGES FOR ROLE absent_role GRANT SELECT ON TABLES TO absent_role;
		ALTER SCHEMA public OWNER TO absent_role;
		ALTER DATABASE absent_database OWNER TO absent_role;
	`), 0644))

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	config := &PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", File: file, ApplicationName: "pgschema-test",
	}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.False(t, p.HasAnyChanges(), "plan should be empty, got:\n%s", p.HumanColored(false))

	out := warnings.String()
	require.Contains(t, out, "Warning: statement has no effect: ALTER TABLE item OWNER TO absent_role")
	require.Contains(t, out, "unsupported#object-ownership")
	// Only the OWNER TO action is dropped: the primary key still reaches the
	// plan database, or the plan above would not be empty.
	require.Contains(t, out, "Warning: OWNER TO action has no effect: ALTER TABLE note OWNER TO absent_role, ADD PRIMARY KEY (id)")
	require.Contains(t, out, "Warning: statement has no effect: ALTER DEFAULT PRIVILEGES FOR ROLE absent_role GRANT SELECT ON TABLES TO absent_role")
	require.Contains(t, out, "unsupported#global-default-privileges")
	require.Contains(t, out, "Warning: statement has no effect: ALTER SCHEMA public OWNER TO absent_role")
	require.Contains(t, out, "Warning: statement has no effect: ALTER DATABASE absent_database OWNER TO absent_role")
}

// The plan database's login owns every desired object, so an object grant to
// it never reaches the comparison. Say so instead of planning nothing in
// silence. Column grants are recorded for an owner and stay compared.
func TestPlan_WarnsAboutGrantsToPlanLogin(t *testing.T) {
	ctx := context.Background()
	conn, host, port, dbname, user, password := sharedTarget.CreateDatabase(t)
	_, err := conn.ExecContext(ctx, `
		CREATE ROLE plan_login_reader;
		CREATE TABLE item (id integer PRIMARY KEY);
		GRANT SELECT ON item TO plan_login_reader;
		GRANT UPDATE (id) ON item TO `+user+`;
	`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.ExecContext(ctx, "DROP OWNED BY plan_login_reader; DROP ROLE IF EXISTS plan_login_reader")
	})

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE TABLE item (id integer PRIMARY KEY);
		GRANT SELECT ON TABLE item TO plan_login_reader, `+user+`;
		GRANT UPDATE (id) ON TABLE item TO `+user+`;
	`), 0644))

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	config := &PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", File: file, ApplicationName: "pgschema-test",
	}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.False(t, p.HasAnyChanges(), "plan should be empty, got:\n%s", p.HumanColored(false))

	out := warnings.String()
	require.Contains(t, out, "Warning: the grant to "+user+" has no effect: GRANT SELECT ON TABLE item TO plan_login_reader, "+user)
	require.Contains(t, out, "cli/schema-database-owner#privileges")
	require.NotContains(t, out, "GRANT UPDATE (id)")
}

// TestPlan_ExternalPlanDatabaseKeepsOwners verifies that planning changes no
// owner. ALTER DATABASE and ALTER SCHEMA name their object, so on an external
// plan database they reach past the temporary schema: with the plan database on
// the target's cluster, plan used to hand the target database and the plan
// database's public schema to the role in the schema file.
func TestPlan_ExternalPlanDatabaseKeepsOwners(t *testing.T) {
	ctx := context.Background()

	// Both databases are on one cluster, as when a plan database is created
	// next to the target.
	targetConn, host, port, targetDB, user, password := sharedTarget.CreateDatabase(t)
	planConn, _, _, planDB, _, _ := sharedTarget.CreateDatabase(t)

	const role = "no_effect_new_owner"
	_, err := targetConn.ExecContext(ctx, "CREATE ROLE "+role)
	require.NoError(t, err)

	// attribute is a valid unquoted schema name that the scanner must not take
	// for the keyword that introduces a renamed attribute.
	_, err = planConn.ExecContext(ctx, "CREATE SCHEMA attribute")
	require.NoError(t, err)

	owners := func() (database, public, attribute string) {
		require.NoError(t, targetConn.QueryRowContext(ctx,
			"SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", targetDB).Scan(&database))
		schemaOwner := "SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = $1"
		require.NoError(t, planConn.QueryRowContext(ctx, schemaOwner, "public").Scan(&public))
		require.NoError(t, planConn.QueryRowContext(ctx, schemaOwner, "attribute").Scan(&attribute))
		return database, public, attribute
	}
	databaseOwner, publicOwner, attributeOwner := owners()
	// The role cannot be dropped while it owns anything, so give back whatever
	// a failing run handed it.
	t.Cleanup(func() {
		_, _ = targetConn.ExecContext(ctx, "ALTER DATABASE "+targetDB+" OWNER TO "+databaseOwner)
		_, _ = planConn.ExecContext(ctx, "ALTER SCHEMA public OWNER TO "+publicOwner)
		_, _ = planConn.ExecContext(ctx, "ALTER SCHEMA attribute OWNER TO "+attributeOwner)
		_, _ = targetConn.ExecContext(ctx, "DROP ROLE IF EXISTS "+role)
	})

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE TABLE "O'Brien" (id integer PRIMARY KEY);
		ALTER DATABASE `+targetDB+` OWNER TO `+role+`;
		ALTER SCHEMA public OWNER TO `+role+`;
		ALTER SCHEMA attribute OWNER TO `+role+`;
	`), 0644))

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	config := &PlanConfig{
		Host: host, Port: port, DB: targetDB, User: user, Password: password,
		Schema: "public", File: file, ApplicationName: "pgschema-test",
		PlanDBHost: host, PlanDBPort: port, PlanDBDatabase: planDB, PlanDBUser: user, PlanDBPassword: password,
	}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.True(t, p.HasAnyChanges(), "the table should still be planned")

	gotDatabaseOwner, gotPublicOwner, gotAttributeOwner := owners()
	require.Equal(t, databaseOwner, gotDatabaseOwner, "plan changed the target database's owner")
	require.Equal(t, publicOwner, gotPublicOwner, "plan changed the owner of the plan database's public schema")
	require.Equal(t, attributeOwner, gotAttributeOwner, "plan changed the owner of the plan database's attribute schema")

	out := warnings.String()
	require.Contains(t, out, "Warning: statement has no effect: ALTER DATABASE "+targetDB+" OWNER TO "+role)
	require.Contains(t, out, "Warning: statement has no effect: ALTER SCHEMA public OWNER TO "+role)
	require.Contains(t, out, "Warning: statement has no effect: ALTER SCHEMA attribute OWNER TO "+role)
}

// A plan database can share every role with the target. Neither retiring a
// role in SQL nor setting defaults should change real objects there.
func TestPlan_ExternalRoleAndDefaultPrivileges(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedTarget.NewDatabase(t)
	target.Exec(t, "CREATE ROLE plan_legacy; CREATE ROLE plan_receiver; CREATE ROLE plan_reader")
	planDB.Exec(t, `
		CREATE TABLE public.keep_me (id integer);
		ALTER TABLE public.keep_me OWNER TO plan_legacy;
		CREATE TABLE public.keep_too (id integer);
		ALTER TABLE public.keep_too OWNER TO plan_receiver;
		COMMENT ON ROLE plan_legacy IS 'original';
	`)
	config := externalConfig(target, planDB, writeSchemaFile(t, `
		DROP OWNED BY plan_receiver;
		REASSIGN OWNED BY plan_legacy TO plan_receiver;
		COMMENT ON ROLE plan_legacy IS 'changed';
		ALTER DEFAULT PRIVILEGES IN /* target */ SCHEMA public
			FOR ROLE plan_legacy GRANT SELECT ON TABLES TO plan_reader;
	`))
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.Equal(t, 1, planDB.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = 'keep_too'"))
	require.Equal(t, 1, planDB.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = 'keep_me' AND tableowner = 'plan_legacy'"))
	require.Equal(t, 1, target.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'plan_legacy' AND shobj_description(oid, 'pg_authid') = 'original'"))
	require.Zero(t, planDB.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclnamespace = 'public'::regnamespace"))
	require.True(t, p.HasAnyChanges(), "the schema-scoped default privilege must be planned")
}

func TestPlan_ExternalDefaultPrivilegesOutsideSchema(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
	// Both roles already exist, so PostgreSQL would execute the GRANT if
	// the scanner mistook the grantor's name for a REVOKE action.
	target.Exec(t, "CREATE ROLE revoke; CREATE ROLE outside_reader")
	planDB.Exec(t, "CREATE SCHEMA other; CREATE ROLE revoke; CREATE ROLE outside_reader")
	for _, statement := range []string{
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public, other GRANT SELECT ON TABLES TO PUBLIC;",
		"ALTER DEFAULT PRIVILEGES FOR ROLE revoke IN SCHEMA other GRANT SELECT ON TABLES TO outside_reader;",
	} {
		config := externalConfig(target, planDB, writeSchemaFile(t, statement))
		provider, err := CreateDesiredStateProvider(config)
		require.NoError(t, err)
		_, err = GeneratePlan(config, provider)
		require.NoError(t, provider.Stop())
		require.Zero(t, planDB.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclnamespace = 'other'::regnamespace"), statement)
		require.ErrorContains(t, err, "outside the managed schema", statement)
	}
}

func TestPlan_ExternalGlobalDefaultPrivileges(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
	for _, db := range []*testutil.Database{target, planDB} {
		db.Exec(t, "CREATE ROLE external_creator; CREATE ROLE external_grantee")
	}
	const desired = `
CREATE TABLE private_item (id int);
ALTER DEFAULT PRIVILEGES FOR ROLE external_creator GRANT SELECT ON TABLES TO external_grantee;
ALTER DEFAULT PRIVILEGES FOR ROLE external_creator REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
`
	config := externalConfig(target, planDB, writeSchemaFile(t, desired+"REVOKE SELECT ON private_item FROM external_grantee;"))
	config.ConfigFile = filepath.Join(t.TempDir(), "pgschema.toml")
	require.NoError(t, os.WriteFile(config.ConfigFile, []byte("[database]\ndefault_privileges = [\"external_creator\"]"), 0644))
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	_, err = GeneratePlan(config, provider)
	require.ErrorContains(t, err, "temporary roles")
	require.ErrorContains(t, err, "embedded plan database")
	require.Zero(t, planDB.Count(t, "SELECT count(*) FROM pg_namespace WHERE nspname = $1", provider.GetSchemaName()))
	config.File = writeSchemaFile(t, desired)
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.Contains(t, p.HumanColored(false), "global default privileges:")
	require.NotContains(t, p.HumanColored(false), "acl_pgschema_tmp_")
	require.Zero(t, planDB.Count(t, "SELECT count(*) FROM pg_roles WHERE starts_with(rolname, 'acl_pgschema_tmp_')"))
	for _, db := range []*testutil.Database{target, planDB} {
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_default_acl WHERE defaclnamespace = 0"))
	}
}

// A statement on a schema or a database itself names its object. On an
// external plan database it would change that object for good, and the target
// would never see it.
func TestPlan_SchemaAndDatabaseStatements(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedTarget.NewDatabase(t)
	target.Exec(t, "CREATE ROLE plan_visitor")
	t.Cleanup(func() { _, _ = target.Conn.Exec("DROP OWNED BY plan_visitor; DROP ROLE plan_visitor") })
	state := func() string {
		t.Helper()
		var found string
		require.NoError(t, planDB.Conn.QueryRow(`
			SELECT concat_ws(' | ', n.nspacl::text, obj_description(n.oid, 'pg_namespace'), d.datacl::text,
				(SELECT string_agg(setconfig::text, ',') FROM pg_db_role_setting WHERE setdatabase = d.oid))
			FROM pg_namespace n, pg_database d
			WHERE n.nspname = 'public' AND d.datname = current_database()`).Scan(&found))
		return found
	}
	before := state()

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	statements := []string{
		"GRANT USAGE ON SCHEMA public TO plan_visitor",
		"REVOKE ALL ON SCHEMA public FROM PUBLIC",
		"COMMENT ON SCHEMA public IS 'changed'",
		"GRANT CONNECT ON DATABASE " + planDB.Name + " TO plan_visitor",
		"ALTER DATABASE " + planDB.Name + " SET work_mem = '1MB'",
	}
	config := externalConfig(target, planDB, writeSchemaFile(t, "CREATE TABLE item (id integer);\n"+strings.Join(statements, ";\n")+";"))
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.Equal(t, "CREATE TABLE IF NOT EXISTS item (\n    id integer\n);", strings.TrimSpace(p.ToSQL(internalplan.SQLFormatRaw)))
	require.Equal(t, before, state(), "plan changed the plan database")

	out := warnings.String()
	for _, statement := range statements {
		statement, _, _ = strings.Cut(statement, "'")
		require.Contains(t, out, "Warning: statement has no effect: "+strings.TrimSpace(statement)+"\n")
	}
	require.Equal(t, 3, strings.Count(out, "pgschema does not manage privileges, comments or names of a schema itself"))
	require.Equal(t, 2, strings.Count(out, "pgschema does not manage privileges, comments or settings of a database"))

	// The embedded plan database has neither the schema nor the database.
	warnings.Reset()
	generateTestPlan(t, &PlanConfig{
		Host: target.Host, Port: target.Port, DB: target.Name, User: target.User, Password: target.Password,
		Schema: "public", ApplicationName: "pgschema-test",
		File: writeSchemaFile(t, "GRANT USAGE ON SCHEMA app TO plan_visitor;\nGRANT CONNECT ON DATABASE "+target.Name+" TO plan_visitor;"),
	})
	require.Equal(t, 2, strings.Count(warnings.String(), "Warning: statement has no effect"))
}

// A grant on a parameter or a tablespace reaches the plan database's whole
// cluster, one on a language its database. pgschema compares none of them, nor
// grants on foreign-data objects and large objects.
func TestPlan_UnmanagedGrants(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedTarget.NewDatabase(t)
	target.Exec(t, "CREATE ROLE plan_grantee")
	t.Cleanup(func() {
		_, _ = planDB.Conn.Exec("DROP OWNED BY plan_grantee")
		_, _ = target.Conn.Exec("DROP OWNED BY plan_grantee; DROP ROLE plan_grantee")
	})
	state := func() string {
		t.Helper()
		var found string
		require.NoError(t, planDB.Conn.QueryRow(`
			SELECT concat_ws(' | ',
				(SELECT string_agg(parname || paracl::text, ',') FROM pg_parameter_acl),
				(SELECT spcacl::text FROM pg_tablespace WHERE spcname = 'pg_default'),
				(SELECT lanacl::text FROM pg_language WHERE lanname = 'plpgsql'))`).Scan(&found))
		return found
	}
	before := state()

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	// The last three name objects that do not exist, so loading them fails.
	statements := []string{
		"GRANT SET ON PARAMETER work_mem TO plan_grantee",
		"GRANT CREATE ON TABLESPACE pg_default TO plan_grantee",
		"REVOKE USAGE ON LANGUAGE plpgsql FROM PUBLIC",
		"GRANT USAGE ON FOREIGN DATA WRAPPER plan_missing_fdw TO plan_grantee",
		"GRANT USAGE ON FOREIGN SERVER plan_missing_server TO plan_grantee",
		"GRANT SELECT ON LARGE OBJECT 4000000001 TO plan_grantee",
	}
	config := externalConfig(target, planDB, writeSchemaFile(t, "CREATE TABLE item (id integer);\n"+strings.Join(statements, ";\n")+";"))
	p := generateTestPlan(t, config)
	require.Equal(t, "CREATE TABLE IF NOT EXISTS item (\n    id integer\n);", strings.TrimSpace(p.ToSQL(internalplan.SQLFormatRaw)))
	require.Equal(t, before, state(), "plan changed the plan database's cluster")

	out := warnings.String()
	for _, statement := range statements {
		require.Contains(t, out, "Warning: statement has no effect: "+statement+"\n")
	}
	require.Equal(t, len(statements), strings.Count(out, "pgschema manages privileges on tables, sequences, routines and types only"))
}

// A tablespace belongs to the whole cluster of the plan database, so a
// statement on one would change it there and never reach the target.
func TestPlan_TablespaceStatements(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedTarget.NewDatabase(t)
	target.Exec(t, "CREATE ROLE plan_space_owner")
	var owner string
	require.NoError(t, planDB.Conn.QueryRow("SELECT pg_get_userbyid(spcowner) FROM pg_tablespace WHERE spcname = 'pg_default'").Scan(&owner))
	t.Cleanup(func() {
		for _, restore := range []string{
			"ALTER TABLESPACE pg_default RESET (random_page_cost)",
			"COMMENT ON TABLESPACE pg_default IS NULL",
			"ALTER TABLESPACE pg_default OWNER TO " + owner,
			"DROP ROLE plan_space_owner",
		} {
			_, _ = planDB.Conn.Exec(restore)
		}
	})
	state := func() string {
		t.Helper()
		var found string
		require.NoError(t, planDB.Conn.QueryRow(`
			SELECT concat_ws(' | ', pg_get_userbyid(spcowner), spcoptions::text, shobj_description(oid, 'pg_tablespace'))
			FROM pg_tablespace WHERE spcname = 'pg_default'`).Scan(&found))
		return found
	}
	before := state()

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	// The last two cannot run in a transaction, so loading them fails.
	statements := []string{
		"ALTER TABLESPACE pg_default SET (random_page_cost = 3)",
		"COMMENT ON TABLESPACE pg_default IS 'changed'",
		"ALTER TABLESPACE pg_default OWNER TO plan_space_owner",
		"CREATE TABLESPACE plan_space LOCATION '/nonexistent'",
		"DROP TABLESPACE plan_space",
	}
	config := externalConfig(target, planDB, writeSchemaFile(t, "CREATE TABLE item (id integer);\n"+strings.Join(statements, ";\n")+";"))
	p := generateTestPlan(t, config)
	require.Equal(t, "CREATE TABLE IF NOT EXISTS item (\n    id integer\n);", strings.TrimSpace(p.ToSQL(internalplan.SQLFormatRaw)))
	require.Equal(t, before, state(), "plan changed a tablespace of the plan database's cluster")

	out := warnings.String()
	for _, statement := range statements {
		statement, _, _ = strings.Cut(statement, "'")
		require.Contains(t, out, "Warning: statement has no effect: "+strings.TrimSpace(statement)+"\n")
	}
	require.Equal(t, len(statements), strings.Count(out, "pgschema does not manage tablespaces"))
}

// Ownership is not managed for any kind of object. A language belongs to the
// whole plan database, so OWNER TO on one would change it there.
func TestPlan_OwnerToOtherKinds(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedTarget.NewDatabase(t)
	target.Exec(t, "CREATE ROLE plan_language_owner")
	owner := func() string {
		t.Helper()
		var found string
		require.NoError(t, planDB.Conn.QueryRow("SELECT pg_get_userbyid(lanowner) FROM pg_language WHERE lanname = 'plpgsql'").Scan(&found))
		return found
	}
	before := owner()
	t.Cleanup(func() {
		_, _ = planDB.Conn.Exec("ALTER LANGUAGE plpgsql OWNER TO " + ir.QuoteIdentifier(before))
		_, _ = planDB.Conn.Exec("DROP ROLE plan_language_owner")
	})

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	// The statistics object and the server do not exist, so loading either
	// statement would fail the plan.
	statements := []string{
		"ALTER LANGUAGE plpgsql OWNER TO plan_language_owner",
		"ALTER STATISTICS item_stats OWNER TO plan_language_owner",
		"ALTER SERVER remote OWNER TO plan_language_owner",
	}
	config := externalConfig(target, planDB, writeSchemaFile(t, "CREATE TABLE item (id integer);\n"+strings.Join(statements, ";\n")+";"))
	p := generateTestPlan(t, config)
	require.Equal(t, "CREATE TABLE IF NOT EXISTS item (\n    id integer\n);", strings.TrimSpace(p.ToSQL(internalplan.SQLFormatRaw)))
	require.Equal(t, before, owner(), "plan changed the owner of a language of the plan database")

	out := warnings.String()
	for _, statement := range statements {
		require.Contains(t, out, "Warning: statement has no effect: "+statement+"\n")
	}
	require.Equal(t, len(statements), strings.Count(out, "ownership is not read from schema files"))
}

// A role switch in a schema file ran on the plan database's session, where the
// next statement then failed for lack of privileges on the temporary schema.
// It never reached the target.
func TestPlan_SetRoleStatements(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedTarget.NewDatabase(t)
	target.Exec(t, "CREATE ROLE plan_switch_owner")
	t.Cleanup(func() { _, _ = target.Conn.Exec("DROP ROLE plan_switch_owner") })

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	statements := []string{
		"SET ROLE plan_switch_owner",
		"SET SESSION AUTHORIZATION plan_switch_owner",
		`SET "role" = plan_switch_owner`,
		"RESET ROLE",
	}
	config := externalConfig(target, planDB, writeSchemaFile(t, strings.Join(statements[:3], ";\n")+";\nCREATE TABLE item (id integer);\n"+statements[3]+";"))
	p := generateTestPlan(t, config)
	require.Equal(t, "CREATE TABLE IF NOT EXISTS item (\n    id integer\n);", strings.TrimSpace(p.ToSQL(internalplan.SQLFormatRaw)))

	out := warnings.String()
	for _, statement := range statements {
		require.Contains(t, out, "Warning: statement has no effect: "+statement+"\n")
	}
	require.Contains(t, out, "pass --role to plan, apply and dump")
	require.Equal(t, len(statements), strings.Count(out, "Warning:"))
}
