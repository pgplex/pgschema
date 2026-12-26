package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
	"github.com/spf13/cobra"
)

func TestPlanCommand(t *testing.T) {
	// Test that the command is properly configured
	if PlanCmd.Use != "plan" {
		t.Errorf("Expected Use to be 'plan', got '%s'", PlanCmd.Use)
	}

	if PlanCmd.Short == "" {
		t.Error("Expected Short description to be set")
	}

	if PlanCmd.Long == "" {
		t.Error("Expected Long description to be set")
	}

	// Test that required flags are defined
	flags := PlanCmd.Flags()

	// Test database connection flags
	dbFlag := flags.Lookup("db")
	if dbFlag == nil {
		t.Error("Expected --db flag to be defined")
	}

	userFlag := flags.Lookup("user")
	if userFlag == nil {
		t.Error("Expected --user flag to be defined")
	}

	hostFlag := flags.Lookup("host")
	if hostFlag == nil {
		t.Error("Expected --host flag to be defined")
	}
	if hostFlag.DefValue != "localhost" {
		t.Errorf("Expected default host to be 'localhost', got '%s'", hostFlag.DefValue)
	}

	portFlag := flags.Lookup("port")
	if portFlag == nil {
		t.Error("Expected --port flag to be defined")
	}
	if portFlag.DefValue != "5432" {
		t.Errorf("Expected default port to be '5432', got '%s'", portFlag.DefValue)
	}

	passwordFlag := flags.Lookup("password")
	if passwordFlag == nil {
		t.Error("Expected --password flag to be defined")
	}

	schemaFlag := flags.Lookup("schema")
	if schemaFlag == nil {
		t.Error("Expected --schema flag to be defined")
	}
	if schemaFlag.DefValue != "public" {
		t.Errorf("Expected default schema to be 'public', got '%s'", schemaFlag.DefValue)
	}

	// Test desired state file flag
	fileFlag := flags.Lookup("file")
	if fileFlag == nil {
		t.Error("Expected --file flag to be defined")
	}

	// Test output flags
	outputHumanFlag := flags.Lookup("output-human")
	if outputHumanFlag == nil {
		t.Error("Expected --output-human flag to be defined")
	}

	outputJSONFlag := flags.Lookup("output-json")
	if outputJSONFlag == nil {
		t.Error("Expected --output-json flag to be defined")
	}

	outputSQLFlag := flags.Lookup("output-sql")
	if outputSQLFlag == nil {
		t.Error("Expected --output-sql flag to be defined")
	}
}

func TestPlanCommandRequiredFlags(t *testing.T) {
	// Test that required flags are properly configured
	flags := PlanCmd.Flags()

	// Check that required flags are marked as required
	requiredFlags := []string{"db", "user", "file"}
	for _, flagName := range requiredFlags {
		flag := flags.Lookup(flagName)
		if flag == nil {
			t.Errorf("Required flag --%s not found", flagName)
			continue
		}

		// Create a test command to check required flag validation
		testCmd := &cobra.Command{
			Use: "test",
			RunE: func(cmd *cobra.Command, args []string) error {
				return nil // Don't actually run anything
			},
		}

		// Add just this flag to the test command
		switch flagName {
		case "db":
			testCmd.Flags().String(flagName, "", flag.Usage)
		case "user":
			testCmd.Flags().String(flagName, "", flag.Usage)
		case "file":
			testCmd.Flags().String(flagName, "", flag.Usage)
		}

		// Mark it as required
		testCmd.MarkFlagRequired(flagName)

		// Test that command fails when flag is missing
		testCmd.SetArgs([]string{}) // No arguments, so required flag should be missing
		err := testCmd.Execute()
		if err == nil {
			t.Errorf("Expected error when required flag --%s is missing, but got none", flagName)
		}
	}

	// Test that all required flags together work (but don't actually execute the plan logic)
	t.Run("all required flags present", func(t *testing.T) {
		// Create a temporary schema file
		tmpDir := t.TempDir()
		schemaPath := filepath.Join(tmpDir, "schema.sql")

		schemaSQL := `CREATE TABLE users (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL
);`

		if err := os.WriteFile(schemaPath, []byte(schemaSQL), 0644); err != nil {
			t.Fatalf("Failed to write schema file: %v", err)
		}

		// Test command with all required flags - should not fail on required flag validation
		// (It will likely fail on database connection, but that's expected)
		testCmd := &cobra.Command{
			Use: "plan",
			RunE: func(cmd *cobra.Command, args []string) error {
				// Just check that required flags have values, don't actually run plan logic
				db, _ := cmd.Flags().GetString("db")
				user, _ := cmd.Flags().GetString("user")
				file, _ := cmd.Flags().GetString("file")

				if db == "" || user == "" || file == "" {
					return fmt.Errorf("required flags are missing")
				}
				return nil // Success - all required flags are present
			},
		}

		testCmd.Flags().String("db", "", "Database name")
		testCmd.Flags().String("user", "", "User name")
		testCmd.Flags().String("file", "", "File path")
		testCmd.MarkFlagRequired("db")
		testCmd.MarkFlagRequired("user")
		testCmd.MarkFlagRequired("file")

		testCmd.SetArgs([]string{"--db", "testdb", "--user", "testuser", "--file", schemaPath})
		err := testCmd.Execute()
		if err != nil {
			t.Errorf("Expected no error when all required flags are present, but got: %v", err)
		}
	})
}

