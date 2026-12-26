package dump

// Dump Integration Tests
// These comprehensive integration tests verify the entire dump workflow by comparing
// schema representations from two different sources:
// 1. Database inspection (pgdump.sql → database → dump command → schema output)
// 2. Expected output verification (comparing actual vs expected schema dumps)
// This ensures our pgschema output accurately represents the original database schema

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/logger"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
)

func TestDumpCommand_Employee(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "employee")
}

func TestDumpCommand_Sakila(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "sakila")
}

func TestDumpCommand_Bytebase(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "bytebase")
}

func TestDumpCommand_TenantSchemas(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runTenantSchemaTest(t, "tenant")
}

func TestDumpCommand_Issue78ConstraintNotValidAndQuoting(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_78_constraint_not_valid_and_quoting")
}

func TestDumpCommand_Issue80IndexNameQuote(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_80_index_name_quote")
}

func TestDumpCommand_Issue82ViewLogicExpr(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_82_view_logic_expr")
}

func TestDumpCommand_Issue83ExplicitConstraintName(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_83_explicit_constraint_name")
}

func TestDumpCommand_Issue125FunctionDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_125_function_default")
}

func TestDumpCommand_Issue133IndexSort(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_133_index_sort")
}

func TestDumpCommand_Issue183GeneratedColumn(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_183_generated_column")
}

func TestDumpCommand_Issue275TruncatedFunctionGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_275_truncated_function_grants")
}

func TestDumpCommand_Issue252FunctionSchemaQualifier(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_252_function_schema_qualifier")
}

func TestDumpCommand_Issue307ViewDependencyOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_307_view_dependency_order")
}

func TestDumpCommand_Issue320PlpgsqlReservedKeywordType(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_320_plpgsql_reserved_keyword_type")
}

func TestDumpCommand_Issue345ArrayCast(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_345_array_cast")
}

func TestDumpCommand_Issue396CheckConstraintIsNotNull(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_396_check_constraint_is_not_null")
}

func TestDumpCommand_Issue412UniqueNullsNotDistinct(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_412_unique_nulls_not_distinct")
}

func TestDumpCommand_Issue191FunctionProcedureOverload(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_191_function_procedure_overload")
}

func TestDumpCommand_Issue420VarcharArrayLengthModifier(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_420_varchar_array_length_modifier")
}

func TestDumpCommand_Issue409PartitionedFK(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_409_partitioned_fk")
}

func TestDumpCommand_Issue472PartitionCloneTrigger(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_472_partition_clone_trigger")
}

func TestDumpCommand_Issue674ConstraintComment(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_674_constraint_comment")
}

func TestDumpCommand_Issue701ShadowedTypeParam(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_701_shadowed_type_param")
}

func TestDumpCommand_Issue446DuplicateIndexConstraint(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_446_duplicate_index_constraint")
}

func TestDumpCommand_Issue653InheritedConstraintIndexName(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_653_inherited_constraint_index_name")
}

func TestDumpCommand_Inherits(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "inherits")
}

func TestDumpCommand_Range(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "range")
}

func TestDumpCommand_Issue421QuotedFKColumns(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_421_quoted_fk_columns")
}

func TestDumpCommand_Issue422QuotedCustomType(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_422_quoted_custom_type")
}

func TestDumpCommand_Issue569ExpressionIndexFunctionOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_569_expression_index_function_order")
}

func TestDumpCommand_Issue593ColumnCollation(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_593_column_collation")
}

func TestDumpCommand_Issue731DomainCollation(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_731_domain_collation")
}

// Reproduces a bug where a column declared as `name` is dumped as `char[]`.
// The inspector classifies any base type with pg_type.typelem <> 0 as an array,
// but the `name` type has typelem = 18 (the OID of "char") despite not being an array.
func TestDumpCommand_NameTypeNotDumpedAsCharArray(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	_, err := conn.ExecContext(context.Background(), `CREATE TABLE pgschema_name_repro (n name);`)
	if err != nil {
		t.Fatalf("Failed to create table: %v", err)
	}

	output, err := ExecuteDump(&DumpConfig{
		Host:     host,
		Port:     port,
		DB:       dbname,
		User:     user,
		Password: password,
		Schema:   "public",
	})
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}

	if strings.Contains(output, "char[]") {
		t.Errorf("Dump output should not contain char[] for a name column.\nOutput:\n%s", output)
	}
	if !strings.Contains(output, "n name") {
		t.Errorf("Dump output should contain `n name` column declaration.\nOutput:\n%s", output)
	}
}

