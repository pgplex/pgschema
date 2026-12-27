package cmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pgplex/pgschema/cmd/apply"
	"github.com/pgplex/pgschema/cmd/dump"
	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

var (
	generate = flag.Bool("generate", false, "generate expected test output files instead of comparing")
	// sharedEmbeddedPG is a shared embedded PostgreSQL instance used across all integration tests
	// to significantly improve test performance by avoiding repeated startup/teardown
	sharedEmbeddedPG *postgres.EmbeddedPostgres
)

// TestMain sets up shared resources for all tests in this package
func TestMain(m *testing.M) {
	// Parse flags
	flag.Parse()

	// Create shared embedded postgres instance for all integration tests
	// This dramatically improves test performance (from ~60s to ~10s per test)
	sharedEmbeddedPG = testutil.SetupPostgres(nil)
	defer sharedEmbeddedPG.Stop()

	m.Run()
}

func TestTableStorageParameters(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	t.Chdir(t.TempDir())
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	conn, host, port, db, user, password := target.CreateDatabase(t)
	cfg := &util.ConnectionConfig{Host: host, Port: port, Database: db, User: user, Password: password}
	exec := func(sql string) {
		t.Helper()
		_, err := conn.Exec(sql)
		require.NoError(t, err)
	}
	getPlan := func() *plan.Plan {
		t.Helper()
		p, err := generatePlan(host, port, db, user, password, "public", "schema.sql", sharedEmbeddedPG)
		require.NoError(t, err)
		return p
	}
	getDump := func() string {
		t.Helper()
		sql, err := dump.ExecuteDump(&dump.DumpConfig{TargetConnection: cfg, Schema: "public", NoComments: true})
		require.NoError(t, err)
		return sql
	}

	exec("CREATE TABLE orders (id integer) WITH (fillfactor=80, parallel_workers=2)")
	require.NoError(t, os.WriteFile("schema.sql", []byte("CREATE TABLE orders (id integer);"), 0600))
	initial := getPlan()
	require.False(t, initial.HasAnyChanges())
	require.NotContains(t, getDump(), "fillfactor")

	require.NoError(t, os.WriteFile(util.ConfigFileName, []byte("manage_table_storage_parameters = true\n"), 0600))
	saved := getPlan()
	require.Contains(t, saved.ToSQL(plan.SQLFormatRaw), "RESET (fillfactor, parallel_workers)")
	require.Contains(t, getDump(), "fillfactor='80'")

	// Reordering catalog entries alone must not invalidate a saved plan.
	exec("ALTER TABLE orders RESET (fillfactor)")
	exec("ALTER TABLE orders SET (fillfactor=80)")
	require.Equal(t, saved.SourceFingerprint.Hash, getPlan().SourceFingerprint.Hash)
	exec("ALTER TABLE orders SET (fillfactor=85)")
	require.NotEqual(t, saved.SourceFingerprint.Hash, getPlan().SourceFingerprint.Hash)
	err := apply.ApplyMigration(&apply.ApplyConfig{
		TargetConnection: cfg, Schema: "public", Plan: saved, AutoApprove: true, Quiet: true,
	}, nil)
	require.ErrorContains(t, err, "schema fingerprint mismatch")

	require.NoError(t, os.WriteFile(util.ConfigFileName, []byte("manage_table_storage_parameters = false\n"), 0600))
	disabled := getPlan()
	require.False(t, disabled.HasAnyChanges())
	require.Equal(t, initial.SourceFingerprint.Hash, disabled.SourceFingerprint.Hash)
}