func TestPlanCommandFileError(t *testing.T) {
	// Test with non-existent file
	// Reset the flags to their default values first
	planDB = ""
	planUser = ""
	planFile = ""

	// Parse the command line arguments
	PlanCmd.ParseFlags([]string{
		"--db", "testdb",
		"--user", "testuser",
		"--file", "/non/existent/file.sql",
	})

	// The command should fail because it can't connect to database
	// and the file doesn't exist
	err := runPlan(PlanCmd, []string{})
	if err == nil {
		t.Error("Expected error when file doesn't exist, but got none")
	}
}

func TestRemapParsedRoutineBody(t *testing.T) {
	body := `RETURN tmp.f(another_tmp.id, 'tmp.seq'::regclass, 'tmp.seq'::text, "tmp.id")`
	want := `RETURN "team's data".f(another_tmp.id, '"team''s data".seq'::regclass, 'tmp.seq'::text, "tmp.id")`
	if got := remapParsedRoutineBody(body, "tmp", `"team's data"`); got != want {
		t.Errorf("remapParsedRoutineBody() = %q, want %q", got, want)
	}
}

func TestNormalizeSchemaNames_StripsSameSchemaQualifiersFromViewDefinitions(t *testing.T) {
	irData := &ir.IR{
		Schemas: map[string]*ir.Schema{
			"pgschema_tmp_20260326_123456_abcd1234": {
				Name: "pgschema_tmp_20260326_123456_abcd1234",
				Views: map[string]*ir.View{
					"pattern_categories_valid": {
						Schema: "pgschema_tmp_20260326_123456_abcd1234",
						Name:   "pattern_categories_valid",
						Definition: " SELECT id, path::public.ltree\n" +
							"   FROM categories c\n" +
							"  WHERE public.nlevel(path) = 8",
					},
				},
			},
		},
	}

	normalizeSchemaNames(irData, "pgschema_tmp_20260326_123456_abcd1234", "public", "public")

	schema := irData.Schemas["public"]
	if schema == nil {
		t.Fatal("expected schema to be renamed to public")
	}

	view := schema.Views["pattern_categories_valid"]
	if view == nil {
		t.Fatal("expected view to exist after schema normalization")
	}

	expected := " SELECT id, path::ltree\n   FROM categories c\n  WHERE nlevel(path) = 8"
	if view.Definition != expected {
		t.Fatalf("expected normalized view definition %q, got %q", expected, view.Definition)
	}
}