// With manage_statistics, a statistics object is dumped with its table or
// materialized view: under a STATISTICS header in one file, and in the file of
// its table or materialized view with --multi-file. Statistics on a foreign
// table, which pgschema does not manage, are left out with a warning.
func TestDumpCommand_Statistics(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)
	_, err := conn.ExecContext(context.Background(), `
		CREATE TABLE orders (id integer, city text, zip text);
		CREATE STATISTICS orders_city_zip (dependencies) ON city, lower(zip) FROM orders;
		COMMENT ON STATISTICS orders_city_zip IS 'zip follows city';
		CREATE MATERIALIZED VIEW city_zips AS SELECT city, zip, count(*) AS orders FROM orders GROUP BY city, zip;
		CREATE STATISTICS city_zips_stats ON city, orders FROM city_zips;
		CREATE EXTENSION file_fdw;
		CREATE SERVER files FOREIGN DATA WRAPPER file_fdw;
		CREATE FOREIGN TABLE imported_orders (city text, zip text) SERVER files OPTIONS (filename '/dev/null');
		CREATE STATISTICS imported_orders_stats ON city, zip FROM imported_orders;`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "pgschema.toml")
	if err := os.WriteFile(configFile, []byte("manage_statistics = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config := &DumpConfig{
		Host:       host,
		Port:       port,
		DB:         dbname,
		User:       user,
		Password:   password,
		Schema:     "public",
		ConfigFile: configFile,
	}
	const create = "CREATE STATISTICS IF NOT EXISTS orders_city_zip (dependencies) ON city, lower(zip) FROM orders;"
	const comment = "COMMENT ON STATISTICS orders_city_zip IS 'zip follows city';"
	const viewCreate = "CREATE STATISTICS IF NOT EXISTS city_zips_stats ON city, orders FROM city_zips;"

	var warnings bytes.Buffer
	logger.SetGlobal(slog.New(slog.NewTextHandler(&warnings, nil)), false)
	output, err := ExecuteDump(config)
	logger.SetGlobal(nil, false)
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}
	for _, want := range []string{"-- Name: orders_city_zip; Type: STATISTICS; Schema: -; Owner: -", create, comment, viewCreate} {
		if !strings.Contains(output, want) {
			t.Errorf("Dump output should contain %q.\nOutput:\n%s", want, output)
		}
	}
	if strings.Contains(output, "imported_orders_stats") {
		t.Errorf("Dump output should not contain statistics on a foreign table.\nOutput:\n%s", output)
	}
	if want := `msg="extended statistics on a foreign table are not managed" statistics=public.imported_orders_stats`; !strings.Contains(warnings.String(), want) {
		t.Errorf("Dump should warn %q, got:\n%s", want, warnings.String())
	}

	config.MultiFile = true
	config.File = filepath.Join(tmpDir, "schema.sql")
	if _, err := ExecuteDump(config); err != nil {
		t.Fatalf("Multi-file dump failed: %v", err)
	}
	tableFile, err := os.ReadFile(filepath.Join(tmpDir, "tables", "orders.sql"))
	if err != nil {
		t.Fatalf("Failed to read the table file: %v", err)
	}
	for _, want := range []string{"CREATE TABLE IF NOT EXISTS orders", create, comment} {
		if !strings.Contains(string(tableFile), want) {
			t.Errorf("tables/orders.sql should contain %q.\nContent:\n%s", want, tableFile)
		}
	}
	viewFile, err := os.ReadFile(filepath.Join(tmpDir, "materialized_views", "city_zips.sql"))
	if err != nil {
		t.Fatalf("Failed to read the materialized view file: %v", err)
	}
	if !strings.Contains(string(viewFile), viewCreate) {
		t.Errorf("materialized_views/city_zips.sql should contain %q.\nContent:\n%s", viewCreate, viewFile)
	}
}

