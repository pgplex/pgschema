package dump

// Dump Integration Tests
// These tests verify the entire dump workflow: they load a schema into a database,
// dump it, and compare the output with what is expected.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

const fixtureRoot = "../../testdata/dump"

// loadFixture runs a SQL file of testdata/dump in the database.
func loadFixture(t *testing.T, db *testutil.Database, path string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(fixtureRoot, path))
	require.NoError(t, err)
	db.Exec(t, string(content))
}

// configFor returns the settings to dump a schema of the database.
func configFor(db *testutil.Database, schema string) *DumpConfig {
	return &DumpConfig{Host: db.Host, Port: db.Port, DB: db.Name, User: db.User, Password: db.Password, Schema: schema}
}

// dumpSchema returns the single-file dump of a schema.
func dumpSchema(t *testing.T, db *testutil.Database, schema string) string {
	t.Helper()
	output, err := ExecuteDump(configFor(db, schema))
	require.NoError(t, err)
	return output
}

// TestDumpFixtures runs every directory of testdata/dump that has a pgdump.sql
// and a pgschema.sql: it loads the first and expects the dump to be the second.
// To run one: go test ./cmd/dump -run TestDumpFixtures/employee
func TestDumpFixtures(t *testing.T) {
	expectedFiles, err := filepath.Glob(filepath.Join(fixtureRoot, "*", "pgschema.sql"))
	require.NoError(t, err)
	require.NotEmpty(t, expectedFiles)
	for _, expectedFile := range expectedFiles {
		dir := filepath.Dir(expectedFile)
		if _, err := os.Stat(filepath.Join(dir, "pgdump.sql")); os.IsNotExist(err) {
			continue // it has a test of its own
		}
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			db := sharedPG.NewDatabase(t)
			majorVersion, err := testutil.GetMajorVersion(db.Conn)
			require.NoError(t, err)
			testutil.ShouldSkipTest(t, t.Name(), majorVersion)

			loadFixture(t, db, name+"/pgdump.sql")
			expected, err := os.ReadFile(expectedFile)
			require.NoError(t, err)
			compareSchemaOutputs(t, dumpSchema(t, db, "public"), string(expected), name)
		})
	}
}

// TestDumpCommand_TenantSchemas loads the same objects into three schemas, whose
// dumps must be identical.
func TestDumpCommand_TenantSchemas(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	loadFixture(t, db, "tenant/util.sql")
	expected, err := os.ReadFile(filepath.Join(fixtureRoot, "tenant/pgschema.sql"))
	require.NoError(t, err)

	db.Exec(t, "CREATE SCHEMA tenant1; CREATE SCHEMA tenant2;")
	for _, schema := range []string{"public", "tenant1", "tenant2"} {
		db.Exec(t, "SET search_path TO "+schema)
		loadFixture(t, db, "tenant/tenant.sql")
	}
	for _, schema := range []string{"public", "tenant1", "tenant2"} {
		compareSchemaOutputs(t, dumpSchema(t, db, schema), string(expected), "tenant_"+schema)
	}
}

func TestDumpCommand_Issue789DomainNotValid(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	runExactMatchTest(t, "issue_789_domain_not_valid")
}

// Reproduces a bug where a column declared as `name` is dumped as `char[]`.
// The inspector classifies any base type with pg_type.typelem <> 0 as an array,
// but the `name` type has typelem = 18 (the OID of "char") despite not being an array.
func TestDumpCommand_NameTypeNotDumpedAsCharArray(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	db.Exec(t, "CREATE TABLE pgschema_name_repro (n name);")
	output := dumpSchema(t, db, "public")
	require.NotContains(t, output, "char[]")
	require.Contains(t, output, "n name")
}

// Two schemas have a table of the same name, each with its own comments.
func TestDumpCommand_Issue318CrossSchemaComment(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	loadFixture(t, db, "issue_318_cross_schema_comment/setup.sql")
	for schema, title := range map[string]string{"alpha": "Alpha", "beta": "Beta"} {
		output := dumpSchema(t, db, schema)
		require.Contains(t, output, "COMMENT ON TABLE account IS '"+title+" account table';")
		require.Contains(t, output, "COMMENT ON COLUMN account.name IS '"+title+" account name';")
	}
}

// Policies of schema app call functions of schema auth, which is on the
// database's search_path as on Supabase. That made pg_get_expr leave out the
// qualifier, and applying the dump failed with "function uid() does not exist".
func TestDumpCommand_Issue427PolicyQualifiedFunction(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	loadFixture(t, db, "issue_427_policy_qualified_function/setup.sql")
	db.Exec(t, `ALTER DATABASE `+ir.QuoteIdentifier(db.Name)+` SET search_path TO "$user", public, auth`)
	output := dumpSchema(t, db, "app")
	require.Contains(t, output, "auth.uid()")
	require.Contains(t, output, "auth.role()")
}

// The view dashboard depends on item_summary, which sorts after it by name.
func TestDumpCommand_Issue307MultiFileViewDependencyOrder(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	loadFixture(t, db, "issue_307_view_dependency_order/pgdump.sql")
	config := configFor(db, "public")
	config.MultiFile, config.File = true, filepath.Join(t.TempDir(), "schema.sql")
	_, err := ExecuteDump(config)
	require.NoError(t, err)

	mainContent, err := os.ReadFile(config.File)
	require.NoError(t, err)
	var viewIncludes []string
	for _, line := range strings.Split(string(mainContent), "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, `\i views/`) {
			viewIncludes = append(viewIncludes, line)
		}
	}
	require.Equal(t, []string{`\i views/item_summary.sql`, `\i views/dashboard.sql`}, viewIncludes)
}

// Dump leaves out the default privileges of roles the current user is not a
// member of. On Supabase, postgres is not a superuser and no member of
// supabase_admin.
func TestDumpCommand_Issue323SupabaseDefaultPrivilegeFilter(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	majorVersion, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	testutil.ShouldSkipTest(t, t.Name(), majorVersion)

	db.Exec(t, fmt.Sprintf(`
		CREATE ROLE system_admin;
		CREATE ROLE app_user;
		CREATE ROLE limited_user LOGIN PASSWORD 'limitedpass';
		GRANT CONNECT ON DATABASE %s TO limited_user;
		SET ROLE system_admin;
		ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO app_user;
		RESET ROLE;
	`, db.Name))
	db.User, db.Password = "limited_user", "limitedpass"
	require.NotContains(t, dumpSchema(t, db, "public"), "system_admin")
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
	schemas := []string{"app", "app_parts"}
	dumpAll := func(db *testutil.Database) []string {
		var dumps []string
		for _, schema := range schemas {
			dumps = append(dumps, dumpSchema(t, db, schema))
		}
		return dumps
	}

	db := sharedPG.NewDatabase(t)
	loadFixture(t, db, "cross_schema_partitions/setup.sql")
	original := dumpAll(db)
	if strings.Contains(original[0], "ATTACH PARTITION app_parts.") {
		t.Fatalf("Schema app attaches indexes of schema app_parts:\n%s", original[0])
	}

	replay := sharedPG.NewDatabase(t)
	for i, schema := range schemas {
		replay.Exec(t, fmt.Sprintf("CREATE SCHEMA %s; SET search_path TO %s;\n%s", schema, schema, original[i]))
	}
	replay.Exec(t, "RESET search_path")

	// Each index of app.events has one attached index per partition.
	var invalid, unattached int
	err := replay.Conn.QueryRow(`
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

	for i, dump := range dumpAll(replay) {
		compareSchemaOutputs(t, dump, original[i], "cross_schema_partitions_"+schemas[i])
	}
}