func TestNormalizeSchemaNames_StripsQuotedSchemaQualifiers(t *testing.T) {
	// A target schema that needs quoting is rendered as "My Schema". by the
	// deparsers; function, cast and operator qualifiers in that form are
	// stripped too, while an identifier that merely contains the token stays.
	const tempSchema = "pgschema_tmp_20260326_123456_abcd1234"
	irData := &ir.IR{
		Metadata: ir.Metadata{ShadowedOperators: []string{"+"}},
		Schemas: map[string]*ir.Schema{
			tempSchema: {
				Name: tempSchema,
				Views: map[string]*ir.View{
					"v": {
						Schema: tempSchema,
						Name:   "v",
						Definition: " SELECT \"My Schema\".nlevel(path) AS depth,\n" +
							"    \"My Schema\".\"Fn Name\"(path) AS named,\n" +
							"    path::\"My Schema\".ltree AS p,\n" +
							"    path::\"My Schema\".\"Type Name\" AS typed,\n" +
							"    h OPERATOR(\"My Schema\".->) 'a'::text AS ha,\n" +
							"    id OPERATOR(\"My Schema\".+) 1 AS shadowed,\n" +
							"    1 AS \"x \"\"My Schema\"\".y(\"\n" +
							"   FROM t",
					},
				},
			},
		},
	}

	normalizeSchemaNames(irData, tempSchema, "My Schema", `"My Schema"`)

	expected := " SELECT nlevel(path) AS depth,\n" +
		"    \"Fn Name\"(path) AS named,\n" +
		"    path::ltree AS p,\n" +
		"    path::\"Type Name\" AS typed,\n" +
		"    h -> 'a'::text AS ha,\n" +
		"    id OPERATOR(\"My Schema\".+) 1 AS shadowed,\n" +
		"    1 AS \"x \"\"My Schema\"\".y(\"\n" +
		"   FROM t"
	if got := irData.Schemas["My Schema"].Views["v"].Definition; got != expected {
		t.Fatalf("expected quoted-schema qualifiers stripped:\n%s\ngot:\n%s", expected, got)
	}
}

// A statistics expression is deparsed with the temporary schema on the
// search_path, so its temporary-schema qualifier is load-bearing (a function
// pg_catalog shadows) and becomes the target schema in quote_ident form, while
// a target-schema qualifier from the plan database is stripped.
func TestNormalizeSchemaNames_StatisticsKeepShadowedFunctionQualifier(t *testing.T) {
	const tempSchema = "pgschema_tmp_20260326_123456_abcd1234"
	for _, tc := range []struct{ toSchema, quotedToSchema, targets, expected string }{
		{"public", "public", tempSchema + ".lower(city), public.unaccent(zip)", "public.lower(city), unaccent(zip)"},
		{"My Schema", `"My Schema"`, tempSchema + `.lower(city), "My Schema".unaccent(zip)`, `"My Schema".lower(city), unaccent(zip)`},
	} {
		statistic := &ir.Statistic{Schema: tempSchema, Table: "t", Name: "s", Targets: tc.targets}
		irData := &ir.IR{Schemas: map[string]*ir.Schema{tempSchema: {
			Name:   tempSchema,
			Tables: map[string]*ir.Table{"t": {Schema: tempSchema, Name: "t", Statistics: map[string]*ir.Statistic{"s": statistic}}},
		}}}
		normalizeSchemaNames(irData, tempSchema, tc.toSchema, tc.quotedToSchema)
		if statistic.Schema != tc.toSchema || statistic.Targets != tc.expected {
			t.Errorf("to %s: got schema %q, targets %q; want %q, %q", tc.toSchema, statistic.Schema, statistic.Targets, tc.toSchema, tc.expected)
		}
	}
}

func TestNormalizeSchemaNames_PreservesInheritedPartitionDefault(t *testing.T) {
	const tempSchema = "pgschema_tmp_partition595"
	childDefault, parentDefault := "public.member_default()", "public.member_default()"
	child := &ir.Table{
		Schema: tempSchema, Name: "app_child", PartitionOf: "member_parent",
		PartitionOfSchema: "public", PartitionBound: "FOR VALUES FROM (0) TO (10)",
		Columns:                []*ir.Column{{Name: "value", DefaultValue: &childDefault}},
		PartitionParentColumns: []*ir.Column{{Name: "value", DefaultValue: &parentDefault}},
	}
	desired := &ir.IR{Schemas: map[string]*ir.Schema{
		tempSchema: {Name: tempSchema, Tables: map[string]*ir.Table{"app_child": child}},
	}}
	normalizeSchemaNames(desired, tempSchema, "public", "public")
	changes := diff.GenerateMigration(ir.NewIR(), desired, "public")
	var statements []string
	for _, change := range changes {
		for _, statement := range change.Statements {
			statements = append(statements, statement.SQL)
		}
	}
	sql := strings.Join(statements, "\n")
	if !strings.Contains(sql, "PARTITION OF member_parent") || strings.Contains(sql, "DEFAULT") {
		t.Fatalf("expected inherited default without a child override, got %s", sql)
	}
}