// A statistics object that calls a function is dumped after the function, and
// one that calls a function shadowed by pg_catalog keeps the qualifier that
// makes it call that function rather than the built-in one.
func TestDumpCommand_StatisticsFunctionDependencies(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)
	_, err := conn.ExecContext(context.Background(), `
		CREATE TABLE places (id integer, city text, zip text);
		CREATE FUNCTION normalize_zip(text) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT upper(btrim($1)) $$;
		CREATE FUNCTION public.lower(text) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT upper($1) $$;
		CREATE STATISTICS places_zip ON city, normalize_zip(zip) FROM places;
		CREATE STATISTICS places_shadowed ON zip, public.lower(city) FROM places;
		CREATE STATISTICS places_builtin ON zip, pg_catalog.lower(city) FROM places;`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	configFile := filepath.Join(t.TempDir(), "pgschema.toml")
	if err := os.WriteFile(configFile, []byte("manage_statistics = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := ExecuteDump(&DumpConfig{
		Host:       host,
		Port:       port,
		DB:         dbname,
		User:       user,
		Password:   password,
		Schema:     "public",
		ConfigFile: configFile,
	})
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}

	function := strings.Index(output, "CREATE OR REPLACE FUNCTION normalize_zip(")
	statistic := strings.Index(output, "CREATE STATISTICS IF NOT EXISTS places_zip ON city, normalize_zip(zip) FROM places;")
	if function < 0 || statistic < 0 || statistic < function {
		t.Errorf("Dump output should create normalize_zip before the statistics that call it.\nOutput:\n%s", output)
	}
	for _, want := range []string{
		"CREATE STATISTICS IF NOT EXISTS places_shadowed ON zip, public.lower(city) FROM places;",
		"CREATE STATISTICS IF NOT EXISTS places_builtin ON zip, lower(city) FROM places;",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("Dump output should contain %q.\nOutput:\n%s", want, output)
		}
	}
}

func TestDumpCommand_Issue644FKColumnOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_644_fk_column_order")
}

func TestDumpCommand_Issue318CrossSchemaComment(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a database for this test
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	// Read and execute the setup SQL that creates two schemas with same-named tables
	setupPath := "../../testdata/dump/issue_318_cross_schema_comment/setup.sql"
	setupContent, err := os.ReadFile(setupPath)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", setupPath, err)
	}

	_, err = conn.ExecContext(context.Background(), string(setupContent))
	if err != nil {
		t.Fatalf("Failed to execute setup.sql: %v", err)
	}

	// Dump each schema and verify comments are correctly attributed
	tests := []struct {
		schema       string
		tableComment string
		colComment   string
	}{
		{"alpha", "Alpha account table", "Alpha account name"},
		{"beta", "Beta account table", "Beta account name"},
	}

	for _, tc := range tests {
		t.Run(tc.schema, func(t *testing.T) {
			config := &DumpConfig{
				Host:      host,
				Port:      port,
				DB:        dbname,
				User:      user,
				Password:  password,
				Schema:    tc.schema,
				MultiFile: false,
				File:      "",
			}

			output, err := ExecuteDump(config)
			if err != nil {
				t.Fatalf("Dump command failed for schema %s: %v", tc.schema, err)
			}

			// Verify table comment
			expectedTableComment := fmt.Sprintf("COMMENT ON TABLE account IS '%s';", tc.tableComment)
			if !strings.Contains(output, expectedTableComment) {
				t.Errorf("Schema %s: expected table comment %q not found in output:\n%s", tc.schema, expectedTableComment, output)
			}

			// Verify column comment
			expectedColComment := fmt.Sprintf("COMMENT ON COLUMN account.name IS '%s';", tc.colComment)
			if !strings.Contains(output, expectedColComment) {
				t.Errorf("Schema %s: expected column comment %q not found in output:\n%s", tc.schema, expectedColComment, output)
			}
		})
	}
}

