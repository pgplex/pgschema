package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/stretchr/testify/require"
)

// --config selects the config file for dump, plan, and both modes of apply, and
// the pgschema.toml in the current directory is then not read.
func TestConfigFlag(t *testing.T) {
	db := newTargetDB(t)
	run := func(command string, args ...string) (string, error) { t.Helper(); return db.cli(t, command, args...) }
	db.Exec(t, "CREATE TABLE users (id integer); CREATE TABLE legacy (id integer);")

	writeFile(t, util.ConfigFileName, "[ignore]\ntables = ['users']\n")
	require.NoError(t, os.Mkdir("conf", 0700))
	config := filepath.Join("conf", "fungi.toml")
	writeFile(t, config, "[ignore]\ntables = ['legacy']\n")
	writeFile(t, "schema.sql", "CREATE TABLE users (id integer, name text);")

	output, err := run("dump", "--config", config)
	require.NoError(t, err)
	require.Contains(t, output, "users")
	require.NotContains(t, output, "legacy")

	// Without the flag, pgschema.toml still applies.
	output, err = run("dump")
	require.NoError(t, err)
	require.Contains(t, output, "legacy")
	require.NotContains(t, output, "users")

	output, err = run("plan", "--config", config, "--file", "schema.sql", "--output-sql", "stdout")
	require.NoError(t, err)
	require.Contains(t, output, "ALTER TABLE users ADD COLUMN name text")
	require.NotContains(t, output, "legacy")

	_, err = run("plan", "--config", config, "--file", "schema.sql", "--output-json", "plan.json")
	require.NoError(t, err)

	// The fingerprint covers what the config does not ignore, so applying a
	// saved plan needs the same config it was generated with.
	db.Exec(t, "ALTER TABLE legacy ADD COLUMN note text")
	_, err = run("apply", "--plan", "plan.json", "--auto-approve")
	require.ErrorContains(t, err, "schema fingerprint mismatch")
	_, err = run("apply", "--config", config, "--plan", "plan.json", "--auto-approve")
	require.NoError(t, err)

	writeFile(t, "schema.sql", "CREATE TABLE users (id integer, name text, email text);")
	_, err = run("apply", "--config", config, "--file", "schema.sql", "--auto-approve")
	require.NoError(t, err)
	db.Exec(t, "SELECT name, email FROM users")
	db.Exec(t, "SELECT note FROM legacy")

	for _, command := range [][]string{
		{"dump"},
		{"plan", "--file", "schema.sql"},
		{"apply", "--file", "schema.sql", "--auto-approve"},
		{"apply", "--plan", "plan.json", "--auto-approve"},
	} {
		_, err = run(command[0], append(command[1:], "--config", "missing.toml")...)
		require.ErrorContains(t, err, "missing.toml")
		_, err = run(command[0], append(command[1:], "--config", "")...)
		require.ErrorContains(t, err, "--config requires a file path")
	}
}

// In single-file mode, dump writes to --file when it is given and to stdout
// otherwise.
func TestDumpSingleFileOutput(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, "CREATE TABLE users (id integer);")
	requireDump := func(output string) {
		t.Helper()
		require.Contains(t, output, "-- pgschema database dump")
		require.Contains(t, output, "CREATE TABLE IF NOT EXISTS users")
	}

	stdout, err := db.cli(t, "dump", "--file", "schema.sql")
	require.NoError(t, err)
	written, err := os.ReadFile("schema.sql")
	require.NoError(t, err, "dump --file must create the file")
	requireDump(string(written))
	require.Empty(t, stdout, "dump --file must not print the dump")

	stdout, err = db.cli(t, "dump")
	require.NoError(t, err)
	requireDump(stdout)

	// Managed rows go to the same destination as the schema.
	db.Exec(t, "CREATE TABLE country (id int PRIMARY KEY); INSERT INTO country VALUES (1)")
	writeFile(t, "pgschema.toml", "[data]\ntables = ['country']\n")
	stdout, err = db.cli(t, "dump")
	require.NoError(t, err)
	require.Contains(t, stdout, "INSERT INTO country (id) VALUES\n    (1);")
	_, err = db.cli(t, "dump", "--file", "schema.sql")
	require.NoError(t, err)
	written, err = os.ReadFile("schema.sql")
	require.NoError(t, err)
	require.Equal(t, stdout, string(written))
}