// Existing projects can tune tables outside pgschema, even between plan and apply.
func TestTableStorageParametersBackwardCompatibility(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	for _, tc := range []struct {
		name    string
		config  string
		options string
	}{
		{name: "no config"},
		{name: "existing config", config: "[ignore]\ntables = ['unmanaged']\n"},
		{name: "explicitly disabled", config: "manage_table_storage_parameters = false\n", options: " WITH (fillfactor=70)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if tc.config != "" {
				require.NoError(t, os.WriteFile(util.ConfigFileName, []byte(tc.config), 0600))
			}
			conn, host, port, db, user, password := target.CreateDatabase(t)
			_, err := conn.Exec(`
				CREATE TABLE orders (id integer, note text)
					WITH (fillfactor=80, toast.autovacuum_enabled=false);
				INSERT INTO orders VALUES (1, 'keep me')`)
			require.NoError(t, err)

			desired := "CREATE TABLE orders (id integer, note text, status text)" + tc.options + ";"
			require.NoError(t, os.WriteFile("schema.sql", []byte(desired), 0600))
			saved, err := generatePlan(host, port, db, user, password, "public", "schema.sql", sharedEmbeddedPG)
			require.NoError(t, err)
			sql := saved.ToSQL(plan.SQLFormatRaw)
			require.NotContains(t, sql, "fillfactor")
			require.NotContains(t, sql, "autovacuum_enabled")

			_, err = conn.Exec("ALTER TABLE orders SET (fillfactor=85)")
			require.NoError(t, err)
			require.NoError(t, apply.ApplyMigration(&apply.ApplyConfig{
				TargetConnection: &util.ConnectionConfig{Host: host, Port: port, Database: db, User: user, Password: password},
				Schema:           "public", Plan: saved, AutoApprove: true, Quiet: true,
			}, nil))

			// Check the row, new column and live catalog independently of pgschema's inspector.
			var note, tableOptions, toastOptions string
			err = conn.QueryRow(`
				SELECT o.note, c.reloptions::text, toast.reloptions::text
				FROM orders o
				JOIN pg_class c ON c.oid = o.tableoid
				JOIN pg_class toast ON toast.oid = c.reltoastrelid
				WHERE o.id = 1 AND o.status IS NULL`).Scan(&note, &tableOptions, &toastOptions)
			require.NoError(t, err)
			require.Equal(t, "keep me", note)
			require.Equal(t, "{fillfactor=85}", tableOptions)
			require.Equal(t, "{autovacuum_enabled=false}", toastOptions)
		})
	}
}

func TestStatistics(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	t.Chdir(t.TempDir())
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	conn, host, port, db, user, password := target.CreateDatabase(t)
	cfg := &util.ConnectionConfig{Host: host, Port: port, Database: db, User: user, Password: password}
	exec := func(sql string) {
		t.Helper()
		_, err := conn.Exec(sql)
		require.NoError(t, err)
	}
	getPlan := func() *plan.Plan {
		t.Helper()
		p, err := generatePlan(host, port, db, user, password, "public", "schema.sql", sharedEmbeddedPG)
		require.NoError(t, err)
		return p
	}
	getDump := func() string {
		t.Helper()
		sql, err := dump.ExecuteDump(&dump.DumpConfig{TargetConnection: cfg, Schema: "public"})
		require.NoError(t, err)
		return sql
	}

	exec(`CREATE TABLE orders (id integer, city text, zip text);
		CREATE STATISTICS orders_city_zip (dependencies) ON city, zip FROM orders;
		ALTER STATISTICS orders_city_zip SET STATISTICS 500;
		COMMENT ON STATISTICS orders_city_zip IS 'zip follows city';
		CREATE MATERIALIZED VIEW city_zips AS SELECT city, zip, count(*) AS orders FROM orders GROUP BY city, zip;
		CREATE STATISTICS city_zips_stats ON city, orders FROM city_zips`)
	const desired = `CREATE TABLE orders (id integer, city text, zip text);
CREATE MATERIALIZED VIEW city_zips AS SELECT city, zip, count(*) AS orders FROM orders GROUP BY city, zip;`
	require.NoError(t, os.WriteFile("schema.sql", []byte(desired), 0600))
	initial := getPlan()
	require.False(t, initial.HasAnyChanges())
	require.NotContains(t, getDump(), "STATISTICS")

	require.NoError(t, os.WriteFile(util.ConfigFileName, []byte("manage_statistics = true\n"), 0600))
	saved := getPlan()
	require.Contains(t, saved.ToSQL(plan.SQLFormatRaw), "DROP STATISTICS IF EXISTS orders_city_zip;")
	require.Contains(t, saved.ToSQL(plan.SQLFormatRaw), "DROP STATISTICS IF EXISTS city_zips_stats;")
	dumped := getDump()
	require.Contains(t, dumped, "CREATE STATISTICS IF NOT EXISTS orders_city_zip (dependencies) ON city, zip FROM orders;\nALTER STATISTICS orders_city_zip SET STATISTICS 500;")
	require.Contains(t, dumped, "COMMENT ON STATISTICS orders_city_zip IS 'zip follows city';")
	require.Contains(t, dumped, "CREATE STATISTICS IF NOT EXISTS city_zips_stats ON city, orders FROM city_zips;")

	exec("ALTER STATISTICS city_zips_stats SET STATISTICS 600")
	require.NotEqual(t, saved.SourceFingerprint.Hash, getPlan().SourceFingerprint.Hash)
	exec("ALTER STATISTICS city_zips_stats SET STATISTICS -1")
	require.Equal(t, saved.SourceFingerprint.Hash, getPlan().SourceFingerprint.Hash)
	exec("ALTER STATISTICS orders_city_zip SET STATISTICS 600")
	require.NotEqual(t, saved.SourceFingerprint.Hash, getPlan().SourceFingerprint.Hash)
	err := apply.ApplyMigration(&apply.ApplyConfig{
		TargetConnection: cfg, Schema: "public", Plan: saved, AutoApprove: true, Quiet: true,
	}, nil)
	require.ErrorContains(t, err, "schema fingerprint mismatch")

	// The dump is a desired state that matches the database it came from.
	exec("ALTER STATISTICS orders_city_zip SET STATISTICS 500")
	require.NoError(t, os.WriteFile("schema.sql", []byte(dumped), 0600))
	require.False(t, getPlan().HasAnyChanges())

	require.NoError(t, os.WriteFile(util.ConfigFileName, []byte("manage_statistics = false\n"), 0600))
	disabled := getPlan()
	require.False(t, disabled.HasAnyChanges())
	require.Equal(t, initial.SourceFingerprint.Hash, disabled.SourceFingerprint.Hash)
}