func TestDumpCommand_Issue427PolicyQualifiedFunction(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a database for this test
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	// Read and execute the setup SQL that creates a helper schema (auth) referenced
	// from RLS policies in a managed schema (app).
	setupPath := "../../testdata/dump/issue_427_policy_qualified_function/setup.sql"
	setupContent, err := os.ReadFile(setupPath)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", setupPath, err)
	}

	if _, err := conn.ExecContext(context.Background(), string(setupContent)); err != nil {
		t.Fatalf("Failed to execute setup.sql: %v", err)
	}

	// Put the helper schema on the search_path for subsequent connections, mirroring
	// the Supabase environment where auth is on the search_path. The dump command opens
	// its own connection, so set this at the database level. Without the fix, this is
	// exactly what makes pg_get_expr strip the auth. qualifier from the policy
	// expressions and emit bare uid()/role().
	alter := fmt.Sprintf(`ALTER DATABASE %s SET search_path TO "$user", public, auth`, ir.QuoteIdentifier(dbname))
	if _, err := conn.ExecContext(context.Background(), alter); err != nil {
		t.Fatalf("Failed to set database search_path: %v", err)
	}

	config := &DumpConfig{
		Host:      host,
		Port:      port,
		DB:        dbname,
		User:      user,
		Password:  password,
		Schema:    "app",
		MultiFile: false,
		File:      "",
	}

	output, err := ExecuteDump(config)
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}

	// The cross-schema function references must remain schema-qualified, otherwise
	// apply would fail with "function uid() does not exist".
	if !strings.Contains(output, "auth.uid()") {
		t.Errorf("expected policy expression to preserve qualified auth.uid(), output:\n%s", output)
	}
	if !strings.Contains(output, "auth.role()") {
		t.Errorf("expected policy expression to preserve qualified auth.role(), output:\n%s", output)
	}
}

func TestDumpCommand_Issue307MultiFileViewDependencyOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a database for this test
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	// Read and execute the pgdump.sql file
	pgdumpPath := "../../testdata/dump/issue_307_view_dependency_order/pgdump.sql"
	pgdumpContent, err := os.ReadFile(pgdumpPath)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", pgdumpPath, err)
	}

	// Execute the SQL to create the schema
	_, err = conn.ExecContext(context.Background(), string(pgdumpContent))
	if err != nil {
		t.Fatalf("Failed to execute pgdump.sql: %v", err)
	}

	// Create temp directory for multi-file output
	tmpDir := t.TempDir()
	outputPath := tmpDir + "/schema.sql"

	// Create dump configuration for multi-file mode
	config := &DumpConfig{
		Host:      host,
		Port:      port,
		DB:        dbname,
		User:      user,
		Password:  password,
		Schema:    "public",
		MultiFile: true,
		File:      outputPath,
	}

	// Execute pgschema dump in multi-file mode
	_, err = ExecuteDump(config)
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}

	// Read the main schema file to check include order
	mainContent, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("Failed to read main file: %v", err)
	}

	// Parse include directives to check view ordering
	lines := strings.Split(string(mainContent), "\n")
	var viewIncludes []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, `\i views/`) {
			viewIncludes = append(viewIncludes, trimmed)
		}
	}

	// Verify we have both view includes
	if len(viewIncludes) != 2 {
		t.Fatalf("Expected 2 view includes, got %d: %v", len(viewIncludes), viewIncludes)
	}

	// item_summary must come before dashboard because dashboard depends on item_summary
	// (even though "dashboard" sorts before "item_summary" alphabetically)
	if viewIncludes[0] != `\i views/item_summary.sql` {
		t.Errorf("Expected first view include to be item_summary (dependency), got: %s", viewIncludes[0])
	}
	if viewIncludes[1] != `\i views/dashboard.sql` {
		t.Errorf("Expected second view include to be dashboard (depends on item_summary), got: %s", viewIncludes[1])
	}
}

