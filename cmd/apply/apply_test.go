package apply

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/version"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/spf13/cobra"
)

func TestCanRetryGroup(t *testing.T) {
	for _, tc := range []struct {
		name string
		step plan.Step
		want bool
	}{
		{"non-transactional step", plan.Step{SQL: "VACUUM items;", CanRunInTransaction: false}, false},
		{"identifier", plan.Step{SQL: "ALTER TABLE items ADD COLUMN concurrently_updated boolean;", CanRunInTransaction: true}, true},
		{"literal", plan.Step{SQL: "COMMENT ON TABLE items IS 'CREATE INDEX CONCURRENTLY';", CanRunInTransaction: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := plan.ExecutionGroup{Steps: []plan.Step{{SQL: "SELECT 1;", CanRunInTransaction: true}, tc.step}}
			if got := canRetryGroup(group); got != tc.want {
				t.Errorf("canRetryGroup() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestCanRetryGroupWithHandAddedStep(t *testing.T) {
	p, err := plan.FromJSON([]byte(`{"groups":[{"steps":[
		{"sql":"SELECT 1;", "can_run_in_transaction":true},
		{"sql":"SELECT 2;"}
	]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if canRetryGroup(p.Groups[0]) {
		t.Error("a step without can_run_in_transaction must disable retries for the whole group")
	}
}

func TestApplyCommand(t *testing.T) {
	// Test that the command is properly configured
	if ApplyCmd.Use != "apply" {
		t.Errorf("Expected Use to be 'apply', got '%s'", ApplyCmd.Use)
	}

	if ApplyCmd.Short == "" {
		t.Error("Expected Short description to be set")
	}

	if ApplyCmd.Long == "" {
		t.Error("Expected Long description to be set")
	}

	// Test that required flags are defined
	flags := ApplyCmd.Flags()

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

	// Test auto-approve flag
	autoApproveFlag := flags.Lookup("auto-approve")
	if autoApproveFlag == nil {
		t.Error("Expected --auto-approve flag to be defined")
	}
	if autoApproveFlag.DefValue != "false" {
		t.Errorf("Expected default auto-approve to be 'false', got '%s'", autoApproveFlag.DefValue)
	}

	// Test no-color flag
	noColorFlag := flags.Lookup("no-color")
	if noColorFlag == nil {
		t.Error("Expected --no-color flag to be defined")
	}
	if noColorFlag.DefValue != "false" {
		t.Errorf("Expected default no-color to be 'false', got '%s'", noColorFlag.DefValue)
	}

	// Test lock-timeout flag
	lockTimeoutFlag := flags.Lookup("lock-timeout")
	if lockTimeoutFlag == nil {
		t.Error("Expected --lock-timeout flag to be defined")
	}
	if lockTimeoutFlag.DefValue != "" {
		t.Errorf("Expected default lock-timeout to be empty, got '%s'", lockTimeoutFlag.DefValue)
	}

	// Retry flags are intentionally not exposed: lock timeout retries are
	// automatic (exponential backoff) whenever --lock-timeout is set.
	if flags.Lookup("retry-count") != nil {
		t.Error("Expected --retry-count flag NOT to be defined; retries are automatic")
	}
	if flags.Lookup("retry-interval") != nil {
		t.Error("Expected --retry-interval flag NOT to be defined; retries are automatic")
	}

	// Test application-name flag
	applicationNameFlag := flags.Lookup("application-name")
	if applicationNameFlag == nil {
		t.Error("Expected --application-name flag to be defined")
	}
	if applicationNameFlag.DefValue != "pgschema" {
		t.Errorf("Expected default application-name to be 'pgschema', got '%s'", applicationNameFlag.DefValue)
	}
}

func TestApplyCommandRequiredFlags(t *testing.T) {
	// Test that required flags are properly configured
	flags := ApplyCmd.Flags()

	// Check that required flags are marked as required
	requiredFlags := []string{"db", "user"}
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

	// Test that all required flags together work (but don't actually execute the apply logic)
	t.Run("all required flags present with file", func(t *testing.T) {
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
			Use: "apply",
			RunE: func(cmd *cobra.Command, args []string) error {
				// Just check that required flags have values, don't actually run apply logic
				db, _ := cmd.Flags().GetString("db")
				user, _ := cmd.Flags().GetString("user")
				file, _ := cmd.Flags().GetString("file")

				if db == "" || user == "" {
					return fmt.Errorf("required flags are missing")
				}
				if file == "" {
					return fmt.Errorf("either --file or --plan must be specified")
				}
				return nil // Success - all required flags are present
			},
		}

		testCmd.Flags().String("db", "", "Database name")
		testCmd.Flags().String("user", "", "User name")
		testCmd.Flags().String("file", "", "File path")
		testCmd.MarkFlagRequired("db")
		testCmd.MarkFlagRequired("user")

		testCmd.SetArgs([]string{"--db", "testdb", "--user", "testuser", "--file", schemaPath})
		err := testCmd.Execute()
		if err != nil {
			t.Errorf("Expected no error when all required flags are present, but got: %v", err)
		}
	})
}

func TestApplyCommandFlagValidation(t *testing.T) {
	// Save original values
	origDB := applyDB
	origUser := applyUser
	origFile := applyFile
	origPlan := applyPlan
	defer func() {
		applyDB = origDB
		applyUser = origUser
		applyFile = origFile
		applyPlan = origPlan
	}()

	t.Run("neither file nor plan specified", func(t *testing.T) {
		// Reset flags
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = ""
		applyPlan = ""

		err := RunApply(ApplyCmd, []string{})
		if err == nil {
			t.Error("Expected error when neither --file nor --plan is specified")
		}
		if err != nil && err.Error() != "either --file or --plan must be specified" {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("both file and plan specified", func(t *testing.T) {
		// Create a test command to test mutual exclusivity
		testCmd := &cobra.Command{
			Use: "apply",
			RunE: func(cmd *cobra.Command, args []string) error {
				return nil
			},
		}

		testCmd.Flags().String("db", "", "Database name")
		testCmd.Flags().String("user", "", "User name")
		testCmd.Flags().String("file", "", "File path")
		testCmd.Flags().String("plan", "", "Plan path")
		testCmd.MarkFlagRequired("db")
		testCmd.MarkFlagRequired("user")
		testCmd.MarkFlagsMutuallyExclusive("file", "plan")

		testCmd.SetArgs([]string{"--db", "testdb", "--user", "testuser", "--file", "schema.sql", "--plan", "plan.json"})
		err := testCmd.Execute()
		if err == nil {
			t.Error("Expected error when both --file and --plan are specified")
		}
		if err != nil && !strings.Contains(err.Error(), "if any flags in the group [file plan] are set none of the others can be") {
			t.Errorf("Expected mutual exclusivity error, got: %v", err)
		}
	})

	t.Run("only file specified", func(t *testing.T) {
		// Create a temporary schema file
		tmpDir := t.TempDir()
		schemaPath := filepath.Join(tmpDir, "schema.sql")
		schemaSQL := `CREATE TABLE test (id INT);`
		if err := os.WriteFile(schemaPath, []byte(schemaSQL), 0644); err != nil {
			t.Fatalf("Failed to write schema file: %v", err)
		}

		// Reset flags
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = schemaPath
		applyPlan = ""

		// This should fail on database connection, not on flag validation
		err := RunApply(ApplyCmd, []string{})
		if err == nil {
			t.Error("Expected error (database connection), but got none")
		}
		// Should NOT be a flag validation error
		if err != nil && strings.Contains(err.Error(), "either --file or --plan must be specified") {
			t.Errorf("Should not get flag validation error when --file is specified: %v", err)
		}
	})

	t.Run("only plan specified", func(t *testing.T) {
		// Create a temporary plan file
		tmpDir := t.TempDir()
		planPath := filepath.Join(tmpDir, "plan.json")
		planJSON := `{"version":"1.0.0","pgschema_version":"test","created_at":"2024-01-01T00:00:00Z","transaction":true,"summary":{"total":0,"add":0,"change":0,"destroy":0,"by_type":{}},"diffs":[]}`
		if err := os.WriteFile(planPath, []byte(planJSON), 0644); err != nil {
			t.Fatalf("Failed to write plan file: %v", err)
		}

		// Reset flags
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = ""
		applyPlan = planPath

		// This should work (no changes to apply)
		err := RunApply(ApplyCmd, []string{})
		if err == nil {
			// This is actually expected - empty plan with no changes should succeed
			return
		}
		// Should NOT be a flag validation error
		if strings.Contains(err.Error(), "either --file or --plan must be specified") {
			t.Errorf("Should not get flag validation error when --plan is specified: %v", err)
		}
	})
}

func TestApplyCommandVersionMismatch(t *testing.T) {
	// Save original values
	origDB := applyDB
	origUser := applyUser
	origFile := applyFile
	origPlan := applyPlan
	defer func() {
		applyDB = origDB
		applyUser = origUser
		applyFile = origFile
		applyPlan = origPlan
	}()

	// Create a temporary plan file with a different pgschema version
	tmpDir := t.TempDir()
	planPath := filepath.Join(tmpDir, "plan_old_version.json")

	// Create a plan JSON with an older version (use 0.2.0 to simulate old plan)
	planJSON := `{
  "version": "1.0.0",
  "pgschema_version": "0.2.0",
  "created_at": "2024-01-01T00:00:00Z",
  "transaction": true,
  "summary": {
    "total": 1,
    "add": 1,
    "change": 0,
    "destroy": 0,
    "by_type": {
      "tables": {
        "add": 1,
        "change": 0,
        "destroy": 0
      }
    }
  },
  "diffs": [
    {
      "operation": "add",
      "type": "table",
      "path": "public.test_table",
      "sql": "CREATE TABLE test_table (id INTEGER);"
    }
  ]
}`

	if err := os.WriteFile(planPath, []byte(planJSON), 0644); err != nil {
		t.Fatalf("Failed to write plan file: %v", err)
	}

	// Reset flags to use the plan file with old version
	applyDB = "testdb"
	applyUser = "testuser"
	applyFile = ""
	applyPlan = planPath

	// This should fail with version mismatch error
	err := RunApply(ApplyCmd, []string{})
	if err == nil {
		t.Error("Expected error for version mismatch, but got none")
	}

	// Verify the error message contains version information
	if err != nil {
		errorMsg := err.Error()
		if !strings.Contains(errorMsg, "plan version mismatch") {
			t.Errorf("Expected 'plan version mismatch' in error message, got: %v", errorMsg)
		}
		if !strings.Contains(errorMsg, "0.2.0") {
			t.Errorf("Expected plan version '0.2.0' in error message, got: %v", errorMsg)
		}
		currentVersion := version.App()
		if !strings.Contains(errorMsg, currentVersion) {
			t.Errorf("Expected current version '%s' in error message, got: %v", currentVersion, errorMsg)
		}
		if !strings.Contains(errorMsg, "regenerate the plan") {
			t.Errorf("Expected 'regenerate the plan' suggestion in error message, got: %v", errorMsg)
		}
	}
}

func TestApplyCommandPlanFormatVersionMismatch(t *testing.T) {
	// Save original values
	origDB := applyDB
	origUser := applyUser
	origFile := applyFile
	origPlan := applyPlan
	defer func() {
		applyDB = origDB
		applyUser = origUser
		applyFile = origFile
		applyPlan = origPlan
	}()

	// Create a temporary plan file with a future plan format version
	tmpDir := t.TempDir()
	planPath := filepath.Join(tmpDir, "plan_future_format.json")

	// Create a plan JSON with a future format version (use 2.0.0 to simulate future plan)
	// Use current app version for pgschema_version to pass version check and reach format check
	planJSON := fmt.Sprintf(`{
  "version": "2.0.0",
  "pgschema_version": "%s",
  "created_at": "2024-01-01T00:00:00Z",
  "transaction": true,
  "summary": {
    "total": 1,
    "add": 1,
    "change": 0,
    "destroy": 0,
    "by_type": {
      "tables": {
        "add": 1,
        "change": 0,
        "destroy": 0
      }
    }
  },
  "diffs": [
    {
      "operation": "add",
      "type": "table",
      "path": "public.future_table",
      "sql": "CREATE TABLE future_table (id INTEGER);"
    }
  ]
}`, version.App())

	if err := os.WriteFile(planPath, []byte(planJSON), 0644); err != nil {
		t.Fatalf("Failed to write plan file: %v", err)
	}

	// Reset flags to use the plan file with future format version
	applyDB = "testdb"
	applyUser = "testuser"
	applyFile = ""
	applyPlan = planPath

	// This should fail with unsupported plan format version error
	err := RunApply(ApplyCmd, []string{})
	if err == nil {
		t.Error("Expected error for unsupported plan format version, but got none")
	}

	// Verify the error message contains plan format version information
	if err != nil {
		errorMsg := err.Error()
		if !strings.Contains(errorMsg, "unsupported plan format version") {
			t.Errorf("Expected 'unsupported plan format version' in error message, got: %v", errorMsg)
		}
		if !strings.Contains(errorMsg, "2.0.0") {
			t.Errorf("Expected plan format version '2.0.0' in error message, got: %v", errorMsg)
		}
		supportedVersion := version.PlanFormat()
		if !strings.Contains(errorMsg, supportedVersion) {
			t.Errorf("Expected supported format version '%s' in error message, got: %v", supportedVersion, errorMsg)
		}
		if !strings.Contains(errorMsg, "upgrade pgschema") {
			t.Errorf("Expected 'upgrade pgschema' suggestion in error message, got: %v", errorMsg)
		}
	}
}

func TestApplyCommandFileError(t *testing.T) {
	// Test with non-existent file
	testutil.ResetFlags(t, ApplyCmd.Flags())

	// Parse the command line arguments
	ApplyCmd.ParseFlags([]string{
		"--db", "testdb",
		"--user", "testuser",
		"--file", "/non/existent/file.sql",
	})

	// The command should fail because it can't connect to database
	// and the file doesn't exist
	err := RunApply(ApplyCmd, []string{})
	if err == nil {
		t.Error("Expected error when file doesn't exist, but got none")
	}
}

func TestApplyFileExtensionValidation(t *testing.T) {
	// Save original values
	origDB := applyDB
	origUser := applyUser
	origFile := applyFile
	origPlan := applyPlan
	defer func() {
		applyDB = origDB
		applyUser = origUser
		applyFile = origFile
		applyPlan = origPlan
	}()

	t.Run("file with json extension suggests plan", func(t *testing.T) {
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = "plan.json"
		applyPlan = ""

		err := RunApply(nil, []string{})
		if err == nil {
			t.Fatal("Expected error when --file has .json extension")
		}
		if !strings.Contains(err.Error(), "--file expects a SQL schema file") {
			t.Errorf("Expected SQL schema file error, got: %v", err)
		}
		if !strings.Contains(err.Error(), "--plan instead") {
			t.Errorf("Expected suggestion to use --plan, got: %v", err)
		}
	})

	t.Run("file with JSON extension case insensitive", func(t *testing.T) {
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = "plan.JSON"
		applyPlan = ""

		err := RunApply(nil, []string{})
		if err == nil {
			t.Fatal("Expected error when --file has .JSON extension")
		}
		if !strings.Contains(err.Error(), "--file expects a SQL schema file") {
			t.Errorf("Expected SQL schema file error, got: %v", err)
		}
	})

	t.Run("plan with sql extension suggests file", func(t *testing.T) {
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = ""
		applyPlan = "schema.sql"

		err := RunApply(nil, []string{})
		if err == nil {
			t.Fatal("Expected error when --plan has .sql extension")
		}
		if !strings.Contains(err.Error(), "--plan expects a JSON plan file") {
			t.Errorf("Expected JSON plan file error, got: %v", err)
		}
		if !strings.Contains(err.Error(), "--file instead") {
			t.Errorf("Expected suggestion to use --file, got: %v", err)
		}
	})

	t.Run("plan with SQL extension case insensitive", func(t *testing.T) {
		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = ""
		applyPlan = "schema.SQL"

		err := RunApply(nil, []string{})
		if err == nil {
			t.Fatal("Expected error when --plan has .SQL extension")
		}
		if !strings.Contains(err.Error(), "--plan expects a JSON plan file") {
			t.Errorf("Expected JSON plan file error, got: %v", err)
		}
	})

	t.Run("file with sql extension no error", func(t *testing.T) {
		tmpDir := t.TempDir()
		schemaPath := filepath.Join(tmpDir, "schema.sql")
		if err := os.WriteFile(schemaPath, []byte("CREATE TABLE test (id INT);"), 0644); err != nil {
			t.Fatalf("Failed to write schema file: %v", err)
		}

		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = schemaPath
		applyPlan = ""

		err := RunApply(nil, []string{})
		// Should fail on something other than extension validation
		if err != nil && strings.Contains(err.Error(), "expects a") {
			t.Errorf("Should not get extension validation error for .sql file: %v", err)
		}
	})

	t.Run("plan with json extension no error", func(t *testing.T) {
		tmpDir := t.TempDir()
		planPath := filepath.Join(tmpDir, "plan.json")
		planJSON := fmt.Sprintf(`{"version":"1.0.0","pgschema_version":"%s","created_at":"2024-01-01T00:00:00Z","transaction":true,"summary":{"total":0,"add":0,"change":0,"destroy":0,"by_type":{}},"diffs":[]}`, version.App())
		if err := os.WriteFile(planPath, []byte(planJSON), 0644); err != nil {
			t.Fatalf("Failed to write plan file: %v", err)
		}

		applyDB = "testdb"
		applyUser = "testuser"
		applyFile = ""
		applyPlan = planPath

		err := RunApply(nil, []string{})
		// Should not get extension validation error
		if err != nil && strings.Contains(err.Error(), "expects a") {
			t.Errorf("Should not get extension validation error for .json plan: %v", err)
		}
	})
}

func TestValidateFileExtension(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		plan    string
		wantErr bool
		errMsg  string
	}{
		{"file with json", "plan.json", "", true, "--file expects a SQL schema file"},
		{"file with JSON uppercase", "plan.JSON", "", true, "--file expects a SQL schema file"},
		{"file with Json mixed case", "plan.Json", "", true, "--file expects a SQL schema file"},
		{"plan with sql", "", "schema.sql", true, "--plan expects a JSON plan file"},
		{"plan with SQL uppercase", "", "schema.SQL", true, "--plan expects a JSON plan file"},
		{"file with sql is ok", "schema.sql", "", false, ""},
		{"plan with json is ok", "", "plan.json", false, ""},
		{"both empty is ok", "", "", false, ""},
		{"file with no extension is ok", "schema", "", false, ""},
		{"plan with no extension is ok", "", "plan", false, ""},
		{"file with path and json", "/tmp/plans/plan.json", "", true, "--file expects a SQL schema file"},
		{"plan with path and sql", "", "/tmp/schemas/schema.sql", true, "--plan expects a JSON plan file"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateFileExtension(tt.file, tt.plan)
			if tt.wantErr {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}
				if !strings.Contains(err.Error(), tt.errMsg) {
					t.Errorf("Expected error containing %q, got: %v", tt.errMsg, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error, got: %v", err)
				}
			}
		})
	}
}

func TestApplyCommand_PlanDatabaseFlags(t *testing.T) {
	flags := ApplyCmd.Flags()

	// Test plan database flags
	planHostFlag := flags.Lookup("plan-host")
	if planHostFlag == nil {
		t.Error("Expected --plan-host flag to be defined")
	}
	if planHostFlag.DefValue != "" {
		t.Errorf("Expected default plan-host to be empty, got '%s'", planHostFlag.DefValue)
	}

	planPortFlag := flags.Lookup("plan-port")
	if planPortFlag == nil {
		t.Error("Expected --plan-port flag to be defined")
	}
	if planPortFlag.DefValue != "5432" {
		t.Errorf("Expected default plan-port to be '5432', got '%s'", planPortFlag.DefValue)
	}

	planDBFlag := flags.Lookup("plan-db")
	if planDBFlag == nil {
		t.Error("Expected --plan-db flag to be defined")
	}
	if planDBFlag.DefValue != "" {
		t.Errorf("Expected default plan-db to be empty, got '%s'", planDBFlag.DefValue)
	}

	planUserFlag := flags.Lookup("plan-user")
	if planUserFlag == nil {
		t.Error("Expected --plan-user flag to be defined")
	}
	if planUserFlag.DefValue != "" {
		t.Errorf("Expected default plan-user to be empty, got '%s'", planUserFlag.DefValue)
	}

	planPasswordFlag := flags.Lookup("plan-password")
	if planPasswordFlag == nil {
		t.Error("Expected --plan-password flag to be defined")
	}
	if planPasswordFlag.DefValue != "" {
		t.Errorf("Expected default plan-password to be empty, got '%s'", planPasswordFlag.DefValue)
	}
}

// TestFingerprintRowsNote checks what apply adds to a fingerprint mismatch
// about the rows of [data] tables. The note stands between the mismatch and
// the advice to make a new plan, so each one has to be true whenever it is
// shown and must not speak against that advice.
func TestFingerprintRowsNote(t *testing.T) {
	const (
		covered = "\n\nThe fingerprint covers the schema and the rows of the tables listed under [data] in pgschema.toml. " +
			"It differs when the schema or one of those rows changed after the plan was made, or when [data] is not what it was for the plan."
		noDataTable = "\n\nThe plan changes rows, but the configuration that apply loaded lists no table under [data]. " +
			"Run plan and apply with the pgschema.toml that the plan was made with (see --config); a plan made without it would leave the rows alone."
	)
	schemaOnly := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{
		{SQL: "CREATE TABLE country (code text PRIMARY KEY);", Type: "table", Operation: "create", Path: "public.country"},
	}}}}
	// The row step is in the second group, after a step that changes none.
	withRows := &plan.Plan{Groups: []plan.ExecutionGroup{
		schemaOnly.Groups[0],
		{Steps: []plan.Step{
			{SQL: "CREATE INDEX idx_country_code ON country (code);", Type: "table.index", Operation: "create", Path: "public.country.idx_country_code"},
			{SQL: "INSERT INTO country (code) VALUES ('FR');", Type: diff.DiffTypeTableData.String(), Operation: "create", Path: "public.country.FR",
				Row: &diff.RowChange{Schema: "public", Table: "country", Key: "FR"}},
		}},
	}}

	tests := []struct {
		name string
		plan *plan.Plan
		data *ir.DataConfig
		want string
	}{
		{"tables listed, plan with rows", withRows, &ir.DataConfig{Tables: []string{"country"}}, covered},
		// A row of a listed table can have changed under a plan that changes none.
		{"tables listed, plan without rows", schemaOnly, &ir.DataConfig{Tables: []string{"country"}}, covered},
		{"no [data], plan with rows", withRows, nil, noDataTable},
		{"[data] that lists no table, plan with rows", withRows, &ir.DataConfig{IgnoreColumns: []string{"note"}}, noDataTable},
		{"no [data], plan without rows", schemaOnly, nil, ""},
		{"no [data], plan without steps", &plan.Plan{}, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fingerprintRowsNote(tt.plan, tt.data); got != tt.want {
				t.Errorf("fingerprintRowsNote:\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}