// Existing projects can create statistics outside pgschema, even between plan and apply.
func TestStatisticsBackwardCompatibility(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	for _, tc := range []struct {
		name       string
		config     string
		statistics string
	}{
		{name: "no config"},
		{name: "existing config", config: "[ignore]\ntables = ['unmanaged']\n"},
		{name: "explicitly disabled", config: "manage_statistics = false\n", statistics: "CREATE STATISTICS orders_desired ON id, note FROM orders;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if tc.config != "" {
				require.NoError(t, os.WriteFile(util.ConfigFileName, []byte(tc.config), 0600))
			}
			conn, host, port, db, user, password := target.CreateDatabase(t)
			_, err := conn.Exec(`
				CREATE TABLE orders (id integer, note text);
				CREATE STATISTICS orders_manual ON id, note FROM orders;
				INSERT INTO orders VALUES (1, 'keep me')`)
			require.NoError(t, err)

			desired := "CREATE TABLE orders (id integer, note text, status text);\n" + tc.statistics
			require.NoError(t, os.WriteFile("schema.sql", []byte(desired), 0600))
			saved, err := generatePlan(host, port, db, user, password, "public", "schema.sql", sharedEmbeddedPG)
			require.NoError(t, err)
			require.NotContains(t, saved.ToSQL(plan.SQLFormatRaw), "STATISTICS")

			// Neither change reaches the fingerprint, so the saved plan still applies.
			_, err = conn.Exec(`
				ALTER STATISTICS orders_manual SET STATISTICS 300;
				CREATE STATISTICS orders_later (mcv) ON id, note FROM orders`)
			require.NoError(t, err)
			require.NoError(t, apply.ApplyMigration(&apply.ApplyConfig{
				TargetConnection: &util.ConnectionConfig{Host: host, Port: port, Database: db, User: user, Password: password},
				Schema:           "public", Plan: saved, AutoApprove: true, Quiet: true,
			}, nil))

			// Check the row, new column and live catalog independently of pgschema's inspector.
			var note, statistics string
			err = conn.QueryRow(`
				SELECT o.note, (
					SELECT string_agg(s.stxname || ':' || COALESCE(NULLIF(s.stxstattarget::integer, -1)::text, 'default'), ',' ORDER BY s.stxname)
					FROM pg_statistic_ext s WHERE s.stxrelid = o.tableoid)
				FROM orders o
				WHERE o.id = 1 AND o.status IS NULL`).Scan(&note, &statistics)
			require.NoError(t, err)
			require.Equal(t, "keep me", note)
			require.Equal(t, "orders_later:default,orders_manual:300", statistics)
		})
	}
}