func TestDumpCommand_Issue323SupabaseDefaultPrivilegeFilter(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Verifies that dump filters out default privileges for roles the current
	// user is not a member of. Simulates Supabase where 'postgres' is not a
	// superuser and has no membership in 'supabase_admin'.

	conn, host, port, dbname, _, _ := sharedPG.CreateDatabase(t)

	ctx := context.Background()

	majorVersion, err := testutil.GetMajorVersion(conn)
	if err != nil {
		t.Fatalf("Failed to detect PostgreSQL version: %v", err)
	}
	testutil.ShouldSkipTest(t, t.Name(), majorVersion)

	// Create system_admin (simulating supabase_admin) and limited_user
	// (simulating the connecting postgres user). limited_user is NOT a member
	// of system_admin.
	_, err = conn.ExecContext(ctx, fmt.Sprintf(`
		CREATE ROLE system_admin;
		CREATE ROLE app_user;
		CREATE ROLE limited_user LOGIN PASSWORD 'limitedpass';
		GRANT CONNECT ON DATABASE %s TO limited_user;
		SET ROLE system_admin;
		ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO app_user;
		RESET ROLE;
	`, dbname))
	if err != nil {
		t.Fatalf("Failed to set up roles and privileges: %v", err)
	}

	// Dump as limited_user (non-superuser, not a member of system_admin).
	output, err := ExecuteDump(&DumpConfig{
		Host:     host,
		Port:     port,
		DB:       dbname,
		User:     "limited_user",
		Password: "limitedpass",
		Schema:   "public",
	})
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}

	if strings.Contains(output, "system_admin") {
		t.Errorf("Dump as limited_user should not include system_admin's default privileges\nActual output:\n%s", output)
	}
}

func runExactMatchTest(t *testing.T, testDataDir string) {
	runExactMatchTestWithContext(t, context.Background(), testDataDir)
}

func runExactMatchTestWithContext(t *testing.T, ctx context.Context, testDataDir string) {
	// Create a database for this test
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	// Detect PostgreSQL version and skip tests if needed
	majorVersion, err := testutil.GetMajorVersion(conn)
	if err != nil {
		t.Fatalf("Failed to detect PostgreSQL version: %v", err)
	}

	// Check if this test should be skipped for this PostgreSQL version
	// If skipped, ShouldSkipTest will call t.Skipf() and stop execution
	testutil.ShouldSkipTest(t, t.Name(), majorVersion)

	// Read and execute the pgdump.sql file
	pgdumpPath := fmt.Sprintf("../../testdata/dump/%s/pgdump.sql", testDataDir)
	pgdumpContent, err := os.ReadFile(pgdumpPath)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", pgdumpPath, err)
	}

	// Execute the SQL to create the schema
	_, err = conn.ExecContext(ctx, string(pgdumpContent))
	if err != nil {
		t.Fatalf("Failed to execute pgdump.sql: %v", err)
	}

	// Create dump configuration
	config := &DumpConfig{
		Host:      host,
		Port:      port,
		DB:        dbname,
		User:      user,
		Password:  password,
		Schema:    "public",
		MultiFile: false,
		File:      "",
	}

	// Execute pgschema dump
	actualOutput, err := ExecuteDump(config)
	if err != nil {
		t.Fatalf("Dump command failed: %v", err)
	}

	// Read expected output
	expectedPath := fmt.Sprintf("../../testdata/dump/%s/pgschema.sql", testDataDir)
	expectedContent, err := os.ReadFile(expectedPath)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", expectedPath, err)
	}
	expectedOutput := string(expectedContent)

	// Use shared comparison function
	compareSchemaOutputs(t, actualOutput, expectedOutput, testDataDir)
}

