package plan

import (
	"context"
	"fmt"
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExternalDatabase_BasicFunctionality tests that external database can be used for desired state
func TestExternalDatabase_BasicFunctionality(t *testing.T) {
	config := externalConfig(sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t), writeSchemaFile(t, `
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL
);

CREATE INDEX idx_users_email ON users(email);
`))

	// Create external database provider
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err, "should create external database provider")
	defer provider.Stop()

	// Verify it's an external database (not embedded)
	_, ok := provider.(*postgres.ExternalDatabase)
	assert.True(t, ok, "provider should be ExternalDatabase when plan-host is provided")

	// Verify temporary schema name is returned
	tempSchema := provider.GetSchemaName()
	assert.NotEmpty(t, tempSchema, "temporary schema name should not be empty")
	assert.Contains(t, tempSchema, "pgschema_tmp_", "temporary schema should have timestamp prefix")

	// Generate plan
	migrationPlan, err := GeneratePlan(config, provider)
	require.NoError(t, err, "should generate plan")

	// Verify plan has changes (target is empty, desired has tables)
	assert.NotNil(t, migrationPlan)
	assert.True(t, len(migrationPlan.Groups) > 0, "plan should have at least one group")
}

// TestExternalDatabase_VersionMismatch tests that a plan database of another
// major version than the target is refused. The target version is one newer
// than pgschema has embedded binaries for, so this also checks that an external
// plan database is not held to the embedded versions (issue #766).
func TestExternalDatabase_VersionMismatch(t *testing.T) {
	conn, planHost, planPort, planDatabase, planUser, planPassword := sharedPlanDB.CreateDatabase(t)
	planMajorVersion, err := testutil.GetMajorVersion(conn)
	require.NoError(t, err, "should detect PostgreSQL major version")

	_, err = postgres.NewExternalDatabase(&postgres.ExternalDatabaseConfig{
		Host:               planHost,
		Port:               planPort,
		Database:           planDatabase,
		Username:           planUser,
		Password:           planPassword,
		TargetMajorVersion: postgres.LatestMajorVersion + 1,
	})
	require.ErrorContains(t, err, "version mismatch")
	require.ErrorContains(t, err, fmt.Sprintf("plan database is PostgreSQL %d", planMajorVersion))
}

// TestExternalDatabase_ExtensionSchemaMismatch tests that provider creation fails fast
// when an extension is installed in different schemas on the plan and target databases.
// Extension-owned types (e.g. pgvector's vector, citext) are schema-qualified by whatever
// schema their extension resolves to, so a mismatch silently produces a wrong plan:
// spurious ALTER COLUMN TYPE or CREATE TABLE DDL referencing a schema that doesn't
// exist on the target (issue #518).
func TestExternalDatabase_ExtensionSchemaMismatch(t *testing.T) {
	// Install citext into schema "exts" on the target, but "public" on the plan database
	target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
	target.Exec(t, "CREATE SCHEMA exts; CREATE EXTENSION citext SCHEMA exts;")
	planDB.Exec(t, "CREATE EXTENSION citext SCHEMA public")
	config := externalConfig(target, planDB, "")

	_, err := CreateDesiredStateProvider(config)
	require.Error(t, err, "should fail when extension schemas differ between plan and target databases")
	assert.Contains(t, err.Error(), "citext", "error should name the mismatched extension")
	assert.Contains(t, err.Error(), "exts", "error should name the target schema")
	assert.Contains(t, err.Error(), "public", "error should name the plan database schema")

	// After moving the extension to the matching schema, provider creation succeeds
	planDB.Exec(t, "CREATE SCHEMA exts; ALTER EXTENSION citext SET SCHEMA exts;")

	provider2, err := CreateDesiredStateProvider(config)
	require.NoError(t, err, "matching extension schemas should pass validation")
	provider2.Stop()
}

// TestExternalDatabase_CleanupOnError tests that temporary schema is cleaned up on errors
func TestExternalDatabase_CleanupOnError(t *testing.T) {
	// Setup external plan database
	conn, planHost, planPort, planDatabase, planUser, planPassword := sharedPlanDB.CreateDatabase(t)

	// Detect the actual major version from the embedded database
	majorVersion, err := testutil.GetMajorVersion(conn)
	require.NoError(t, err, "should detect PostgreSQL major version")

	// Create external database connection with correct version
	dbConfig := &postgres.ExternalDatabaseConfig{
		Host:               planHost,
		Port:               planPort,
		Database:           planDatabase,
		Username:           planUser,
		Password:           planPassword,
		TargetMajorVersion: majorVersion,
	}

	extDB, err := postgres.NewExternalDatabase(dbConfig)
	require.NoError(t, err)

	tempSchema := extDB.GetSchemaName()
	require.NotEmpty(t, tempSchema)

	// Apply some SQL to create the schema
	ctx := context.Background()
	err = extDB.ApplySchema(ctx, "public", "CREATE TABLE test (id INT);", "")
	require.NoError(t, err)

	// Verify schema exists by checking connection details
	host, port, db, user, pass := extDB.GetConnectionDetails()
	assert.Equal(t, planHost, host)
	assert.Equal(t, planPort, port)
	assert.Equal(t, planDatabase, db)
	assert.Equal(t, planUser, user)
	assert.Equal(t, planPassword, pass)

	// Stop should clean up the temporary schema (best effort)
	err = extDB.Stop()
	assert.NoError(t, err, "cleanup should not error")
}

