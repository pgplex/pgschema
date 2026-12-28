package apply

import (
	"os"
	"path/filepath"
	"testing"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// A backslash in a literal of the migration is a backslash in the database,
// and the plan after the apply is empty, also when the target database has
// standard_conforming_strings off and quote_all_identifiers on. Under the
// first, the literal 'a\b' would otherwise be read as an escape.
func TestApplyCommand_SessionSettingsOfTheTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	const schemaSQL = `
CREATE TABLE color (
    id serial PRIMARY KEY,
    name varchar(10) NOT NULL DEFAULT 'a\b',
    path text CHECK (path <> 'c:\tmp')
);
COMMENT ON TABLE color IS 'back\slash';
CREATE FUNCTION add_one(n integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT AS $$ SELECT n + 1 $$;
`
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	conn, host, port, database, user, password := testutil.ConnectToPostgres(t, target)
	defer conn.Close()

	_, err := conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(database) + " SET quote_all_identifiers = on")
	require.NoError(t, err)
	// PostgreSQL 19 no longer turns this one off.
	if _, err := conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(database) + " SET standard_conforming_strings = off"); err != nil {
		t.Logf("the server does not accept standard_conforming_strings = off: %v", err)
	}

	schemaFile := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(schemaFile, []byte(schemaSQL), 0644))

	require.NoError(t, ApplyMigration(&ApplyConfig{
		Host: host, Port: port, DB: database, User: user, Password: password,
		Schema: "public", File: schemaFile, AutoApprove: true, NoColor: true, Quiet: true,
		ApplicationName: "pgschema-test",
	}, sharedEmbeddedPG))

	var comment, name string
	require.NoError(t, conn.QueryRow(`SELECT obj_description('public.color'::regclass)`).Scan(&comment))
	require.Equal(t, `back\slash`, comment)
	require.NoError(t, conn.QueryRow(`INSERT INTO color DEFAULT VALUES RETURNING name`).Scan(&name))
	require.Equal(t, `a\b`, name)

	migration, err := planCmd.GeneratePlan(&planCmd.PlanConfig{
		Host: host, Port: port, DB: database, User: user, Password: password,
		Schema: "public", File: schemaFile, ApplicationName: "pgschema-test",
	}, sharedEmbeddedPG)
	require.NoError(t, err)
	require.Empty(t, migration.ToSQL(plan.SQLFormatRaw))
}

// With array_nulls off the target would read both NULL and "NULL" as text.
func TestApplyCommand_DataWriteSettings(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	target := testutil.SetupPostgres(t)
	defer target.Stop()
	conn, host, port, database, user, password := testutil.ConnectToPostgres(t, target)
	defer conn.Close()

	_, err := conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(database) + " SET array_nulls = off")
	require.NoError(t, err)

	dir := t.TempDir()
	schemaFile := filepath.Join(dir, "schema.sql")
	configFile := filepath.Join(dir, "pgschema.toml")
	require.NoError(t, os.WriteFile(configFile, []byte("[data]\ntables = ['item']\n"), 0644))
	require.NoError(t, os.WriteFile(schemaFile, []byte(`
CREATE TABLE item (id integer PRIMARY KEY, tags text[]);
INSERT INTO item VALUES (1, ARRAY['a', NULL, 'NULL']);
`), 0644))

	require.NoError(t, ApplyMigration(&ApplyConfig{
		Host: host, Port: port, DB: database, User: user, Password: password,
		Schema: "public", File: schemaFile, ConfigFile: configFile,
		AutoApprove: true, NoColor: true, Quiet: true, ApplicationName: "pgschema-test",
	}, sharedEmbeddedPG))

	var matches bool
	require.NoError(t, conn.QueryRow(`SELECT tags = ARRAY['a', NULL, 'NULL'] FROM item WHERE id = 1`).Scan(&matches))
	require.True(t, matches)
}