func runTenantSchemaTest(t *testing.T, testDataDir string) {
	// Create a database for this test
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	// Read the tenant SQL that will be loaded into all schemas
	tenantSQL, err := os.ReadFile(fmt.Sprintf("../../testdata/dump/%s/tenant.sql", testDataDir))
	if err != nil {
		t.Fatalf("Failed to read tenant.sql: %v", err)
	}

	// Load utility functions (if util.sql exists)
	utilPath := fmt.Sprintf("../../testdata/dump/%s/util.sql", testDataDir)
	if utilSQL, err := os.ReadFile(utilPath); err == nil {
		_, err = conn.Exec(string(utilSQL))
		if err != nil {
			t.Fatalf("Failed to load utility functions from util.sql: %v", err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatalf("Failed to read util.sql: %v", err)
	}

	// Create two tenant schemas (public already exists)
	schemas := []string{"public", "tenant1", "tenant2"}
	for _, schema := range schemas[1:] { // Skip public as it already exists
		_, err = conn.Exec(fmt.Sprintf("CREATE SCHEMA %s", schema))
		if err != nil {
			t.Fatalf("Failed to create schema %s: %v", schema, err)
		}
	}

	// Load the tenant SQL into all three schemas
	for _, schema := range schemas {
		// Set search path to target schema only
		quotedSchema := ir.QuoteIdentifier(schema)
		_, err = conn.Exec(fmt.Sprintf("SET search_path TO %s", quotedSchema))
		if err != nil {
			t.Fatalf("Failed to set search path to %s: %v", schema, err)
		}

		// Execute the SQL - objects will be created in the target schema
		_, err = conn.Exec(string(tenantSQL))
		if err != nil {
			t.Fatalf("Failed to load SQL into schema %s: %v", schema, err)
		}
	}

	// Dump all three schemas using pgschema dump command
	var dumps []string
	for _, schemaName := range schemas {
		// Create dump configuration for this schema
		config := &DumpConfig{
			Host:      host,
			Port:      port,
			DB:        dbname,
			User:      user,
			Password:  password,
			Schema:    schemaName,
			MultiFile: false,
			File:      "",
		}

		// Execute pgschema dump
		actualOutput, err := ExecuteDump(config)
		if err != nil {
			t.Fatalf("Dump command failed for schema %s: %v", schemaName, err)
		}
		dumps = append(dumps, actualOutput)
	}

	// Read expected output
	expectedBytes, err := os.ReadFile(fmt.Sprintf("../../testdata/dump/%s/pgschema.sql", testDataDir))
	if err != nil {
		t.Fatalf("Failed to read expected output: %v", err)
	}
	expected := string(expectedBytes)

	// Compare all dumps against expected output
	for i, dump := range dumps {
		schemaName := schemas[i]

		// Use shared comparison function
		compareSchemaOutputs(t, dump, expected, fmt.Sprintf("%s_%s", testDataDir, schemaName))
	}

	// Also compare all dumps with each other - they should be identical
	for i := 1; i < len(dumps); i++ {
		compareSchemaOutputs(t, dumps[0], dumps[i], fmt.Sprintf("%s_%s_vs_%s", testDataDir, schemas[0], schemas[i]))
	}
}

// tzOffsetRe matches timezone offsets (e.g. -08, +00, +05:30) at the end of
// quoted timestamp literals inside partition bound expressions. pg_get_expr
// returns machine-local offsets, so we normalize them for cross-platform comparison.
var tzOffsetRe = regexp.MustCompile(`(\d{2}:\d{2}:\d{2})[-+]\d{2}(:\d{2})?`)

// normalizeSchemaOutput removes version-specific lines and normalizes
// timezone offsets in partition bounds for cross-platform comparison.
func normalizeSchemaOutput(output string) string {
	lines := strings.Split(output, "\n")
	var normalizedLines []string

	for _, line := range lines {
		// Skip version-related lines
		if strings.Contains(line, "-- Dumped by pgschema version") ||
			strings.Contains(line, "-- Dumped from database version") {
			continue
		}
		if strings.Contains(line, "PARTITION OF") || strings.Contains(line, "FOR VALUES") {
			line = tzOffsetRe.ReplaceAllString(line, "${1}+00")
		}
		normalizedLines = append(normalizedLines, line)
	}

	return strings.Join(normalizedLines, "\n")
}

// compareSchemaOutputs compares actual and expected schema outputs
func compareSchemaOutputs(t *testing.T, actualOutput, expectedOutput string, testName string) {
	// Normalize both outputs to ignore version differences
	normalizedActual := normalizeSchemaOutput(actualOutput)
	normalizedExpected := normalizeSchemaOutput(expectedOutput)

	// Compare the normalized outputs
	if normalizedActual != normalizedExpected {
		t.Errorf("Output does not match for %s", testName)
		t.Logf("Total lines - Actual: %d, Expected: %d", len(strings.Split(actualOutput, "\n")), len(strings.Split(expectedOutput, "\n")))

		// Write actual output to file for debugging only when test fails
		actualFilename := fmt.Sprintf("%s_actual.sql", testName)
		os.WriteFile(actualFilename, []byte(actualOutput), 0644)

		expectedFilename := fmt.Sprintf("%s_expected.sql", testName)
		os.WriteFile(expectedFilename, []byte(expectedOutput), 0644)
		t.Logf("Outputs written to %s and %s for debugging", actualFilename, expectedFilename)

		// Find and show first difference
		actualLines := strings.Split(normalizedActual, "\n")
		expectedLines := strings.Split(normalizedExpected, "\n")

		for i := 0; i < len(actualLines) && i < len(expectedLines); i++ {
			if actualLines[i] != expectedLines[i] {
				t.Errorf("First difference at line %d:\nActual:   %s\nExpected: %s",
					i+1, actualLines[i], expectedLines[i])
				break
			}
		}

		if len(actualLines) != len(expectedLines) {
			t.Errorf("Different number of lines - Actual: %d, Expected: %d",
				len(actualLines), len(expectedLines))
		}
	}
}

// TestDumpCommand_CrossSchemaPartitions dumps a hierarchy whose partitions sit
// in another schema. Each schema's dump must succeed on its own, and replaying
// the parent schema's dump and then the partitions' must rebuild the catalog:
// every index valid, every partition index attached, and both dumps unchanged.
func TestDumpCommand_CrossSchemaPartitions(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	setup, err := os.ReadFile("../../testdata/dump/cross_schema_partitions/setup.sql")
	if err != nil {
		t.Fatal(err)
	}
	schemas := []string{"app", "app_parts"}
	dumpAll := func(host string, port int, dbname, user, password string) []string {
		var dumps []string
		for _, schema := range schemas {
			output, err := ExecuteDump(&DumpConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password, Schema: schema,
			})
			if err != nil {
				t.Fatalf("Dump of schema %s failed: %v", schema, err)
			}
			dumps = append(dumps, output)
		}
		return dumps
	}

	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)
	if _, err := conn.Exec(string(setup)); err != nil {
		t.Fatalf("Failed to execute setup.sql: %v", err)
	}
	original := dumpAll(host, port, dbname, user, password)
	if strings.Contains(original[0], "ATTACH PARTITION app_parts.") {
		t.Fatalf("Schema app attaches indexes of schema app_parts:\n%s", original[0])
	}

	replay, rHost, rPort, rDB, rUser, rPassword := sharedPG.CreateDatabase(t)
	for i, schema := range schemas {
		statements := fmt.Sprintf("CREATE SCHEMA %s; SET search_path TO %s;\n%s", schema, schema, original[i])
		if _, err := replay.Exec(statements); err != nil {
			t.Fatalf("Replaying the dump of schema %s failed: %v\n%s", schema, err, original[i])
		}
	}
	if _, err := replay.Exec("RESET search_path"); err != nil {
		t.Fatal(err)
	}

	// Each index of app.events has one attached index per partition.
	var invalid, unattached int
	err = replay.QueryRow(`
		SELECT
			(SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname IN ('app', 'app_parts') AND NOT i.indisvalid),
			(SELECT count(*) FROM pg_index pi
				CROSS JOIN pg_inherits pt
				WHERE pi.indrelid = 'app.events'::regclass AND pt.inhparent = 'app.events'::regclass
				AND NOT EXISTS (
					SELECT FROM pg_inherits ii JOIN pg_index ci ON ci.indexrelid = ii.inhrelid
					WHERE ii.inhparent = pi.indexrelid AND ci.indrelid = pt.inhrelid))`,
	).Scan(&invalid, &unattached)
	if err != nil {
		t.Fatal(err)
	}
	if invalid != 0 || unattached != 0 {
		t.Fatalf("Replay left %d invalid indexes and %d partitions without an attached index", invalid, unattached)
	}

	for i, dump := range dumpAll(rHost, rPort, rDB, rUser, rPassword) {
		compareSchemaOutputs(t, dump, original[i], "cross_schema_partitions_"+schemas[i])
	}
}