// TestPlanAndApply tests the complete CLI (plan and apply) workflow using test cases
// from testdata/diff/. This test exercises the full end-to-end CLI commands that
// users will execute, providing comprehensive validation of the plan and apply workflow.
//
// The test performs these actions for each test case:
// 1. Apply old.sql to database → initialize starting state
// 2. Run plan command with new.sql → generate and validate all output formats
// 3. Apply migration using apply command → execute the planned changes
// 4. Verify idempotency → re-running plan should produce no changes
//
// Test filtering can be controlled using the PGSCHEMA_TEST_FILTER environment variable:
//
// Examples:
//
//	# Run all tests under create_table/ (directory prefix with slash)
//	PGSCHEMA_TEST_FILTER="create_table/" go test -v ./cmd -run TestPlanAndApply
//
//	# Run tests under create_table/ that start with "add_column"
//	PGSCHEMA_TEST_FILTER="create_table/add_column" go test -v ./cmd -run TestPlanAndApply
//
//	# Run a specific test
//	PGSCHEMA_TEST_FILTER="create_table/add_column_identity" go test -v ./cmd -run TestPlanAndApply
//
//	# Run all migrate tests
//	PGSCHEMA_TEST_FILTER="migrate/" go test -v ./cmd -run TestPlanAndApply
func TestPlanAndApply(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	testDataRoot, err := filepath.Abs("../testdata/diff")
	if err != nil {
		t.Fatal(err)
	}

	// Get test filter from environment variable
	testFilter := os.Getenv("PGSCHEMA_TEST_FILTER")

	// Collect all test cases first
	var testCases []testCase
	err = filepath.Walk(testDataRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip if not a directory or if it's the root or category directories
		if !info.IsDir() || path == testDataRoot {
			return nil
		}

		// Skip category directories (e.g., create_table/, create_index/) - only process leaf directories
		relPath, _ := filepath.Rel(testDataRoot, path)
		pathDepth := len(strings.Split(relPath, string(filepath.Separator)))
		if pathDepth == 1 {
			return nil // Skip category directories
		}

		// Check if this directory contains the required test files
		oldFile := filepath.Join(path, "old.sql")
		newFile := filepath.Join(path, "new.sql")
		setupFile := filepath.Join(path, "setup.sql")
		planSQLFile := filepath.Join(path, "plan.sql")
		planJSONFile := filepath.Join(path, "plan.json")
		planTXTFile := filepath.Join(path, "plan.txt")

		// Check for required input files (always required)
		if _, err := os.Stat(oldFile); os.IsNotExist(err) {
			return fmt.Errorf("missing required file: %s", oldFile)
		}
		if _, err := os.Stat(newFile); os.IsNotExist(err) {
			return fmt.Errorf("missing required file: %s", newFile)
		}

		// Check for output files when not generating
		if !*generate {
			if _, err := os.Stat(planSQLFile); os.IsNotExist(err) {
				return fmt.Errorf("missing required file: %s (use --generate to create)", planSQLFile)
			}
			if _, err := os.Stat(planJSONFile); os.IsNotExist(err) {
				return fmt.Errorf("missing required file: %s (use --generate to create)", planJSONFile)
			}
			if _, err := os.Stat(planTXTFile); os.IsNotExist(err) {
				return fmt.Errorf("missing required file: %s (use --generate to create)", planTXTFile)
			}
		}

		// Apply test filter if provided
		if testFilter != "" && !matchesFilter(relPath, testFilter) {
			return nil
		}

		// Get relative path for test name
		testName := strings.ReplaceAll(relPath, string(filepath.Separator), "_")

		testCases = append(testCases, testCase{
			name:         testName,
			oldFile:      oldFile,
			newFile:      newFile,
			setupFile:    setupFile,
			planSQLFile:  planSQLFile,
			planJSONFile: planJSONFile,
			planTXTFile:  planTXTFile,
		})

		return nil
	})

	if err != nil {
		t.Fatalf("Failed to walk test data directory: %v", err)
	}

	// Check if filter was provided but no tests matched
	if testFilter != "" && len(testCases) == 0 {
		t.Fatalf("No test cases found matching filter: %s", testFilter)
	}

	conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedEmbeddedPG)
	defer conn.Close()
	majorVersion, err := testutil.GetMajorVersion(conn)
	if err != nil {
		t.Fatalf("Failed to detect PostgreSQL version: %v", err)
	}

	// Set a fixed timestamp in generate mode to ensure deterministic output
	if *generate {
		t.Setenv("PGSCHEMA_TEST_TIME", "1970-01-01T00:00:00Z")
	}

	// Run the test cases in parallel. Each one has a pair of servers to itself
	// while it runs, because roles are shared by all databases of a server and
	// a plan server holds one desired state at a time.
	servers := make(chan *planAndApplyServers, planAndApplyWorkers)
	for i := range planAndApplyWorkers {
		s := &planAndApplyServers{}
		if i == 0 {
			s.planDB = sharedEmbeddedPG // already running
		}
		t.Cleanup(s.stop)
		servers <- s
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// If this version cannot run the test, ShouldSkipTest stops it here
			testutil.ShouldSkipTest(t, tc.name, majorVersion)
			// Fixtures with project settings need their own working directory.
			dir := filepath.Dir(tc.newFile)
			if _, err := os.Stat(filepath.Join(dir, "pgschema.toml")); err == nil {
				t.Chdir(dir)
			} else if os.IsNotExist(err) {
				t.Parallel()
			} else {
				t.Fatal(err)
			}

			s := <-servers
			// Runs last, after the target server has been reset
			t.Cleanup(func() { servers <- s })
			runPlanAndApplyTest(t, ctx, s, tc)
		})
	}
}