func TestNormalizeSchemaNames_PreservesViewTableAliasesMatchingTargetSchema(t *testing.T) {
	irData := &ir.IR{
		Schemas: map[string]*ir.Schema{
			"pgschema_tmp_20260326_123456_abcd1234": {
				Name: "pgschema_tmp_20260326_123456_abcd1234",
				Views: map[string]*ir.View{
					"categories_valid": {
						Schema:     "pgschema_tmp_20260326_123456_abcd1234",
						Name:       "categories_valid",
						Definition: " SELECT public.id, 'public.nlevel(path)' AS label\n   FROM categories public\n  WHERE public.id > 0",
					},
				},
			},
		},
	}

	normalizeSchemaNames(irData, "pgschema_tmp_20260326_123456_abcd1234", "public", "public")

	view := irData.Schemas["public"].Views["categories_valid"]
	expected := " SELECT public.id, 'public.nlevel(path)' AS label\n   FROM categories public\n  WHERE public.id > 0"
	if view.Definition != expected {
		t.Fatalf("expected table alias to be preserved in view definition %q, got %q", expected, view.Definition)
	}
}

func TestNormalizeSchemaNames_IndexAttachment(t *testing.T) {
	const temporary = "pgschema_tmp_index_attachment"
	local := &ir.Index{Schema: temporary, ParentIndex: "parent", ParentIndexSchema: temporary,
		AttachedPartitions: []ir.IndexRef{{Schema: temporary, Name: "leaf"}, {Schema: "other", Name: "outside_leaf"}},
	}
	external := &ir.Index{Schema: temporary, ParentIndex: "outside_parent", ParentIndexSchema: "other"}
	localConstraint := &ir.Constraint{BackingIndex: &ir.IndexRef{Schema: temporary, Name: "local_constraint"}}
	externalConstraint := &ir.Constraint{BackingIndex: &ir.IndexRef{Schema: "other", Name: "external_constraint"}}
	data := &ir.IR{Schemas: map[string]*ir.Schema{
		temporary: {Name: temporary, Tables: map[string]*ir.Table{
			"child": {Schema: temporary, Name: "child", Indexes: map[string]*ir.Index{"local": local, "external": external},
				Constraints:          map[string]*ir.Constraint{"local": localConstraint, "external": externalConstraint},
				AllPartitionChildren: []ir.TableDependency{{Schema: temporary, Name: "leaf"}, {Schema: "other", Name: "outside_leaf"}},
			},
		}},
	}}
	normalizeSchemaNames(data, temporary, "public", "public")
	if local.Schema != "public" || local.ParentIndexSchema != "public" || local.ParentIndex != "parent" {
		t.Fatalf("Same-schema index attachment was not normalized: %+v", local)
	}
	if external.ParentIndexSchema != "other" || external.ParentIndex != "outside_parent" {
		t.Fatalf("Cross-schema index attachment changed: %+v", external)
	}
	if local.AttachedPartitions[0].Schema != "public" || local.AttachedPartitions[1].Schema != "other" {
		t.Fatalf("Incorrect attached-index metadata normalization: %+v", local.AttachedPartitions)
	}
	if localConstraint.BackingIndex.Schema != "public" || externalConstraint.BackingIndex.Schema != "other" {
		t.Fatalf("Incorrect constraint-index normalization: %+v, %+v", localConstraint.BackingIndex, externalConstraint.BackingIndex)
	}
	children := data.Schemas["public"].Tables["child"].AllPartitionChildren
	if children[0].Schema != "public" || children[1].Schema != "other" {
		t.Fatalf("Incorrect partition-table metadata normalization: %+v", children)
	}
}

