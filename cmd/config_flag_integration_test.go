package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/testutil"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// runCLI runs pgschema through the root command and returns what it printed to
// stdout. The commands are package globals, so flags are reset around each run.
func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	command, _, err := RootCmd.Find(args)
	require.NoError(t, err)
	reset := func() {
		command.Flags().VisitAll(func(f *pflag.Flag) {
			if f.Changed {
				require.NoError(t, f.Value.Set(f.DefValue))
				f.Changed = false
			}
		})
	}
	reset()
	defer reset()

	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	require.NoError(t, err)
	defer stdout.Close()
	original := os.Stdout
	os.Stdout = stdout
	defer func() { os.Stdout = original }()

	RootCmd.SetArgs(args)
	runErr := RootCmd.Execute()

	output, err := os.ReadFile(stdout.Name())
	require.NoError(t, err)
	return string(output), runErr
}

// --config selects the config file for dump, plan, and both modes of apply, and
// the pgschema.toml in the current directory is then not read.
func TestConfigFlag(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	conn, host, port, db, user, password := target.CreateDatabase(t)
	exec := func(sql string) {
		t.Helper()
		_, err := conn.Exec(sql)
		require.NoError(t, err)
	}
	exec("CREATE TABLE users (id integer); CREATE TABLE legacy (id integer);")

	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile(util.ConfigFileName, []byte("[ignore]\ntables = ['users']\n"), 0600))
	require.NoError(t, os.Mkdir("conf", 0700))
	config := filepath.Join("conf", "fungi.toml")
	require.NoError(t, os.WriteFile(config, []byte("[ignore]\ntables = ['legacy']\n"), 0600))
	require.NoError(t, os.WriteFile("schema.sql", []byte("CREATE TABLE users (id integer, name text);"), 0600))

	run := func(command string, args ...string) (string, error) {
		t.Helper()
		return runCLI(t, append([]string{command, "--host", host, "--port", strconv.Itoa(port),
			"--db", db, "--user", user, "--password", password}, args...)...)
	}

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
	exec("ALTER TABLE legacy ADD COLUMN note text")
	_, err = run("apply", "--plan", "plan.json", "--auto-approve")
	require.ErrorContains(t, err, "schema fingerprint mismatch")
	_, err = run("apply", "--config", config, "--plan", "plan.json", "--auto-approve")
	require.NoError(t, err)

	require.NoError(t, os.WriteFile("schema.sql", []byte("CREATE TABLE users (id integer, name text, email text);"), 0600))
	_, err = run("apply", "--config", config, "--file", "schema.sql", "--auto-approve")
	require.NoError(t, err)
	exec("SELECT name, email FROM users")
	exec("SELECT note FROM legacy")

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
