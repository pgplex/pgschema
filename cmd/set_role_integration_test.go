package cmd

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// --set-role makes every session on the target run as another role, so new
// objects belong to it. The role does not exist on the plan database, which
// never gets the switch.
func TestSetRole(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE setrole_owner;
		CREATE ROLE setrole_other;
		CREATE ROLE setrole_login LOGIN PASSWORD 'pw';
		GRANT setrole_owner TO setrole_login;
		GRANT CREATE ON SCHEMA public TO setrole_owner;
	`)
	t.Cleanup(func() {
		_, _ = db.Conn.Exec("DROP TABLE IF EXISTS public.item, public.part; REVOKE CREATE ON SCHEMA public FROM setrole_owner")
	})
	login := db.as("setrole_login", "pw")
	owners := func() string {
		t.Helper()
		var found string
		require.NoError(t, db.Conn.QueryRow(`
			SELECT COALESCE(string_agg(c.relname || '=' || pg_get_userbyid(c.relowner), ', ' ORDER BY c.relname), '')
			FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r'`).Scan(&found))
		return found
	}
	run := func(command string, args ...string) (string, error) {
		t.Helper()
		return login.cli(t, command, append([]string{"--schema", "public"}, args...)...)
	}

	// A saved plan records the role, and apply uses it without being told again.
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer);\n")
	out, err := run("plan", "--file", "schema.sql", "--set-role", "setrole_owner", "--output-json", "plan.json", "--output-human", "stdout")
	require.NoError(t, err)
	require.Contains(t, out, "Runs as role setrole_owner (--set-role), which owns the objects it creates.")
	saved, err := os.ReadFile("plan.json")
	require.NoError(t, err)
	require.Contains(t, string(saved), `"set_role": "setrole_owner"`)
	_, err = run("apply", "--plan", "plan.json", "--auto-approve")
	require.NoError(t, err)
	require.Equal(t, "item=setrole_owner", owners())

	out, err = run("plan", "--file", "schema.sql", "--set-role", "setrole_owner")
	require.NoError(t, err)
	require.Contains(t, out, "No changes detected")
	out, err = run("dump", "--set-role", "setrole_owner")
	require.NoError(t, err)
	require.Contains(t, out, "CREATE TABLE IF NOT EXISTS item")

	// A plan is applied as the role it was made for.
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer);\nCREATE TABLE part (id integer);\n")
	_, err = run("plan", "--file", "schema.sql", "--set-role", "setrole_owner", "--output-json", "plan.json")
	require.NoError(t, err)
	_, err = run("apply", "--plan", "plan.json", "--auto-approve", "--set-role", "setrole_other")
	require.ErrorContains(t, err, "the plan was made with --set-role setrole_owner, not setrole_other")
	_, err = run("plan", "--file", "schema.sql", "--output-json", "login.json")
	require.NoError(t, err)
	_, err = run("apply", "--plan", "login.json", "--auto-approve", "--set-role", "setrole_owner")
	require.ErrorContains(t, err, "the plan was made without --set-role, not with setrole_owner")
	require.Equal(t, "item=setrole_owner", owners())

	// apply --file plans and applies as the role.
	_, err = run("apply", "--file", "schema.sql", "--auto-approve", "--set-role", "setrole_owner")
	require.NoError(t, err)
	require.Equal(t, "item=setrole_owner, part=setrole_owner", owners())

	// The role must exist, and the login must be allowed to become it.
	for role, problem := range map[string]string{
		"setrole_missing": `role "setrole_missing" does not exist`,
		"setrole_other":   `permission denied to set role "setrole_other"`,
	} {
		for _, command := range [][]string{{"plan", "--file", "schema.sql"}, {"dump"}, {"apply", "--file", "schema.sql", "--auto-approve"}} {
			_, err := run(command[0], append(command[1:], "--set-role", role)...)
			require.ErrorContains(t, err, "--set-role "+role, "%v", command)
			require.ErrorContains(t, err, problem, "%v", command)
		}
	}

	// The role is the one running the plan, so the plan may not alter it.
	writeFile(t, "pgschema.toml", "[cluster.roles.setrole_owner]\ncreatedb = true\nmembers = [\"setrole_login\"]\n")
	_, err = run("plan", "--file", "schema.sql", "--set-role", "setrole_owner")
	require.ErrorContains(t, err, "setrole_owner, which is the role running it")
}