// TestExternalDatabase_SchemaIsolation tests that temporary schemas don't interfere with each other
func TestExternalDatabase_SchemaIsolation(t *testing.T) {
	// Setup external plan database
	conn, planHost, planPort, planDatabase, planUser, planPassword := sharedPlanDB.CreateDatabase(t)

	// Detect the actual major version from the embedded database
	majorVersion, err := testutil.GetMajorVersion(conn)
	require.NoError(t, err, "should detect PostgreSQL major version")

	dbConfig := &postgres.ExternalDatabaseConfig{
		Host:               planHost,
		Port:               planPort,
		Database:           planDatabase,
		Username:           planUser,
		Password:           planPassword,
		TargetMajorVersion: majorVersion,
	}
	extDB1, err := postgres.NewExternalDatabase(dbConfig)
	require.NoError(t, err)
	defer extDB1.Stop()
	extDB2, err := postgres.NewExternalDatabase(dbConfig)
	require.NoError(t, err)
	defer extDB2.Stop()

	// Verify different schema names due to timestamp
	schema1 := extDB1.GetSchemaName()
	schema2 := extDB2.GetSchemaName()
	assert.NotEqual(t, schema1, schema2, "temporary schemas should have unique names")
}

// TestExternalDatabase_ExtensionOperatorInPublicPlansClean reproduces issue #697:
// a view in the public schema that uses an operator owned by an extension
// installed in public (hstore's ->) must plan as a no-op against the database
// it was dumped from when the desired state is built on an external plan
// database.
func TestExternalDatabase_ExtensionOperatorInPublicPlansClean(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
	// Operators pgschema does not manage, present on both databases:
	//   - public.+(integer, integer) duplicates pg_catalog's and is reachable
	//     only qualified: a fully shadowed name, kept as OPERATOR(public.+).
	//   - public.->(jsonb, text) duplicates pg_catalog's too, but hstore's
	//     ->(hstore, text) shares the name and is not shadowed, so the name
	//     is not exempted and the hstore views below must still plan clean.
	// The operator functions live outside the managed schema so the plan
	// does not see them as unmanaged objects to drop.
	setupSQL := `
CREATE EXTENSION hstore;
CREATE SCHEMA ops;
CREATE FUNCTION ops.int_add(integer, integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT $1 + $2';
CREATE OPERATOR public.+ (LEFTARG = integer, RIGHTARG = integer, FUNCTION = ops.int_add);
CREATE FUNCTION ops.jsonb_arrow(jsonb, text) RETURNS jsonb LANGUAGE sql IMMUTABLE AS 'SELECT $1 -> $2';
CREATE OPERATOR public.-> (LEFTARG = jsonb, RIGHTARG = text, FUNCTION = ops.jsonb_arrow);
`
	// Every expression context that can carry an operator: column default and
	// generated expression (deparsed under search_path = pg_catalog), CHECK
	// constraint, index expression and predicate, routine parameter default,
	// view and materialized view. The quoted alias must survive untouched.
	schemaSQL := `
CREATE TABLE t (
    id integer PRIMARY KEY,
    h hstore,
    d text DEFAULT ('a=>1'::hstore -> 'a'),
    g text GENERATED ALWAYS AS (h -> 'a') STORED,
    CONSTRAINT c CHECK ((h ? 'k') OR h IS NULL)
);
CREATE INDEX i ON t ((h -> 'b')) WHERE (h ? 'b');
CREATE FUNCTION pick(x text DEFAULT ('a=>1'::hstore -> 'a')) RETURNS text LANGUAGE sql AS 'SELECT x';
CREATE VIEW v AS SELECT id, h -> 'a' AS ha, h ? 'k' AS hk, 1 AS "OPERATOR(public.->)" FROM t;
CREATE MATERIALIZED VIEW mv AS SELECT id, h -> 'a' AS ha FROM t;
`
	target.Exec(t, setupSQL+schemaSQL)
	planDB.Exec(t, setupSQL)

	targetIR, err := util.GetIRFromDatabase(target.Host, target.Port, target.Name, target.User, target.Password, "disable", "public", "pgschema-test", nil, "")
	require.NoError(t, err)
	require.Equal(t, []string{"+"}, targetIR.Metadata.ShadowedOperators, "only a name whose every overload is shadowed is exempted")

	p := generateTestPlan(t, externalConfig(target, planDB, writeSchemaFile(t, schemaSQL)))
	require.False(t, p.HasAnyChanges(), "view using an extension operator must not be re-planned, got:\n%s", p.HumanColored(false))
}
