package plan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/cmd/dump"
	internalplan "github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// Issue #725: replaying dumps must resolve extension types and operator classes
// regardless of the target's search_path or the desired-state database provider.
func TestPlan_ExtensionQualifiers(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	db, host, port, name, user, password := testutil.ConnectToPostgres(t, target)
	defer db.Close()
	const setup = `
		CREATE ROLE extension_reader;
		CREATE SCHEMA extensions;
		CREATE EXTENSION pg_trgm SCHEMA extensions;
		CREATE EXTENSION hstore SCHEMA extensions;
	`
	_, err := db.ExecContext(ctx, setup+`
		CREATE TABLE images (id integer PRIMARY KEY, image_name text, attrs extensions.hstore, history extensions.hstore[]);
		CREATE INDEX images_gin ON images USING gin (image_name extensions.gin_trgm_ops);
		CREATE MATERIALIZED VIEW image_names AS SELECT image_name FROM images;
		CREATE INDEX image_names_gin ON image_names USING gin (image_name extensions.gin_trgm_ops);
		CREATE FUNCTION get_attrs(p extensions.hstore) RETURNS extensions.hstore LANGUAGE sql AS $$ SELECT p $$;
		COMMENT ON FUNCTION get_attrs(extensions.hstore) IS 'qualified type';
		REVOKE EXECUTE ON FUNCTION get_attrs(extensions.hstore) FROM PUBLIC;
		GRANT EXECUTE ON FUNCTION get_attrs(extensions.hstore) TO extension_reader;
		CREATE PROCEDURE set_attrs(IN p extensions.hstore) LANGUAGE sql AS $$ SELECT 1 $$;
		REVOKE EXECUTE ON PROCEDURE set_attrs(extensions.hstore) FROM PUBLIC;
		GRANT EXECUTE ON PROCEDURE set_attrs(extensions.hstore) TO extension_reader;
		CREATE SEQUENCE image_id_seq;
		CREATE FUNCTION next_image_id() RETURNS bigint LANGUAGE sql RETURN nextval('image_id_seq');
		CREATE FUNCTION extract_attr(p extensions.hstore) RETURNS text LANGUAGE sql
		    RETURN p OPERATOR(extensions.->) 'key';
		CREATE TABLE events (id integer, attrs extensions.hstore NOT NULL, history extensions.hstore[], label varchar(12)) PARTITION BY RANGE (id);
		CREATE SCHEMA archive;
		CREATE TABLE archive.events_2026 PARTITION OF public.events FOR VALUES FROM (0) TO (100);
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE %s SET search_path TO public, extensions`, ir.QuoteIdentifier(name)))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `SET search_path TO public, extensions`)
	require.NoError(t, err)
	t.Run("partition parent stub", func(t *testing.T) {
		stub, err := ir.BuildPartitionedTableStubSQL(ctx, db, "public", "events", "events_stub")
		require.NoError(t, err)
		require.Contains(t, stub, "attrs extensions.hstore NOT NULL")
		require.Contains(t, stub, "history extensions.hstore[]")
		require.Contains(t, stub, "label character varying(12)")
	})
	planDB := testutil.SetupPostgres(t)
	defer planDB.Stop()
	planConn, planHost, planPort, planName, planUser, planPassword := testutil.ConnectToPostgres(t, planDB)
	defer planConn.Close()
	_, err = planConn.ExecContext(ctx, setup)
	require.NoError(t, err)
	for _, extensionSchema := range []string{"extensions", "Extension Space", "public"} {
		if extensionSchema != "extensions" {
			move := fmt.Sprintf(`CREATE SCHEMA IF NOT EXISTS %[1]s; ALTER EXTENSION pg_trgm SET SCHEMA %[1]s; ALTER EXTENSION hstore SET SCHEMA %[1]s;`, ir.QuoteIdentifier(extensionSchema))
			_, err = db.ExecContext(ctx, move)
			require.NoError(t, err)
			_, err = planConn.ExecContext(ctx, move)
			require.NoError(t, err)
		}
		for _, external := range []bool{false, true} {
			for _, schema := range []string{"public", "archive"} {
				t.Run(fmt.Sprintf("extensions=%s/external=%t/schema=%s", extensionSchema, external, schema), func(t *testing.T) {
					dumped, err := dump.ExecuteDump(&dump.DumpConfig{Host: host, Port: port, DB: name, User: user, Password: password, Schema: schema, NoComments: true})
					require.NoError(t, err)
					file := filepath.Join(t.TempDir(), "schema.sql")
					require.NoError(t, os.WriteFile(file, []byte(dumped), 0644))
					config := &PlanConfig{Host: host, Port: port, DB: name, User: user, Password: password, Schema: schema, File: file, ApplicationName: "pgschema-test"}
					if external {
						config.PlanDBHost, config.PlanDBPort, config.PlanDBDatabase = planHost, planPort, planName
						config.PlanDBUser, config.PlanDBPassword = planUser, planPassword
					}
					provider, err := CreateDesiredStateProvider(config)
					require.NoError(t, err)
					defer provider.Stop()
					p, err := GeneratePlan(config, provider)
					require.NoError(t, err)
					require.False(t, p.HasAnyChanges(), p.HumanColored(false))
				})
			}
		}
	}
	t.Run("plan-only extension operator stays qualified", func(t *testing.T) {
		_, err := planConn.ExecContext(ctx, "CREATE EXTENSION intarray SCHEMA public")
		require.NoError(t, err)
		file := filepath.Join(t.TempDir(), "schema.sql")
		require.NoError(t, os.WriteFile(file, []byte(`
			CREATE FUNCTION arrays_overlap(a integer[], b integer[]) RETURNS boolean LANGUAGE sql
			    RETURN a OPERATOR(public.&&) b;
		`), 0644))
		config := &PlanConfig{
			Host: host, Port: port, DB: name, User: user, Password: password, Schema: "public", File: file,
			PlanDBHost: planHost, PlanDBPort: planPort, PlanDBDatabase: planName, PlanDBUser: planUser, PlanDBPassword: planPassword,
		}
		provider, err := CreateDesiredStateProvider(config)
		require.NoError(t, err)
		defer provider.Stop()
		p, err := GeneratePlan(config, provider)
		require.NoError(t, err)
		require.Contains(t, p.ToSQL(internalplan.SQLFormatRaw), "OPERATOR(public.&&)")
	})
}

