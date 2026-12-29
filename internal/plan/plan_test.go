package plan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
)

// sharedTestPostgres is the shared embedded postgres instance for all tests in this package
var sharedTestPostgres *postgres.EmbeddedPostgres

// TestMain sets up shared resources for all tests in this package
func TestMain(m *testing.M) {
	// Create shared embedded postgres for all tests to dramatically improve performance
	sharedTestPostgres = testutil.SetupPostgres(nil)
	defer sharedTestPostgres.Stop()

	m.Run()
}

// discoverTestDataVersions discovers available test data versions in the testdata directory
func discoverTestDataVersions(testdataDir string) ([]string, error) {
	entries, err := os.ReadDir(testdataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read testdata directory: %w", err)
	}
	var versions []string
	for _, entry := range entries {
		if entry.IsDir() {
			// Check if the directory contains a plan.json file
			planFile := filepath.Join(testdataDir, entry.Name(), "plan.json")
			if _, err := os.Stat(planFile); err == nil {
				versions = append(versions, entry.Name())
			}
		}
	}
	// Sort versions to ensure deterministic test execution order
	sort.Strings(versions)
	return versions, nil
}

// parseSQL is a helper function to convert SQL string to IR for tests
// Uses embedded PostgreSQL to ensure tests use the same code path as production
func parseSQL(t *testing.T, sql string) *ir.IR {
	t.Helper()
	return testutil.ParseSQLToIR(t, sharedTestPostgres, sql, "public")
}

func TestPlanSummary(t *testing.T) {
	oldSQL := `CREATE TABLE users (
		id integer NOT NULL
	);`

	newSQL := `CREATE TABLE users (
		id integer NOT NULL,
		name text NOT NULL
	);
	CREATE TABLE posts (
		id integer NOT NULL,
		title text NOT NULL
	);`

	oldIR := parseSQL(t, oldSQL)
	newIR := parseSQL(t, newSQL)
	diffs := diff.GenerateMigration(oldIR, newIR, "public")

	plan := NewPlan(diffs, 18, nil)
	summary := plan.HumanColored(false)

	// Debug: print the summary to see what it looks like
	t.Logf("Summary output:\n%s", summary)

	if !strings.Contains(summary, "1 to add") {
		t.Error("Summary should mention 1 resource to add")
	}

	if !strings.Contains(summary, "1 to modify") {
		t.Error("Summary should mention 1 resource to modify")
	}

	// The colored output doesn't show "0 to drop" when there are no drops
	if strings.Contains(summary, "to drop") && !strings.Contains(summary, "1 to add, 1 to modify") {
		t.Error("Summary should not mention drops when there are none")
	}
}

