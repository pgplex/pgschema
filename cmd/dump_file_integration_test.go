package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// In single-file mode, dump writes to --file when it is given and to stdout
// otherwise.
func TestDumpSingleFileOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	conn, host, port, db, user, password := target.CreateDatabase(t)
	_, err := conn.Exec("CREATE TABLE users (id integer);")
	require.NoError(t, err)

	// Run from an empty directory so that a pgschema.toml in the working
	// directory cannot affect the dump.
	t.Chdir(t.TempDir())

	dump := func(args ...string) string {
		t.Helper()
		stdout, err := runCLI(t, append([]string{"dump", "--host", host, "--port", strconv.Itoa(port),
			"--db", db, "--user", user, "--password", password}, args...)...)
		require.NoError(t, err)
		return stdout
	}
	requireDump := func(output string) {
		t.Helper()
		require.Contains(t, output, "-- pgschema database dump")
		require.Contains(t, output, "CREATE TABLE IF NOT EXISTS users")
	}

	file := filepath.Join(t.TempDir(), "schema.sql")
	stdout := dump("--file", file)
	written, err := os.ReadFile(file)
	require.NoError(t, err, "dump --file must create the file")
	requireDump(string(written))
	require.Empty(t, stdout, "dump --file must not print the dump")

	requireDump(dump())

	// Managed rows go to the same destination as the schema.
	_, err = conn.Exec("CREATE TABLE country (id int PRIMARY KEY); INSERT INTO country VALUES (1)")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile("pgschema.toml", []byte("[data]\ntables = ['country']\n"), 0600))
	stdout = dump()
	require.Contains(t, stdout, "INSERT INTO country (id) VALUES\n    (1);")
	require.Empty(t, dump("--file", file))
	written, err = os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, stdout, string(written))
}
