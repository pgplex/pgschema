package plan

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	internalplan "github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// TestPlanCommand_DatabaseIntegration runs the plan command against databases
// in different states and checks the SQL it writes.
func TestPlanCommand_DatabaseIntegration(t *testing.T) {
	for _, tt := range []struct {
		name, setup, desired string
		want                 []string // parts of the planned SQL
		notWant              []string
	}{
		{
			name: "changed tables",
			setup: `
				CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL, email VARCHAR(255) UNIQUE);
				CREATE TABLE posts (id SERIAL PRIMARY KEY, user_id INTEGER REFERENCES users(id), title VARCHAR(255) NOT NULL);`,
			desired: `
				CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL, email VARCHAR(255) UNIQUE, created_at TIMESTAMP DEFAULT NOW());
				CREATE TABLE posts (id SERIAL PRIMARY KEY, user_id INTEGER REFERENCES users(id), title VARCHAR(255) NOT NULL, content TEXT);
				CREATE TABLE comments (id SERIAL PRIMARY KEY, post_id INTEGER REFERENCES posts(id), content TEXT NOT NULL);`,
			want:    []string{"ALTER TABLE users ADD COLUMN created_at", "ALTER TABLE posts ADD COLUMN content", "CREATE TABLE IF NOT EXISTS comments"},
			notWant: []string{"DROP"},
		},
		{
			name: "empty database",
			desired: `
				CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL, email VARCHAR(255) UNIQUE);
				CREATE TABLE posts (id SERIAL PRIMARY KEY, user_id INTEGER REFERENCES users(id), title VARCHAR(255) NOT NULL, content TEXT);`,
			want: []string{"CREATE TABLE IF NOT EXISTS users", "CREATE TABLE IF NOT EXISTS posts"},
		},
		{
			name: "objects in other schemas",
			setup: `
				CREATE SCHEMA app;
				CREATE SCHEMA analytics;
				CREATE TABLE public.users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);
				CREATE TABLE app.products (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);
				CREATE TABLE analytics.reports (id SERIAL PRIMARY KEY, data TEXT);`,
			desired: `
				CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL, email VARCHAR(255));
				CREATE TABLE posts (id SERIAL PRIMARY KEY, title VARCHAR(255) NOT NULL);`,
			want:    []string{"ALTER TABLE users ADD COLUMN email", "CREATE TABLE IF NOT EXISTS posts"},
			notWant: []string{"DROP", "products", "reports"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sharedTarget.NewDatabase(t)
			db.Exec(t, tt.setup)
			output := filepath.Join(t.TempDir(), "plan.sql")
			runPlanCommand(t, db, tt.desired, "--schema", "public", "--output-sql", output)
			planned, err := os.ReadFile(output)
			require.NoError(t, err)
			for _, part := range tt.want {
				require.Contains(t, string(planned), part)
			}
			for _, part := range tt.notWant {
				require.NotContains(t, string(planned), part)
			}
		})
	}
}

// TestPlanCommand_OutputFormats writes each output format to stdout.
func TestPlanCommand_OutputFormats(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)")
	for flag, want := range map[string]string{
		"--output-human": "Plan: ",
		"--output-json":  `"pgschema_version"`,
		"--output-sql":   "CREATE TABLE IF NOT EXISTS posts",
	} {
		t.Run(flag, func(t *testing.T) {
			stdout := filepath.Join(t.TempDir(), "stdout")
			file, err := os.Create(stdout)
			require.NoError(t, err)
			defer file.Close()
			original := os.Stdout
			os.Stdout = file
			defer func() { os.Stdout = original }()

			runPlanCommand(t, db, `
				CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL, email VARCHAR(255) UNIQUE);
				CREATE TABLE posts (id SERIAL PRIMARY KEY, user_id INTEGER REFERENCES users(id), title VARCHAR(255) NOT NULL);
			`, flag, "stdout")
			printed, err := os.ReadFile(stdout)
			require.NoError(t, err)
			require.Contains(t, string(printed), want)
		})
	}
}

// runPlanCommand runs the plan command for a desired state.
func runPlanCommand(t *testing.T, db *testutil.Database, desired string, args ...string) {
	t.Helper()
	testutil.ResetFlags(t, PlanCmd.Flags())
	PlanCmd.SetArgs(append([]string{
		"--host", db.Host, "--port", strconv.Itoa(db.Port), "--db", db.Name, "--user", db.User, "--password", db.Password,
		"--file", writeSchemaFile(t, desired),
	}, args...))
	require.NoError(t, PlanCmd.Execute())
}

// externalConfig returns the settings to plan a file against the public schema
// of target, with the desired state built on planDB.
func externalConfig(target, planDB *testutil.Database, file string) *PlanConfig {
	return &PlanConfig{
		Host: target.Host, Port: target.Port, DB: target.Name, User: target.User, Password: target.Password,
		Schema: "public", File: file, ApplicationName: "pgschema-test",
		PlanDBHost: planDB.Host, PlanDBPort: planDB.Port, PlanDBDatabase: planDB.Name,
		PlanDBUser: planDB.User, PlanDBPassword: planDB.Password,
	}
}

// generateTestPlan plans config against the desired state its settings select
// (embedded, or external when the PlanDB fields are set).
func generateTestPlan(t *testing.T, config *PlanConfig) *internalplan.Plan {
	t.Helper()
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	return p
}

// writeSchemaFile writes desired-state SQL to a temporary file and returns its path.
func writeSchemaFile(t *testing.T, sql string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(sql), 0644))
	return file
}