// planAndApplyWorkers is the number of test cases that run at the same time.
// It matches the CPU count of the CI runners; go test -parallel can lower it.
const planAndApplyWorkers = 4

// planAndApplyServers is the pair of servers used by one test case at a time.
// The servers start on first use, so a filtered run starts only what it needs.
type planAndApplyServers struct {
	target testutil.SharedPostgres
	planDB *postgres.EmbeddedPostgres
}

func (s *planAndApplyServers) stop() {
	s.target.Stop()
	if s.planDB != nil && s.planDB != sharedEmbeddedPG {
		s.planDB.Stop()
	}
}

type testCase struct {
	name         string
	oldFile      string
	newFile      string
	setupFile    string
	planSQLFile  string
	planJSONFile string
	planTXTFile  string
}

// runPlanAndApplyTest executes a single plan and apply test case with test-specific database
func runPlanAndApplyTest(t *testing.T, ctx context.Context, servers *planAndApplyServers, tc testCase) {
	if servers.planDB == nil {
		servers.planDB = testutil.SetupPostgres(t)
	}
	conn, host, port, dbName, user, password := servers.target.CreateDatabase(t)

	// STEP 0: Execute optional setup.sql (for cross-schema setup, extension types, etc.)
	if _, err := os.Stat(tc.setupFile); err == nil {
		setupContent, err := os.ReadFile(tc.setupFile)
		if err != nil {
			t.Fatalf("Failed to read setup.sql: %v", err)
		}
		if len(strings.TrimSpace(string(setupContent))) > 0 {
			// Execute setup.sql to target database
			if _, err := conn.ExecContext(ctx, string(setupContent)); err != nil {
				t.Fatalf("Failed to execute setup.sql to target database: %v", err)
			}

			// Also execute setup.sql on the plan server
			// This ensures both databases have the setup objects available
			embeddedConn, _, _, _, _, _ := testutil.ConnectToPostgres(t, servers.planDB)
			defer embeddedConn.Close()
			if _, err := embeddedConn.ExecContext(ctx, string(setupContent)); err != nil {
				t.Fatalf("Failed to execute setup.sql to embedded postgres: %v", err)
			}
		}
	}

	// STEP 1: Apply old.sql to initialize database state
	oldContent, err := os.ReadFile(tc.oldFile)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", tc.oldFile, err)
	}

	// Execute old.sql if it has content
	if len(strings.TrimSpace(string(oldContent))) > 0 {
		if _, err := conn.ExecContext(ctx, string(oldContent)); err != nil {
			t.Fatalf("Failed to execute old.sql: %v", err)
		}
	}

	// STEP 2: Test plan command with new.sql as target
	// Note: setup.sql has already been executed to both databases in STEP 0,
	// so we only need to use new.sql for plan and apply operations
	migrationPlan, err := generatePlan(host, port, dbName, user, password, "public", tc.newFile, servers.planDB)
	if err != nil {
		t.Fatalf("Failed to generate plan: %v", err)
	}
	testPlanOutputs(t, migrationPlan, tc.planSQLFile, tc.planJSONFile, tc.planTXTFile)

	if !*generate {
		// STEP 3: Apply the migration using apply command
		err = applySchemaChanges(host, port, dbName, user, password, "public", tc.newFile, servers.planDB)
		if err != nil {
			t.Fatalf("Failed to apply schema changes using pgschema apply: %v", err)
		}

		// STEP 4: Test idempotency - plan should produce no changes
		secondPlanOutput, err := generatePlanSQLFormatted(host, port, dbName, user, password, "public", tc.newFile, servers.planDB)
		if err != nil {
			t.Fatalf("Failed to generate plan SQL for idempotency check: %v", err)
		}

		if secondPlanOutput != "" {
			t.Errorf("Expected no changes when applying schema twice, but got SQL output:\n%s", secondPlanOutput)
		}
	}
}