func TestPlan_DropsExtensionTypedRoutineDependencies(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	db, host, port, name, user, password := testutil.ConnectToPostgres(t, target)
	defer db.Close()
	_, err := db.ExecContext(ctx, `
		CREATE SCHEMA extensions;
		CREATE EXTENSION hstore SCHEMA extensions;
		CREATE FUNCTION z_callee(p extensions.hstore) RETURNS text LANGUAGE sql RETURN 'value';
		CREATE FUNCTION a_caller(p extensions.hstore) RETURNS text LANGUAGE sql RETURN z_callee(p);
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE %s SET search_path TO public, extensions`, ir.QuoteIdentifier(name)))
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte("CREATE TABLE marker (id integer);"), 0644))
	config := &PlanConfig{Host: host, Port: port, DB: name, User: user, Password: password, Schema: "public", File: file}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)

	for _, group := range p.Groups {
		for _, step := range group.Steps {
			_, err = db.ExecContext(ctx, step.SQL)
			require.NoError(t, err)
		}
	}
}

func TestPlan_SQLStandardRoutinePreservesLiteralPadding(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	db, host, port, name, user, password := testutil.ConnectToPostgres(t, target)
	defer db.Close()
	_, err := db.ExecContext(ctx, `CREATE FUNCTION public.example() RETURNS text LANGUAGE sql RETURN E'one\ntwo';`)
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`CREATE FUNCTION example() RETURNS text LANGUAGE sql RETURN E'one \ntwo';`), 0644))
	config := &PlanConfig{Host: host, Port: port, DB: name, User: user, Password: password, Schema: "public", File: file}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.True(t, p.HasAnyChanges())
	_, err = db.ExecContext(ctx, p.ToSQL(internalplan.SQLFormatRaw))
	require.NoError(t, err)
	var got string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT public.example()`).Scan(&got))
	require.Equal(t, "one \ntwo", got)
}

func TestPlan_SQLStandardRoutineInUnicodeSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	db, host, port, name, user, password := testutil.ConnectToPostgres(t, target)
	defer db.Close()
	_, err := db.ExecContext(ctx, `
		CREATE SCHEMA café;
		CREATE FUNCTION café.local_value() RETURNS integer LANGUAGE sql RETURN 1;
		CREATE FUNCTION café.get_value() RETURNS integer LANGUAGE sql RETURN café.local_value();
	`)
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE FUNCTION local_value() RETURNS integer LANGUAGE sql RETURN 1;
		CREATE FUNCTION get_value() RETURNS integer LANGUAGE sql RETURN local_value();
	`), 0644))
	config := &PlanConfig{Host: host, Port: port, DB: name, User: user, Password: password, Schema: "café", File: file}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.False(t, p.HasAnyChanges(), p.HumanColored(false))
}