func TestStepTransactionEligibility(t *testing.T) {
	// Eligibility comes from the statement, including when the SQL is ambiguous.
	p := NewPlan([]diff.Diff{{
		Type:      diff.DiffTypeTable,
		Operation: diff.DiffOperationAlter,
		Statements: []diff.SQLStatement{
			{SQL: "SELECT 'CONCURRENTLY';", CanRunInTransaction: true},
			{SQL: "VACUUM orders;", CanRunInTransaction: false},
		},
	}}, 0, nil)
	data, err := p.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := FromJSON([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	var got []*bool
	for _, group := range loaded.Groups {
		for _, step := range group.Steps {
			got = append(got, step.CanRunInTransaction)
		}
	}
	if d := cmp.Diff([]*bool{new(true), new(false)}, got); d != "" {
		t.Errorf("transaction eligibility (-want +got):\n%s", d)
	}
	const want = "SELECT 'CONCURRENTLY';\n\n-- pgschema:can_run_in_transaction=false\nVACUUM orders;\n"
	if got := loaded.ToSQL(SQLFormatRaw); got != want {
		t.Errorf("unexpected SQL (-want +got):\n%s", cmp.Diff(want, got))
	}
}

func TestLegacyStepTransactionEligibility(t *testing.T) {
	p, err := FromJSON([]byte(`{"groups":[{"steps":[{"sql":"SELECT 1;"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data, "can_run_in_transaction") {
		t.Errorf("legacy plan gained transaction metadata: %s", data)
	}
	if sql := p.ToSQL(SQLFormatRaw); sql != "SELECT 1;\n" {
		t.Errorf("unexpected SQL for legacy plan: %s", sql)
	}
}

func TestPlanJSONRoundTrip(t *testing.T) {
	testDataDir := "../../testdata/diff/migrate"

	// Discover available test data versions dynamically
	versions, err := discoverTestDataVersions(testDataDir)
	if err != nil {
		t.Fatalf("Failed to discover test data versions: %v", err)
	}

	if len(versions) == 0 {
		t.Skip("No test data versions found")
	}

	for _, version := range versions {
		t.Run(fmt.Sprintf("version_%s", version), func(t *testing.T) {
			planFilePath := filepath.Join(testDataDir, version, "plan.json")

			// Read the original plan.json file
			originalJSON, err := os.ReadFile(planFilePath)
			if err != nil {
				t.Fatalf("Failed to read %s: %v", planFilePath, err)
			}

			// First FromJSON: Load plan from JSON
			plan1, err := FromJSON(originalJSON)
			if err != nil {
				t.Fatalf("Failed to parse JSON from %s: %v", planFilePath, err)
			}

			// Check if original JSON has source fields to determine debug mode
			hasSourceFields := strings.Contains(string(originalJSON), `"source":`)

			// First ToJSON: Convert plan back to JSON with same debug mode as original
			json1, err := plan1.ToJSONWithDebug(hasSourceFields)
			if err != nil {
				t.Fatalf("Failed to convert plan to JSON (first): %v", err)
			}

			// Compare original JSON with first round-trip JSON
			// Parse both JSON strings into maps to compare structure
			var originalMap, roundTripMap map[string]interface{}
			if err := json.Unmarshal(originalJSON, &originalMap); err != nil {
				t.Fatalf("Failed to unmarshal original JSON: %v", err)
			}
			if err := json.Unmarshal([]byte(json1), &roundTripMap); err != nil {
				t.Fatalf("Failed to unmarshal round-trip JSON: %v", err)
			}

			// Use go-cmp to show detailed differences
			if diff := cmp.Diff(originalMap, roundTripMap); diff != "" {
				t.Errorf("JSON round-trip failed for %s: mismatch (-original +roundtrip):\n%s", version, diff)
			}

			// Second round-trip: FromJSON -> ToJSON again
			// This should produce identical string output
			plan2, err := FromJSON([]byte(json1))
			if err != nil {
				t.Fatalf("Failed to parse JSON from round-trip: %v", err)
			}

			json2, err := plan2.ToJSONWithDebug(hasSourceFields)
			if err != nil {
				t.Fatalf("Failed to convert plan to JSON (second): %v", err)
			}

			// After first round-trip, subsequent round-trips should produce identical strings
			if json1 != json2 {
				t.Errorf("JSON not stable after first round-trip for %s", version)
				t.Logf("First round-trip length: %d", len(json1))
				t.Logf("Second round-trip length: %d", len(json2))

				// Show structural differences if any
				var map1, map2 map[string]interface{}
				json.Unmarshal([]byte(json1), &map1)
				json.Unmarshal([]byte(json2), &map2)
				if diff := cmp.Diff(map1, map2); diff != "" {
					t.Errorf("Structural difference in second round-trip (-first +second):\n%s", diff)
				}
			}
		})
	}
}

func TestPlanNoChanges(t *testing.T) {
	sql := `CREATE TABLE users (
                id integer NOT NULL
        );`

	oldIR := parseSQL(t, sql)
	newIR := parseSQL(t, sql)
	diffs := diff.GenerateMigration(oldIR, newIR, "public")

	plan := NewPlan(diffs, 18, nil)
	summary := strings.TrimSpace(plan.HumanColored(false))

	if summary != "No changes detected." {
		t.Errorf("expected %q, got %q", "No changes detected.", summary)
	}
}

func TestPlanJSONLoadedSummary(t *testing.T) {
	// Test that plans loaded from JSON can generate summaries using Steps metadata

	// Create a plan with steps that have metadata
	originalPlan := &Plan{
		Version:         "1.0.0",
		PgschemaVersion: "1.0.0",
		CreatedAt:       time.Unix(0, 0).UTC(),
		Groups: []ExecutionGroup{
			{
				Steps: []Step{
					{
						SQL:       "CREATE TABLE users (id serial primary key);",
						Type:      "table",
						Operation: "create",
						Path:      "public.users",
					},
					{
						SQL:       "ALTER TABLE posts ADD COLUMN title text;",
						Type:      "table.column",
						Operation: "create",
						Path:      "public.posts.title",
					},
				},
			},
		},
	}

	// Serialize to JSON (without SourceDiffs)
	jsonData, err := originalPlan.ToJSON()
	if err != nil {
		t.Fatalf("Failed to serialize plan to JSON: %v", err)
	}

	// Load plan from JSON
	loadedPlan, err := FromJSON([]byte(jsonData))
	if err != nil {
		t.Fatalf("Failed to load plan from JSON: %v", err)
	}

	// Verify SourceDiffs is empty (as expected for JSON-loaded plans)
	if len(loadedPlan.SourceDiffs) != 0 {
		t.Errorf("Expected empty SourceDiffs, got %d", len(loadedPlan.SourceDiffs))
	}

	// Generate summary - this should work using Steps metadata
	summary := loadedPlan.HumanColored(false)

	// Verify summary contains expected information
	if !strings.Contains(summary, "1 to add") {
		t.Error("Summary should mention 1 resource to add")
	}

	if !strings.Contains(summary, "Tables:") {
		t.Error("Summary should contain Tables section")
	}

	if !strings.Contains(summary, "users") {
		t.Error("Summary should mention users table")
	}

	if strings.Contains(summary, "No changes detected") {
		t.Error("Summary should not say \"No changes detected\" when there are changes")
	}
}

func TestPlanDebugJSONRoundTrip(t *testing.T) {
	// Issue #305: Plans generated with --debug produce JSON that cannot be
	// deserialized by FromJSON() because the Diff.Source field is a Go interface
	// (DiffSource) that json.Unmarshal cannot reconstruct.
	oldSQL := `CREATE TABLE users (
		id integer NOT NULL
	);`

	newSQL := `CREATE TABLE users (
		id integer NOT NULL,
		name text NOT NULL
	);
	CREATE TABLE posts (
		id integer NOT NULL,
		title text NOT NULL
	);`

	oldIR := parseSQL(t, oldSQL)
	newIR := parseSQL(t, newSQL)
	diffs := diff.GenerateMigration(oldIR, newIR, "public")

	p := NewPlan(diffs, 18, nil)

	// Serialize with debug mode (includes SourceDiffs; Diff.Source is excluded via json:"-")
	debugJSON, err := p.ToJSONWithDebug(true)
	if err != nil {
		t.Fatalf("Failed to serialize plan with debug: %v", err)
	}

	// Deserialize - this should succeed
	loaded, err := FromJSON([]byte(debugJSON))
	if err != nil {
		t.Fatalf("Failed to deserialize debug plan JSON: %v", err)
	}

	// Verify debug mode actually included SourceDiffs
	if len(loaded.SourceDiffs) == 0 {
		t.Error("Debug plan should include SourceDiffs")
	}

	// Verify the loaded plan has valid groups and steps
	if len(loaded.Groups) == 0 {
		t.Error("Loaded plan should have at least one execution group")
	}

	// Re-serialize without debug and verify round-trip stability
	normalJSON, err := loaded.ToJSON()
	if err != nil {
		t.Fatalf("Failed to re-serialize loaded plan: %v", err)
	}

	loaded2, err := FromJSON([]byte(normalJSON))
	if err != nil {
		t.Fatalf("Failed to deserialize re-serialized plan: %v", err)
	}

	if len(loaded2.Groups) != len(loaded.Groups) {
		t.Errorf("Group count mismatch: got %d, want %d", len(loaded2.Groups), len(loaded.Groups))
	}
}

// TestPartitionedParentIndexRewrite verifies that index rewrites on partitioned
// parents fall back to the canonical synchronous DDL instead of emitting
// CREATE INDEX CONCURRENTLY, which PostgreSQL rejects with SQLSTATE 0A000 (#418).
func TestPartitionedParentIndexRewrite(t *testing.T) {
	regular := &ir.Index{Schema: "public", Table: "events", Name: "events_idx",
		Type: ir.IndexTypeRegular, Columns: []*ir.IndexColumn{{Name: "occurred"}}}
	partitioned := *regular
	partitioned.IsPartitioned = true

	// CREATE path
	if steps := generateIndexRewrite(&partitioned); steps != nil {
		t.Errorf("generateIndexRewrite on partitioned parent: got %d steps, want nil (synchronous fallback)", len(steps))
	}
	if steps := generateIndexRewrite(regular); len(steps) == 0 {
		t.Error("generateIndexRewrite on regular table: want concurrent rewrite steps, got nil")
	} else if !strings.Contains(steps[0].SQL, "CONCURRENTLY") {
		t.Errorf("generateIndexRewrite on regular table: expected CONCURRENTLY, got %q", steps[0].SQL)
	}

	// ALTER/replacement path (source is new index)
	if steps := generateIndexChangeRewriteFromIndex(&partitioned); steps != nil {
		t.Errorf("generateIndexChangeRewriteFromIndex on partitioned parent: got %d steps, want nil", len(steps))
	}
	if steps := generateIndexChangeRewriteFromIndex(regular); len(steps) == 0 {
		t.Error("generateIndexChangeRewriteFromIndex on regular table: want rewrite steps, got nil")
	}

	// ALTER/replacement path (source is IndexDiff)
	partDiff := &diff.IndexDiff{Old: &partitioned, New: &partitioned}
	if steps := generateIndexChangeRewrite(partDiff); steps != nil {
		t.Errorf("generateIndexChangeRewrite on partitioned parent: got %d steps, want nil", len(steps))
	}
	regDiff := &diff.IndexDiff{Old: regular, New: regular}
	if steps := generateIndexChangeRewrite(regDiff); len(steps) == 0 {
		t.Error("generateIndexChangeRewrite on regular table: want rewrite steps, got nil")
	}
}

// TestNonTableDisplayName verifies the name the summary lists for privilege
// paths. A routine signature can contain dots of its own (a schema-qualified
// argument type), which must not be mistaken for path separators.
func TestNonTableDisplayName(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{"revoked default, qualified argument type", "revoked_default.FUNCTION.nc_core(nm public.name)", "nc_core(nm public.name)"},
		{"revoked default, several qualified types", "revoked_default.FUNCTION.merge_tags(a extensions.hstore, b extensions.hstore)", "merge_tags(a extensions.hstore, b extensions.hstore)"},
		{"revoked default, procedure", "revoked_default.PROCEDURE.nc_rename(nm public.name)", "nc_rename(nm public.name)"},
		{"revoked default, unqualified types", "revoked_default.FUNCTION.auth_lookup_account_by_email(input_email text)", "auth_lookup_account_by_email(input_email text)"},
		{"revoked default, no arguments", "revoked_default.FUNCTION.refresh()", "refresh()"},
		{"revoked default, type", "revoked_default.TYPE.short_code", "short_code"},
		{"privilege, qualified argument type", "privileges.FUNCTION.nc_core(nm public.name).api_role", "api_role"},
		{"privilege, procedure with qualified type", "privileges.PROCEDURE.nc_rename(nm extensions.hstore).api_role", "api_role"},
		{"privilege, table", "privileges.TABLE.users.app_reader", "app_reader"},
		{"default privilege", "default_privileges.testuser.TABLES.app_user", "app_user"},
		{"function", "public.nc_core", "nc_core"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nonTableDisplayName(tt.path); got != tt.want {
				t.Errorf("nonTableDisplayName(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// TestPlanSummaryRevokedDefaultPrivilegeSignature verifies that the summary
// lists the whole routine signature of a revoked default privilege, not the
// text after the last dot of a schema-qualified argument type.
func TestPlanSummaryRevokedDefaultPrivilegeSignature(t *testing.T) {
	diffs := []diff.Diff{
		{
			Statements: []diff.SQLStatement{{SQL: "REVOKE EXECUTE ON FUNCTION nc_core(nm public.name) FROM PUBLIC;", CanRunInTransaction: true}},
			Type:       diff.DiffTypeRevokedDefaultPrivilege,
			Operation:  diff.DiffOperationCreate,
			Path:       "revoked_default.FUNCTION.nc_core(nm public.name)",
		},
		{
			Statements: []diff.SQLStatement{{SQL: "GRANT EXECUTE ON FUNCTION nc_core(nm public.name) TO api_role;", CanRunInTransaction: true}},
			Type:       diff.DiffTypePrivilege,
			Operation:  diff.DiffOperationCreate,
			Path:       "privileges.FUNCTION.nc_core(nm public.name).api_role",
		},
	}

	summary := NewPlan(diffs, 18, nil).HumanColored(false)

	for _, want := range []string{
		"Revoked default privileges:\n  + nc_core(nm public.name)\n",
		"Privileges:\n  + api_role\n",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary is missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "+ name)") {
		t.Errorf("summary lists a truncated signature:\n%s", summary)
	}
}

// rowTestTable builds a table listed under [data] with text columns, the
// first of which is the primary key. A nil value is NULL.
func rowTestTable(name string, columns []string, rows ...[]*string) *ir.Table {
	table := &ir.Table{
		Schema:      "public",
		Name:        name,
		Constraints: map[string]*ir.Constraint{},
		Indexes:     map[string]*ir.Index{},
		DataManaged: true,
		Rows:        []*ir.Row{},
	}
	for i, column := range columns {
		table.Columns = append(table.Columns, &ir.Column{Name: column, DataType: "text", IsNullable: i > 0, Position: i + 1})
	}
	table.Constraints[name+"_pkey"] = &ir.Constraint{
		Schema: "public", Table: name, Name: name + "_pkey", Type: ir.ConstraintTypePrimaryKey,
		Columns: []*ir.ConstraintColumn{{Name: columns[0], Position: 1}},
	}
	for _, values := range rows {
		table.Rows = append(table.Rows, &ir.Row{Values: values})
	}
	return table
}

// rowTestPlan plans the row changes that take the current tables to the
// desired ones.
func rowTestPlan(t *testing.T, current, desired []*ir.Table) *Plan {
	t.Helper()
	state := func(tables []*ir.Table) *ir.IR {
		schemaIR := ir.NewIR()
		for _, table := range tables {
			schemaIR.GetOrCreateSchema(table.Schema).SetTable(table.Name, table)
		}
		return schemaIR
	}
	diffs, err := diff.GenerateMigrationForTarget(state(current), state(desired), "public", 18)
	if err != nil {
		t.Fatal(err)
	}
	return NewPlan(diffs, 18, nil)
}

func rowValues(values ...string) []*string {
	row := make([]*string, len(values))
	for i := range values {
		row[i] = &values[i]
	}
	return row
}

// planListing returns the human plan up to the SQL section.
func planListing(t *testing.T, p *Plan) string {
	t.Helper()
	listing, _, found := strings.Cut(p.HumanColored(false), "SQL to be executed:")
	if !found {
		t.Fatalf("the plan has no SQL section:\n%s", p.HumanColored(false))
	}
	return listing
}

// reloaded writes the plan as JSON, as plan --output-json does, and reads it
// back, as apply --plan does.
func reloaded(t *testing.T, p *Plan) *Plan {
	t.Helper()
	encoded, err := p.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := FromJSON([]byte(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.SourceDiffs) != 0 {
		t.Fatal("a plan read from JSON has no source diffs")
	}
	return loaded
}

// Rows are listed under their table by key, a modified row with the old and
// the new value of every column its UPDATE sets, and counted on a line of
// their own: the table they belong to is one modified table, however many of
// its rows change.
func TestRowChanges_ListedWithOldAndNewValues(t *testing.T) {
	columns := []string{"code", "name"}
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", columns, rowValues("CI", "Ivory Coast"), rowValues("NZ", "New Zealand"))},
		[]*ir.Table{rowTestTable("country", columns, rowValues("NZ", "Aotearoa New Zealand"), rowValues("FR", "France"))},
	)

	want := `Plan: 1 to modify.

Summary by type:
  tables: 1 to modify
  rows: 1 to add, 1 to modify, 1 to drop

Tables:
  ~ country
    - CI (row)
    + FR (row)
    ~ NZ (row)
        name: 'New Zealand' → 'Aotearoa New Zealand'

SQL to be executed:
--------------------------------------------------

INSERT INTO country (code, name) VALUES ('FR', 'France');

UPDATE country SET name = 'Aotearoa New Zealand' WHERE code = 'NZ';

DELETE FROM country WHERE code = 'CI';
`
	if got := p.HumanColored(false); got != want {
		t.Errorf("human plan:\n%s\nwant:\n%s", got, want)
	}
	if got := reloaded(t, p).HumanColored(false); got != want {
		t.Errorf("human plan read back from JSON:\n%s\nwant:\n%s", got, want)
	}
}

// The summary line leaves out what the plan has none of, as the other lines do.
func TestRowChanges_SummaryOmitsZeroCounts(t *testing.T) {
	columns := []string{"code", "name"}
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", columns, rowValues("NZ", "New Zealand"))},
		[]*ir.Table{rowTestTable("country", columns, rowValues("NZ", "New Zealand"), rowValues("FR", "France"), rowValues("IL", "Israel"))},
	)
	for _, listing := range []string{planListing(t, p), planListing(t, reloaded(t, p))} {
		if !strings.Contains(listing, "\n  tables: 1 to modify\n  rows: 2 to add\n\n") {
			t.Errorf("summary:\n%s", listing)
		}
	}
}

// Values print as the literals of the statements, so NULL, the empty string
// and the string 'NULL' are three different things, in a plan read back from
// JSON too.
func TestRowChanges_NullAndEmptyString(t *testing.T) {
	columns := []string{"code", "region"}
	null := []*string{nil}
	row := func(code string, region []*string) []*string { return append(rowValues(code), region...) }
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", columns, row("A", null), row("B", rowValues("")), row("C", rowValues("NULL")), row("D", null))},
		[]*ir.Table{rowTestTable("country", columns, row("A", rowValues("")), row("B", null), row("C", null), row("D", rowValues("NULL")))},
	)
	want := `Tables:
  ~ country
    ~ A (row)
        region: NULL → ''
    ~ B (row)
        region: '' → NULL
    ~ C (row)
        region: 'NULL' → NULL
    ~ D (row)
        region: NULL → 'NULL'

`
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); !strings.HasSuffix(listing, want) {
			t.Errorf("%s:\n%s\nwant it to end with:\n%s", name, listing, want)
		}
	}
}

// A long value is cut in the listing, never inside a character, and is whole
// in the statement below it.
func TestRowChanges_LongValueIsCut(t *testing.T) {
	columns := []string{"code", "note"}
	// 100 two-byte characters: the literal is 102 characters long.
	long := strings.Repeat("é", 100)
	// The literal of this one is exactly 80 characters long, and is not cut.
	fits := strings.Repeat("x", 78)
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", columns, rowValues("A", "short"), rowValues("B", long), rowValues("C", "short"))},
		[]*ir.Table{rowTestTable("country", columns, rowValues("A", long), rowValues("B", "short"), rowValues("C", fits))},
	)
	cut := "'" + strings.Repeat("é", 78) + "…"
	want := `Tables:
  ~ country
    ~ A (row)
        note: 'short' → ` + cut + `
    ~ B (row)
        note: ` + cut + ` → 'short'
    ~ C (row)
        note: 'short' → '` + fits + `'

`
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); !strings.HasSuffix(listing, want) {
			t.Errorf("%s:\n%s\nwant it to end with:\n%s", name, listing, want)
		}
		if human := plan.HumanColored(false); !strings.Contains(human, "UPDATE country SET note = '"+long+"' WHERE code = 'A';") {
			t.Errorf("%s: the statement must hold the whole value:\n%s", name, human)
		}
	}
	if got := len([]rune(cut)); got != 80 {
		t.Fatalf("the cut value is %d characters long, want 80", got)
	}
}

// A column that the plan adds has no value in the database yet, so its line
// has only the value that is written.
func TestRowChanges_AddedColumnHasNoOldValue(t *testing.T) {
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", []string{"code", "name"}, rowValues("AU", "Australia"), rowValues("NZ", "New Zealand"))},
		[]*ir.Table{rowTestTable("country", []string{"code", "name", "region"}, rowValues("AU", "Australia", "Oceania"), rowValues("NZ", "Aotearoa", "Oceania"))},
	)
	want := `Tables:
  ~ country
    + region (column)
    ~ AU (row)
        region: 'Oceania'
    ~ NZ (row)
        name: 'New Zealand' → 'Aotearoa'
        region: 'Oceania'

`
	if listing := planListing(t, p); !strings.HasSuffix(listing, want) {
		t.Errorf("listing:\n%s\nwant it to end with:\n%s", listing, want)
	}
	if listing := planListing(t, reloaded(t, p)); !strings.HasSuffix(listing, want) {
		t.Errorf("listing read back from JSON:\n%s\nwant it to end with:\n%s", listing, want)
	}
}

// The name of a table and the key of a row can hold dots, and so can not be
// read back from a path that joins them with dots.
func TestRowChanges_DotsInTableNameAndKey(t *testing.T) {
	columns := []string{"code", "name"}
	p := rowTestPlan(t,
		[]*ir.Table{
			rowTestTable("a", columns, rowValues("b.1", "one")),
			rowTestTable("a.b", columns, rowValues("1", "one"), rowValues("1.5", "one and a half")),
		},
		[]*ir.Table{
			rowTestTable("a", columns, rowValues("b.1", "ONE")),
			rowTestTable("a.b", columns, rowValues("1", "ONE"), rowValues("2.5", "two and a half"), rowValues("x.y.z", "dots")),
		},
	)
	want := `Plan: 2 to modify.

Summary by type:
  tables: 2 to modify
  rows: 2 to add, 2 to modify, 1 to drop

Tables:
  ~ a
    ~ b.1 (row)
        name: 'one' → 'ONE'
  ~ a.b
    ~ 1 (row)
        name: 'one' → 'ONE'
    - 1.5 (row)
    + 2.5 (row)
    + x.y.z (row)

`
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); listing != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, listing, want)
		}
	}
}

// A table that the plan creates is listed as added, with its rows, in a plan
// read back from JSON as well.
func TestRowChanges_RowsOfNewTable(t *testing.T) {
	p := rowTestPlan(t, nil,
		[]*ir.Table{rowTestTable("country", []string{"code", "name"}, rowValues("FR", "France"))},
	)
	want := `Plan: 1 to add.

Summary by type:
  tables: 1 to add
  rows: 1 to add

Tables:
  + country
    + FR (row)

`
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); listing != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, listing, want)
		}
	}
}

// The plan file holds what the listing shows for a row, and a step that is
// not a row change is written as before.
func TestRowChanges_JSON(t *testing.T) {
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", []string{"code", "name"}, rowValues("NZ", "New Zealand"), rowValues("AU", "NULL"))},
		[]*ir.Table{rowTestTable("country", []string{"code", "name", "region"}, rowValues("NZ", "Aotearoa", "Oceania"), rowValues("AU", "", ""))},
	)
	encoded, err := p.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Groups []struct {
			Steps []map[string]any `json:"steps"`
		} `json:"groups"`
	}
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{
			"can_run_in_transaction": true,
			"sql":                    "ALTER TABLE country ADD COLUMN region text;", "type": "table.column", "operation": "create", "path": "public.country.region",
		},
		{
			"can_run_in_transaction": true,
			"sql":                    "UPDATE country SET name = 'Aotearoa', region = 'Oceania' WHERE code = 'NZ';", "type": "table.data", "operation": "alter", "path": "public.country.NZ",
			"row": map[string]any{"schema": "public", "table": "country", "key": "NZ", "changes": []any{
				map[string]any{"column": "name", "old": "'New Zealand'", "new": "'Aotearoa'"},
				map[string]any{"column": "region", "new": "'Oceania'"},
			}},
		},
		{
			"can_run_in_transaction": true,
			"sql":                    "UPDATE country SET name = '', region = '' WHERE code = 'AU';", "type": "table.data", "operation": "alter", "path": "public.country.AU",
			"row": map[string]any{"schema": "public", "table": "country", "key": "AU", "changes": []any{
				map[string]any{"column": "name", "old": "'NULL'", "new": "''"},
				map[string]any{"column": "region", "new": "''"},
			}},
		},
	}
	if len(decoded.Groups) != 1 {
		t.Fatalf("plan has %d groups, want 1:\n%s", len(decoded.Groups), encoded)
	}
	if diff := cmp.Diff(want, decoded.Groups[0].Steps); diff != "" {
		t.Errorf("steps (-want +got):\n%s", diff)
	}
}

// A row change without its details cannot be listed, and a plan that would
// change rows it does not show is not one to approve.
func TestRowChanges_PlanFileWithoutRowDetails(t *testing.T) {
	_, err := FromJSON([]byte(`{"version":"1.0.0","groups":[{"steps":[
		{"sql":"DELETE FROM country WHERE code = 'CI';","type":"table.data","operation":"drop","path":"public.country.CI"}
	]}]}`))
	if err == nil || !strings.Contains(err.Error(), "public.country.CI") {
		t.Fatalf("FromJSON error = %v, want one that names the row", err)
	}
}

// Reading a plan file must reproduce both DDL and row changes.
func TestRowChanges_FixturesReadBackFromJSON(t *testing.T) {
	planFiles, err := filepath.Glob("../../testdata/diff/data/*/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	compared := 0
	for _, planFile := range planFiles {
		data, err := os.ReadFile(planFile)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := FromJSON(data)
		if err != nil {
			t.Fatalf("%s: %v", planFile, err)
		}
		if !loaded.HasAnyChanges() {
			continue
		}
		want, err := os.ReadFile(strings.TrimSuffix(planFile, ".json") + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		compared++
		if got := loaded.HumanColored(false); got != string(want) {
			t.Errorf("%s read back prints:\n%s\nwant:\n%s", planFile, got, want)
		}
	}
	if compared < 10 {
		t.Errorf("compared %d plans, want most of the data test cases", compared)
	}
	t.Logf("compared %d of %d plans", compared, len(planFiles))
}

// endsWithListing fails unless the listing of the plan, and of the plan read
// back from JSON, ends with want.
func endsWithListing(t *testing.T, p *Plan, want string) {
	t.Helper()
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); !strings.HasSuffix(listing, want) {
			t.Errorf("%s:\n%s\nwant it to end with:\n%s", name, listing, want)
		}
	}
}

// A value is shown before the plan is approved, and the old one comes from
// the database, not from a reviewed file. Its control characters are written
// out, so that a line break cannot forge lines of the listing and an escape
// sequence cannot reach the terminal.
func TestRowChanges_ControlCharactersInValuesAreWrittenOut(t *testing.T) {
	columns := []string{"id", "t"}
	forged := "a'\n    - 99 (row)\n    ~ 1 (row)\n        t: 'x"
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("v", columns,
			rowValues("1", "a\nb"),
			rowValues("2", "\x1b[31mred\x1b[0m"),
			rowValues("3", "x"),
			rowValues("4", "visible\rHIDDEN"),
			rowValues("5", "abc\u202edef"),
			rowValues("6", "nel\u0085del\x7fls\u2028ps\u2029"),
		)},
		[]*ir.Table{rowTestTable("v", columns,
			rowValues("1", forged),
			rowValues("2", "plain"),
			rowValues("3", "tab\there"),
			rowValues("4", "ok"),
			rowValues("5", "abcdef"),
			rowValues("6", "lrm\u200erlm\u200falm\u061cisolate\u2066\u2069embed\u202a\u202c"),
		)},
	)
	want := `Tables:
  ~ v
    ~ 1 (row)
        t: 'a\nb' → 'a''\n    - 99 (row)\n    ~ 1 (row)\n        t: ''x'
    ~ 2 (row)
        t: '\x1b[31mred\x1b[0m' → 'plain'
    ~ 3 (row)
        t: 'x' → 'tab\there'
    ~ 4 (row)
        t: 'visible\rHIDDEN' → 'ok'
    ~ 5 (row)
        t: 'abc\u202edef' → 'abcdef'
    ~ 6 (row)
        t: 'nel\u0085del\x7fls\u2028ps\u2029' → 'lrm\u200erlm\u200falm\u061cisolate\u2066\u2069embed\u202a\u202c'

`
	endsWithListing(t, p, want)
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		listing := planListing(t, plan)
		for _, hidden := range []string{"\x1b", "\r", "\t", "\u202e", "\u0085", "\x7f", "\u2028", "\u200e"} {
			if strings.Contains(listing, hidden) {
				t.Errorf("%s: the listing holds %q:\n%q", name, hidden, listing)
			}
		}
		// The statement is what runs, and the plan file what the statement
		// was made from: both keep the value as it is.
		if human := plan.HumanColored(false); !strings.Contains(human, "UPDATE v SET t = '"+strings.ReplaceAll(forged, "'", "''")+"' WHERE id = '1';") {
			t.Errorf("%s: the statement must hold the value as it is:\n%s", name, human)
		}
	}
	encoded, err := p.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(encoded, `"old": "'\u001b[31mred\u001b[0m'"`) {
		t.Errorf("the plan file must hold the value as it is:\n%s", encoded)
	}

	// A byte that is not UTF-8 can be a control character to a terminal that
	// does not read UTF-8. (A plan file cannot hold one: JSON is UTF-8.)
	if got := shownValue("'bad\x9bbyte\x00'"); got != `'bad\x9bbyte\x00'` {
		t.Errorf("shownValue = %q", got)
	}
}

// So are the control characters of a key and of a column name: a row is one
// line, whatever its key holds.
func TestRowChanges_ControlCharactersInKeysAndColumnNames(t *testing.T) {
	columns := []string{"code", "odd\nname: 'x' → 'y'"}
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("k", columns,
			rowValues("line\nbreak", "1"),
			rowValues("x (row)\n    - y", "1"),
			rowValues("tab\tkey", "1"),
			rowValues("esc\x1b[2K", "1"),
		)},
		[]*ir.Table{rowTestTable("k", columns,
			rowValues("line\nbreak", "2"),
			rowValues("x (row)\n    - y", "2"),
			rowValues("tab\tkey", "2"),
			rowValues("FR (row)\n    - DE", "2"),
		)},
	)
	want := `Summary by type:
  tables: 1 to modify
  rows: 1 to add, 3 to modify, 1 to drop

Tables:
  ~ k
    + FR (row)\n    - DE (row)
    - esc\x1b[2K (row)
    ~ line\nbreak (row)
        odd\nname: 'x' → 'y': '1' → '2'
    ~ tab\tkey (row)
        odd\nname: 'x' → 'y': '1' → '2'
    ~ x (row)\n    - y (row)
        odd\nname: 'x' → 'y': '1' → '2'

`
	endsWithListing(t, p, want)

	// The plan file has the key as it is.
	var keys []string
	for _, group := range reloaded(t, p).Groups {
		for _, step := range group.Steps {
			keys = append(keys, step.Row.Key)
		}
	}
	sort.Strings(keys)
	if diff := cmp.Diff([]string{"FR (row)\n    - DE", "esc\x1b[2K", "line\nbreak", "tab\tkey", "x (row)\n    - y"}, keys); diff != "" {
		t.Errorf("keys in the plan file (-want +got):\n%s", diff)
	}
}

// The cut counts what is printed, and falls neither inside a character that
// is written out nor between a letter and the mark that combines with it.
func TestRowChanges_CutCountsWhatIsPrinted(t *testing.T) {
	columns := []string{"code", "note"}
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("t", columns,
			// The escape character is written with four characters, of which
			// only two would fit.
			rowValues("A", strings.Repeat("x", 76)+"\x1b"+"tail"),
			// The accent would be the first character that is cut off.
			rowValues("B", strings.Repeat("x", 77)+"e\u0301"+"tail tail"),
			// Fifty line breaks print as a hundred characters.
			rowValues("C", strings.Repeat("\n", 50)),
		)},
		[]*ir.Table{rowTestTable("t", columns,
			rowValues("A", "short"),
			rowValues("B", "short"),
			rowValues("C", "short"),
		)},
	)
	want := `Tables:
  ~ t
    ~ A (row)
        note: '` + strings.Repeat("x", 76) + `… → 'short'
    ~ B (row)
        note: '` + strings.Repeat("x", 77) + `… → 'short'
    ~ C (row)
        note: '` + strings.Repeat(`\n`, 39) + `… → 'short'

`
	endsWithListing(t, p, want)
}

// Two values that differ where the listing no longer shows them would print
// as a change from a value to itself. The line says that they differ.
func TestRowChanges_ValuesThatDifferPastTheCut(t *testing.T) {
	columns := []string{"code", "note"}
	long := strings.Repeat("a", 200)
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("t", columns, rowValues("A", long+"X"), rowValues("B", long+"X"))},
		[]*ir.Table{rowTestTable("t", columns, rowValues("A", long+"Y"), rowValues("B", "b"+long))},
	)
	shown := "'" + strings.Repeat("a", 78) + "…"
	want := `Tables:
  ~ t
    ~ A (row)
        note: ` + shown + ` → ` + shown + ` (differs past what is shown)
    ~ B (row)
        note: ` + shown + ` → 'b` + strings.Repeat("a", 77) + `…

`
	endsWithListing(t, p, want)
}

// A column whose type the plan changes is written for every row, also where
// the value reads as before. Such a line does not show a change from a value
// to itself.
func TestRowChanges_ValueWrittenAgain(t *testing.T) {
	table := func(ratioType string) *ir.Table {
		long := strings.Repeat("9", 100)
		table := rowTestTable("rate", []string{"code", "ratio"}, rowValues("a", "1.1"), []*string{rowValues("b")[0], nil}, rowValues("c", long))
		table.Columns[1].DataType = ratioType
		return table
	}
	p := rowTestPlan(t, []*ir.Table{table("real")}, []*ir.Table{table("double precision")})
	want := `    ~ a (row)
        ratio: 1.1 (written again, same value)
    ~ b (row)
        ratio: NULL (written again, same value)
    ~ c (row)
        ratio: ` + strings.Repeat("9", 79) + `… (written again, same value)

`
	endsWithListing(t, p, want)
}

// The rows of a table are listed after its schema changes, which is also the
// order the statements run in.
func TestRowChanges_ListedAfterSchemaChanges(t *testing.T) {
	current := rowTestTable("country", []string{"code", "name"}, rowValues("NZ", "New Zealand"))
	desired := rowTestTable("country", []string{"code", "name", "region"}, rowValues("NZ", "Aotearoa", "Oceania"), rowValues("FR", "France", "Europe"))
	desired.Indexes["country_name_idx"] = &ir.Index{
		Schema: "public", Table: "country", Name: "country_name_idx", Type: ir.IndexTypeRegular,
		Columns: []*ir.IndexColumn{{Name: "name", Position: 1}},
	}
	p := rowTestPlan(t, []*ir.Table{current}, []*ir.Table{desired})
	want := `Tables:
  ~ country
    + region (column)
    + country_name_idx (index)
    + FR (row)
    ~ NZ (row)
        name: 'New Zealand' → 'Aotearoa'
        region: 'Oceania'

`
	if listing := planListing(t, p); !strings.HasSuffix(listing, want) {
		t.Errorf("listing:\n%s\nwant it to end with:\n%s", listing, want)
	}
}

// A value without an old one is cut like any other.
func TestRowChanges_LongValueOfAddedColumnIsCut(t *testing.T) {
	long := strings.Repeat("é", 100)
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("country", []string{"code"}, rowValues("NZ"))},
		[]*ir.Table{rowTestTable("country", []string{"code", "note"}, rowValues("NZ", long))},
	)
	want := `    ~ NZ (row)
        note: '` + strings.Repeat("é", 78) + `…

`
	endsWithListing(t, p, want)
}

// The rows of a table whose name holds a dot make that table a modified one,
// and no table of the name before the dot.
func TestRowChanges_OnlyTableHasDotInName(t *testing.T) {
	columns := []string{"code", "name"}
	p := rowTestPlan(t,
		[]*ir.Table{rowTestTable("a.b", columns, rowValues("1", "one"))},
		[]*ir.Table{rowTestTable("a.b", columns, rowValues("1", "ONE"), rowValues("2", "two"))},
	)
	want := `Plan: 1 to modify.

Summary by type:
  tables: 1 to modify
  rows: 1 to add, 1 to modify

Tables:
  ~ a.b
    ~ 1 (row)
        name: 'one' → 'ONE'
    + 2 (row)

`
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); listing != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, listing, want)
		}
	}
}

// A plan without row changes has no line for rows.
func TestRowChanges_NoSummaryLineWithoutRows(t *testing.T) {
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{
		{SQL: "CREATE TABLE users (id integer);", Type: "table", Operation: "create", Path: "public.users"},
	}}}}
	if human := p.HumanColored(false); strings.Contains(human, "rows:") || !strings.Contains(human, "  tables: 1 to add\n\n") {
		t.Errorf("human plan:\n%s", human)
	}
}

// A row group after an online change is listed along with the earlier groups.
func TestRowChanges_AfterOnlineIndex(t *testing.T) {
	columns := []string{"code"}
	p := rowTestPlan(t, []*ir.Table{rowTestTable("country", columns, rowValues("XX"))}, []*ir.Table{rowTestTable("country", columns, rowValues("FR"), rowValues("IL"))})
	index := ExecutionGroup{Steps: []Step{{SQL: "CREATE INDEX CONCURRENTLY i ON country (code);", Type: "table.index", Operation: "create", Path: "public.country.i"}}}
	p.Groups = append([]ExecutionGroup{index}, p.Groups...)
	want := `Plan: 1 to modify.

Summary by type:
  tables: 1 to modify
  rows: 2 to add, 1 to drop

Tables:
  ~ country
    + i (index)
    + FR (row)
    + IL (row)
    - XX (row)

`
	for name, plan := range map[string]*Plan{"fresh": p, "read back from JSON": reloaded(t, p)} {
		if listing := planListing(t, plan); listing != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, listing, want)
		}
	}
}

// A row is listed by the key that the plan prints: the values of a composite
// key joined with commas, and quoted where one of them holds a comma.
func TestRowChanges_CompositeKey(t *testing.T) {
	table := func(rows ...[]*string) *ir.Table {
		table := rowTestTable("tax_rate", []string{"country", "kind", "percent"}, rows...)
		table.Columns[1].IsNullable = false
		key := table.Constraints["tax_rate_pkey"]
		key.Columns = append(key.Columns, &ir.ConstraintColumn{Name: "kind", Position: 2})
		return table
	}
	p := rowTestPlan(t,
		[]*ir.Table{table(rowValues("NZ", "standard", "12.5"))},
		[]*ir.Table{table(rowValues("NZ", "standard", "15"), rowValues("a,b", "c", "1"))},
	)
	want := `Tables:
  ~ tax_rate
    + "a,b",c (row)
    ~ NZ,standard (row)
        percent: '12.5' → '15'

`
	endsWithListing(t, p, want)
}

// A plan file says the same thing in the type of a step and in its row
// details: every row change has them, and no other step does.
func TestRowChanges_PlanFileIsHeldToItsRowDetails(t *testing.T) {
	const ok = `{"sql":"SELECT 1;","type":"table","operation":"create","path":"public.t"}`
	file := func(steps ...string) []byte {
		groups := make([]string, len(steps))
		for i, step := range steps {
			groups[i] = `{"steps":[` + ok + `,` + step + `]}`
		}
		return []byte(`{"version":"1.0.0","groups":[` + strings.Join(groups, ",") + `]}`)
	}
	const row = `"row":{"schema":"public","table":"country","key":"NZ"}`
	for name, tc := range map[string]struct {
		step, want string
	}{
		"row details on a step of another type": {
			step: `{"sql":"CREATE TABLE t (id int);","type":"table","operation":"create","path":"public.t",` + row + `}`,
			want: "has row details",
		},
		"row details on a step without a type": {
			step: `{"sql":"DROP TABLE country;",` + row + `}`,
			want: "has row details",
		},
		"row change without row details": {
			step: `{"sql":"DELETE FROM country;","type":"table.data","operation":"drop","path":"public.country.NZ"}`,
			want: "has no row details",
		},
		"row change with null row details": {
			step: `{"sql":"DELETE FROM country;","type":"table.data","operation":"drop","path":"public.country.NZ","row":null}`,
			want: "has no row details",
		},
		"unknown operation": {
			step: `{"sql":"DELETE FROM country;","type":"table.data","operation":"truncate","path":"public.country.NZ",` + row + `}`,
			want: `operation "truncate"`,
		},
		"no operation": {
			step: `{"sql":"DELETE FROM country;","type":"table.data","path":"public.country.NZ",` + row + `}`,
			want: `operation ""`,
		},
		"no table": {
			step: `{"sql":"DELETE FROM country;","type":"table.data","operation":"drop","path":"public.country.NZ","row":{"schema":"public","table":"","key":"NZ"}}`,
			want: "names no table",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// The step is the second of the second group: every step is checked.
			_, err := FromJSON(file(ok, tc.step))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "step 2 of group 2") {
				t.Fatalf("FromJSON error = %v, want one that holds %q and names the step", err, tc.want)
			}
		})
	}

	// The key of a row can be the empty string.
	columns := []string{"code"}
	loaded := reloaded(t, rowTestPlan(t, []*ir.Table{rowTestTable("country", columns, rowValues(""))}, []*ir.Table{rowTestTable("country", columns)}))
	if listing := planListing(t, loaded); !strings.HasSuffix(listing, "  rows: 1 to drop\n\nTables:\n  ~ country\n    -  (row)\n\n") {
		t.Errorf("listing:\n%s", listing)
	}
}

// What makes a step a row change is the same for the listing as for the check
// of a plan file: its type and its row details together. A plan that was not
// read from a file is not checked, and a step of another type that has row
// details is listed as what its type says.
func TestRowChanges_StepOfAnotherTypeIsNotARow(t *testing.T) {
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{{
		SQL: "CREATE TABLE users (id integer);", Type: "table", Operation: "create", Path: "public.users",
		Row: &diff.RowChange{Schema: "public", Table: "country", Key: "NZ"},
	}}}}}
	if human := p.HumanColored(false); strings.Contains(human, "(row)") || strings.Contains(human, "rows:") || !strings.Contains(human, "  tables: 1 to add\n\n") {
		t.Errorf("human plan:\n%s", human)
	}
}