// testPlanOutputs renders the plan in every output format, as the plan command
// does, and compares each with its expected file
func testPlanOutputs(t *testing.T, migrationPlan *plan.Plan, planSQLFile, planJSONFile, planTXTFile string) {
	// Test SQL format
	sqlFormattedOutput := migrationPlan.ToSQL(plan.SQLFormatRaw)

	if *generate {
		// Generate mode: write actual output to expected file
		actualSQLStr := strings.ReplaceAll(sqlFormattedOutput, "\r\n", "\n")
		err := os.WriteFile(planSQLFile, []byte(actualSQLStr), 0644)
		if err != nil {
			t.Fatalf("Failed to write expected SQL output file %s: %v", planSQLFile, err)
		}
		t.Logf("Generated expected SQL output file %s", planSQLFile)
	} else {
		// Compare mode: compare with expected file (always required)
		expectedSQL, err := os.ReadFile(planSQLFile)
		if err != nil {
			t.Fatalf("Failed to read expected SQL output file %s: %v", planSQLFile, err)
		}

		// Compare SQL output
		expectedSQLStr := strings.ReplaceAll(string(expectedSQL), "\r\n", "\n")
		actualSQLStr := strings.ReplaceAll(sqlFormattedOutput, "\r\n", "\n")
		if actualSQLStr != expectedSQLStr {
			t.Errorf("SQL output mismatch.\nExpected:\n%s\n\nActual:\n%s", expectedSQLStr, actualSQLStr)
			// Write actual output to file for easier comparison
			actualFile := strings.Replace(planSQLFile, ".sql", "_actual.sql", 1)
			os.WriteFile(actualFile, []byte(actualSQLStr), 0644)
			t.Logf("Actual SQL output written to %s", actualFile)
		}
	}

	// Test human-readable format
	humanOutput := migrationPlan.HumanColored(false)

	if *generate {
		// Generate mode: write actual output to expected file
		actualHumanStr := strings.ReplaceAll(humanOutput, "\r\n", "\n")
		err := os.WriteFile(planTXTFile, []byte(actualHumanStr), 0644)
		if err != nil {
			t.Fatalf("Failed to write expected human output file %s: %v", planTXTFile, err)
		}
		t.Logf("Generated expected human output file %s", planTXTFile)
	} else {
		// Compare mode: compare with expected file (always required)
		expectedHuman, err := os.ReadFile(planTXTFile)
		if err != nil {
			t.Fatalf("Failed to read expected human output file %s: %v", planTXTFile, err)
		}

		// Compare human output (normalize line endings and trim)
		expectedHumanStr := strings.TrimSpace(strings.ReplaceAll(string(expectedHuman), "\r\n", "\n"))
		actualHumanStr := strings.TrimSpace(strings.ReplaceAll(humanOutput, "\r\n", "\n"))
		if actualHumanStr != expectedHumanStr {
			t.Errorf("Human output mismatch.\nExpected:\n%s\n\nActual:\n%s", expectedHumanStr, actualHumanStr)
			// Write actual output to file for easier comparison
			actualFile := strings.Replace(planTXTFile, ".txt", "_actual.txt", 1)
			os.WriteFile(actualFile, []byte(actualHumanStr), 0644)
			t.Logf("Actual human output written to %s", actualFile)
		}
	}

	// Test JSON format
	jsonOutput, err := migrationPlan.ToJSONWithDebug(false)
	if err != nil {
		t.Fatalf("Failed to generate plan JSON output: %v", err)
	}

	if *generate {
		// Generate mode: write actual output to expected file
		err := os.WriteFile(planJSONFile, []byte(jsonOutput+"\n"), 0644)
		if err != nil {
			t.Fatalf("Failed to write expected JSON output file %s: %v", planJSONFile, err)
		}
		t.Logf("Generated expected JSON output file %s", planJSONFile)
	} else {
		// Compare mode: compare with expected file (always required)
		expectedJSONBytes, err := os.ReadFile(planJSONFile)
		if err != nil {
			t.Fatalf("Failed to read expected JSON output file %s: %v", planJSONFile, err)
		}

		// Parse both JSON structures
		var expectedJSON, actualJSON map[string]interface{}

		if err := json.Unmarshal(expectedJSONBytes, &expectedJSON); err != nil {
			t.Fatalf("Failed to parse expected JSON: %v", err)
		}

		if err := json.Unmarshal([]byte(jsonOutput), &actualJSON); err != nil {
			t.Fatalf("Failed to parse actual JSON: %v. JSON output length: %d, content: %q", err, len(jsonOutput), jsonOutput)
		}

		// Compare JSON using go-cmp, ignoring dynamic fields
		ignoreFields := cmp.FilterPath(func(p cmp.Path) bool {
			// Get the last element of the path
			if len(p) == 0 {
				return false
			}
			last := p[len(p)-1]
			if mf, ok := last.(cmp.MapIndex); ok {
				key := fmt.Sprintf("%v", mf.Key().Interface())
				// Match field names
				return key == "created_at" || key == "pgschema_version"
			}
			return false
		}, cmp.Ignore())

		if diff := cmp.Diff(expectedJSON, actualJSON, ignoreFields); diff != "" {
			t.Errorf("JSON plan mismatch (-want +got):\n%s", diff)
		}
	}
}