func TestPlan_SQLStandardRoutineSequenceInApostropheSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	db, host, port, name, user, password := testutil.ConnectToPostgres(t, target)
	defer db.Close()
	_, err := db.ExecContext(ctx, `CREATE SCHEMA "team's data"; SET search_path TO "team's data";`)
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE SEQUENCE local_seq;
		CREATE FUNCTION next_id() RETURNS bigint LANGUAGE sql RETURN nextval('local_seq');
	`), 0644))
	config := &PlanConfig{Host: host, Port: port, DB: name, User: user, Password: password, Schema: "team's data", File: file}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, p.ToSQL(internalplan.SQLFormatRaw))
	require.NoError(t, err, p.ToSQL(internalplan.SQLFormatRaw))
	var got int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT "team's data".next_id()`).Scan(&got))
	require.Equal(t, int64(1), got)
}

// TestEmbeddedPlanDB_InstallsTargetExtensions verifies that the embedded plan
// database mirrors the extensions installed on the target database (issue #584).
//
// pgschema does not manage extensions (they are database-level objects), so a
// dump never emits CREATE EXTENSION. The desired-state SQL therefore references
// extension types that only exist if plan installs the extension into its
// throwaway database first — pinned to the same schema as on the target so the
// diff sees identical type qualification (issue #518).
//
// Four placements are covered, each a different mapping into the plan database:
//   - citext in public:          installed into public as-is
//   - hstore in a side schema:   the side schema is created, then the extension
//   - seg in pg_catalog:         installed there directly; the system schema
//     cannot be created (reserved pg_ prefix) but always exists
//   - ltree in the managed schema: mapped to the temporary schema, since that is
//     where the managed schema's objects live during plan
func TestEmbeddedPlanDB_InstallsTargetExtensions(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	targetDB := testutil.SetupPostgres(t)
	defer targetDB.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, targetDB)
	defer conn.Close()

	_, err := conn.ExecContext(ctx, `
		CREATE SCHEMA exts;
		CREATE SCHEMA app;
		CREATE EXTENSION citext SCHEMA public;
		CREATE EXTENSION hstore SCHEMA exts;
		CREATE EXTENSION seg SCHEMA pg_catalog;
		CREATE EXTENSION ltree SCHEMA app;

		CREATE TABLE public.users (id integer PRIMARY KEY, email citext NOT NULL);
		CREATE TABLE public.products (id integer PRIMARY KEY, attrs exts.hstore);
		CREATE TABLE public.ranges (id integer PRIMARY KEY, r seg);
		CREATE TABLE app.paths (id integer PRIMARY KEY, path app.ltree NOT NULL);
	`)
	require.NoError(t, err)

	run := func(t *testing.T, schema, desiredSQL string) {
		t.Helper()
		dir := t.TempDir()
		file := filepath.Join(dir, "schema.sql")
		require.NoError(t, os.WriteFile(file, []byte(desiredSQL), 0644))

		config := &PlanConfig{
			Host: host, Port: port, DB: dbname, User: user, Password: password,
			Schema: schema, File: file, ApplicationName: "pgschema-test",
		}
		provider, err := CreateDesiredStateProvider(config)
		require.NoError(t, err)
		defer provider.Stop()

		p, err := GeneratePlan(config, provider)
		require.NoError(t, err, "plan must succeed without CREATE EXTENSION in the desired state")
		require.False(t, p.HasAnyChanges(), "desired state matches target; plan should be empty, got:\n%s", p.HumanColored(false))
	}

	t.Run("extension in public", func(t *testing.T) {
		run(t, "public", `
			CREATE TABLE users (id integer PRIMARY KEY, email citext NOT NULL);
			CREATE TABLE products (id integer PRIMARY KEY, attrs exts.hstore);
			CREATE TABLE ranges (id integer PRIMARY KEY, r seg);
		`)
	})

	t.Run("extension in managed schema", func(t *testing.T) {
		run(t, "app", `
			CREATE TABLE paths (id integer PRIMARY KEY, path ltree NOT NULL);
		`)
	})
}
