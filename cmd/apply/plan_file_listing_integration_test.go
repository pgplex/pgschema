package apply

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
)

// captureStdout returns what run prints to standard output.
func captureStdout(t *testing.T, run func() error) (string, error) {
	t.Helper()
	original := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	printed := make(chan string)
	go func() {
		out, _ := io.ReadAll(r)
		printed <- string(out)
	}()
	runErr := run()
	os.Stdout = original
	w.Close()
	return <-printed, runErr
}

// apply --plan shows, before it runs anything, the listing that plan showed
// when it wrote the file: tables with their columns and indexes, and one line
// for an object that takes several statements to create.
func TestApplyCommand_PlanFileListsWhatPlanListed(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE users (id integer PRIMARY KEY, name text);
		CREATE TABLE "audit.log" (id integer PRIMARY KEY);
	`); err != nil {
		t.Fatalf("setup: %v", err)
	}

	dir := t.TempDir()
	schemaFile := filepath.Join(dir, "schema.sql")
	if err := os.WriteFile(schemaFile, []byte(`
		CREATE TABLE users (id integer PRIMARY KEY, name text, email text);
		CREATE INDEX idx_users_email ON users (email);
		CREATE TABLE "audit.log" (id integer PRIMARY KEY, note text);
		CREATE SEQUENCE order_no;
		CREATE TABLE orders (no bigint DEFAULT nextval('order_no') PRIMARY KEY);
		ALTER SEQUENCE order_no OWNED BY orders.no;
		CREATE FUNCTION label(a integer) RETURNS text LANGUAGE sql AS 'SELECT a::text';
		CREATE FUNCTION label(a text) RETURNS text LANGUAGE sql AS 'SELECT a';
	`), 0644); err != nil {
		t.Fatal(err)
	}

	fresh, err := planCmd.GeneratePlan(&planCmd.PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", File: schemaFile, ApplicationName: "pgschema",
	}, sharedEmbeddedPG)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	planned := fresh.HumanColored(false)
	for _, line := range []string{
		"  tables: 1 to add, 2 to modify",
		"  sequences: 1 to add",
		"  functions: 2 to add",
		"  ~ audit.log\n    + note (column)\n",
		"  ~ users\n    + email (column)\n    + idx_users_email (index)\n",
		"  + orders\n",
	} {
		if !strings.Contains(planned, line) {
			t.Fatalf("plan does not list %q:\n%s", line, planned)
		}
	}

	// Through the file, as apply --plan reads it
	planFile := filepath.Join(dir, "plan.json")
	data, err := fresh.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planFile, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	read, err := os.ReadFile(planFile)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := plan.FromJSON(read)
	if err != nil {
		t.Fatalf("load plan file: %v", err)
	}

	printed, err := captureStdout(t, func() error {
		return ApplyMigration(&ApplyConfig{
			Host: host, Port: port, DB: dbname, User: user, Password: password,
			Schema: "public", Plan: loaded, AutoApprove: true, NoColor: true,
			ApplicationName: "pgschema",
		}, nil)
	})
	if err != nil {
		t.Fatalf("apply --plan: %v\n%s", err, printed)
	}
	if !strings.HasPrefix(printed, planned) {
		t.Errorf("apply --plan did not print what plan printed\n--- plan\n%s\n--- apply --plan\n%s", planned, printed)
	}

	var columns int
	if err := conn.QueryRowContext(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public'
		  AND (table_name, column_name) IN (('users', 'email'), ('audit.log', 'note'), ('orders', 'no'))
	`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 3 {
		t.Errorf("found %d of the 3 planned columns after apply", columns)
	}
}