// applySchemaChanges applies schema changes using the ApplyMigration API directly
func applySchemaChanges(host string, port int, database, user, password, schema, schemaFile string, provider postgres.DesiredStateProvider) error {
	// Create apply configuration
	config := &apply.ApplyConfig{
		Host:            host,
		Port:            port,
		DB:              database,
		User:            user,
		Password:        password,
		Schema:          schema,
		File:            schemaFile,
		AutoApprove:     true,
		NoColor:         true,
		Quiet:           true, // Suppress plan display and progress messages in tests
		LockTimeout:     "",
		ApplicationName: "pgschema",
	}

	// Call ApplyMigration API directly
	return apply.ApplyMigration(config, provider)
}

// generatePlan builds a migration plan by calling GeneratePlan directly
func generatePlan(host string, port int, database, user, password, schema, schemaFile string, provider postgres.DesiredStateProvider) (*plan.Plan, error) {
	return planCmd.GeneratePlan(&planCmd.PlanConfig{
		Host:            host,
		Port:            port,
		DB:              database,
		User:            user,
		Password:        password,
		Schema:          schema,
		File:            schemaFile,
		ApplicationName: "pgschema",
	}, provider)
}

// generatePlanSQLFormatted generates plan SQL output
func generatePlanSQLFormatted(host string, port int, database, user, password, schema, schemaFile string, provider postgres.DesiredStateProvider) (string, error) {
	migrationPlan, err := generatePlan(host, port, database, user, password, schema, schemaFile, provider)
	if err != nil {
		return "", err
	}
	return migrationPlan.ToSQL(plan.SQLFormatRaw), nil
}

// matchesFilter checks if a relative path matches the given filter pattern
func matchesFilter(relPath, filter string) bool {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return true
	}

	// Handle directory prefix patterns with trailing slash
	if strings.HasSuffix(filter, "/") {
		// "create_table/" matches "create_table/add_column_identity"
		return strings.HasPrefix(relPath+"/", filter)
	}

	// Handle patterns with slash (both specific tests and prefix patterns)
	if strings.Contains(filter, "/") {
		// "create_table/add_column_identity" matches "create_table/add_column_identity"
		// "create_table/add_column" matches "create_table/add_column_identity"
		return strings.HasPrefix(relPath, filter)
	}

	// Fallback: check if filter is a substring of the path
	return strings.Contains(relPath, filter)
}
