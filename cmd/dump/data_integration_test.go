package dump

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// dumpWithDataConfig dumps a database built from statements, with the given
// pgschema.toml.
func dumpWithDataConfig(t *testing.T, statements, projectConfig string) (string, error) {
	t.Helper()
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)
	_, err := conn.Exec(statements)
	require.NoError(t, err)

	configFile := filepath.Join(t.TempDir(), "pgschema.toml")
	require.NoError(t, os.WriteFile(configFile, []byte(projectConfig), 0644))

	return ExecuteDump(&DumpConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", ConfigFile: configFile,
	})
}

// dump refuses a database whose [data] tables pgschema cannot manage: the
// files it writes are a desired state, and plan would refuse them.
func TestDump_RejectsUnmanageableDataTable(t *testing.T) {
	const statements = `
CREATE TABLE country (code text PRIMARY KEY, name text);
CREATE TABLE token (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), label text);
`
	_, err := dumpWithDataConfig(t, statements, "[data]\ntables = ['country', 'token']\n")
	require.ErrorContains(t, err, `table "token": primary key column "id" has a default`)

	// The same database, with only the table that follows the rules listed.
	output, err := dumpWithDataConfig(t, statements, "[data]\ntables = ['country']\n")
	require.NoError(t, err)
	require.Contains(t, output, "CREATE TABLE IF NOT EXISTS token")

	_, err = dumpWithDataConfig(t, statements, "[data]\ntables = ['country']\n\n[ignore]\ntables = ['country']\n")
	require.ErrorContains(t, err, "cannot be both managed and ignored")
}
