package apply

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

// captureStdout returns what run prints to standard output.
func captureStdout(t *testing.T, run func() error) (string, error) {
	t.Helper()
	original := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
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
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, `
		CREATE TABLE users (id integer PRIMARY KEY, name text);
		CREATE TABLE "audit.log" (id integer PRIMARY KEY);
	`)
	fresh := planFile(t, db, "public", writeSchemaFile(t, `
		CREATE TABLE users (id integer PRIMARY KEY, name text, email text);
		CREATE INDEX idx_users_email ON users (email);
		CREATE TABLE "audit.log" (id integer PRIMARY KEY, note text);
		CREATE SEQUENCE order_no;
		CREATE TABLE orders (no bigint DEFAULT nextval('order_no') PRIMARY KEY);
		ALTER SEQUENCE order_no OWNED BY orders.no;
		CREATE FUNCTION label(a integer) RETURNS text LANGUAGE sql AS 'SELECT a::text';
		CREATE FUNCTION label(a text) RETURNS text LANGUAGE sql AS 'SELECT a';
	`))
	planned := fresh.HumanColored(false)
	requireContainsAll(t, planned,
		"  tables: 1 to add, 2 to modify",
		"  sequences: 1 to add",
		"  functions: 2 to add",
		"  ~ audit.log\n    + note (column)\n",
		"  ~ users\n    + email (column)\n    + idx_users_email (index)\n",
		"  + orders\n",
	)

	// Through JSON, as apply --plan reads it
	data, err := fresh.ToJSON()
	require.NoError(t, err)
	loaded, err := plan.FromJSON([]byte(data))
	require.NoError(t, err)

	config := configFor(db, "public")
	config.Plan, config.Quiet = loaded, false
	printed, err := captureStdout(t, func() error { return ApplyMigration(config, nil) })
	require.NoError(t, err, printed)
	require.True(t, strings.HasPrefix(printed, planned),
		"apply --plan did not print what plan printed\n--- plan\n%s\n--- apply --plan\n%s", planned, printed)

	require.Contains(t, db.Columns(t, "public", "users"), "email")
	require.Contains(t, db.Columns(t, "public", "audit.log"), "note")
	require.Contains(t, db.Columns(t, "public", "orders"), "no")
}