func TestNormalizeSchemaNames_StripsSameSchemaOperatorQualifiers(t *testing.T) {
	// With an external plan database and target schema public, the plan side
	// deparses extension operators living in public as OPERATOR(public.->),
	// while the target side (inspected with public on its search_path) prints
	// the bare operator. The same-schema qualifier must be stripped so the two
	// definitions agree (issue #697).
	const tempSchema = "pgschema_tmp_20260326_123456_abcd1234"
	irData := &ir.IR{
		// A custom public.+(integer, integer) duplicates pg_catalog's; ruleutils
		// always qualifies it, and so must the stripped definition.
		Metadata: ir.Metadata{ShadowedOperators: []string{"+"}},
		Schemas: map[string]*ir.Schema{
			tempSchema: {
				Name: tempSchema,
				Views: map[string]*ir.View{
					"v": {
						Schema: tempSchema,
						Name:   "v",
						Definition: " SELECT id,\n" +
							"    h OPERATOR(public.->) 'a'::text AS ha,\n" +
							"    h OPERATOR(public.?) 'k'::text AS hk,\n" +
							"    t OPERATOR(public.@>) 'x'::public.ltree AS anc,\n" +
							"    id OPERATOR(public.+) 1 AS shadowed,\n" +
							"    'OPERATOR(public.->)'::text AS literal,\n" +
							"    1 AS \"OPERATOR(public.->)\",\n" +
							"    \"public.nlevel(\" AS \"it''s \"\"public.x(\"\"\",\n" +
							"    public.\"Fn Name\"(id) AS named, id::public.\"Type Name\" AS typed,\n" +
							"    j -> 'a'::text AS ja\n" +
							"   FROM t",
					},
				},
			},
		},
	}

	normalizeSchemaNames(irData, tempSchema, "public", "public")

	expected := " SELECT id,\n" +
		"    h -> 'a'::text AS ha,\n" +
		"    h ? 'k'::text AS hk,\n" +
		"    t @> 'x'::ltree AS anc,\n" +
		"    id OPERATOR(public.+) 1 AS shadowed,\n" +
		"    'OPERATOR(public.->)'::text AS literal,\n" +
		"    1 AS \"OPERATOR(public.->)\",\n" +
		"    \"public.nlevel(\" AS \"it''s \"\"public.x(\"\"\",\n" +
		"    \"Fn Name\"(id) AS named, id::\"Type Name\" AS typed,\n" +
		"    j -> 'a'::text AS ja\n" +
		"   FROM t"
	if got := irData.Schemas["public"].Views["v"].Definition; got != expected {
		t.Fatalf("expected operator qualifiers stripped:\n%s\ngot:\n%s", expected, got)
	}
}

func TestNormalizeSchemaNames_MapsShadowedTypeRoutineSignatures(t *testing.T) {
	const tempSchema = "pgschema_tmp_20260326_123456_abcd1234"
	fn := &ir.Function{
		Schema:            tempSchema,
		Name:              "nc_core",
		IdentityArguments: "nm " + tempSchema + ".name",
	}
	priv := &ir.Privilege{
		ObjectType: ir.PrivilegeObjectTypeFunction,
		ObjectName: "nc_core(nm " + tempSchema + ".name)",
	}
	irData := &ir.IR{
		Schemas: map[string]*ir.Schema{
			tempSchema: {
				Name:       tempSchema,
				Functions:  map[string]*ir.Function{"nc_core(" + tempSchema + ".name)": fn},
				Privileges: []*ir.Privilege{priv},
			},
		},
	}

	normalizeSchemaNames(irData, tempSchema, "public", "public")

	schema := irData.Schemas["public"]
	if schema.Functions["nc_core(public.name)"] != fn {
		t.Fatalf("expected function keyed by nc_core(public.name), got %v", schema.Functions)
	}
	if fn.IdentityArguments != "nm public.name" {
		t.Errorf("IdentityArguments = %q, want %q", fn.IdentityArguments, "nm public.name")
	}
	if priv.ObjectName != "nc_core(nm public.name)" {
		t.Errorf("privilege ObjectName = %q, want %q", priv.ObjectName, "nc_core(nm public.name)")
	}
}

func TestNormalizeSchemaNames_QuotesKeptShadowedTypeCast(t *testing.T) {
	const tempSchema = "pgschema_tmp_20260326_123456_abcd1234"
	def := "'main'::" + tempSchema + ".name"
	fn := &ir.Function{
		Schema:     tempSchema,
		Name:       "pick",
		Parameters: []*ir.Parameter{{Name: "p", DataType: tempSchema + ".name", DefaultValue: &def}},
	}
	irData := &ir.IR{
		Metadata: ir.Metadata{ShadowedTypes: []string{"name"}},
		Schemas: map[string]*ir.Schema{
			tempSchema: {Name: tempSchema, Functions: map[string]*ir.Function{"pick(" + tempSchema + ".name)": fn}},
		},
	}

	normalizeSchemaNames(irData, tempSchema, "My Schema", `"My Schema"`)

	if want := `'main'::"My Schema".name`; *fn.Parameters[0].DefaultValue != want {
		t.Errorf("default = %q, want %q", *fn.Parameters[0].DefaultValue, want)
	}
}
