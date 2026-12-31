package cmd

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// --role makes every session on the target run as another role, so new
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
	out, err := run("plan", "--file", "schema.sql", "--role", "setrole_owner", "--output-json", "plan.json", "--output-human", "stdout")
	require.NoError(t, err)
	require.Contains(t, out, "Runs as role setrole_owner (--role), which owns the objects it creates.")
	saved, err := os.ReadFile("plan.json")
	require.NoError(t, err)
	require.Contains(t, string(saved), `"role": "setrole_owner"`)
	_, err = run("apply", "--plan", "plan.json", "--auto-approve")
	require.NoError(t, err)
	require.Equal(t, "item=setrole_owner", owners())

	out, err = run("plan", "--file", "schema.sql", "--role", "setrole_owner")
	require.NoError(t, err)
	require.Contains(t, out, "No changes detected")
	out, err = run("dump", "--role", "setrole_owner")
	require.NoError(t, err)
	require.Contains(t, out, "CREATE TABLE IF NOT EXISTS item")

	// A plan is applied as the role it was made for.
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer);\nCREATE TABLE part (id integer);\n")
	_, err = run("plan", "--file", "schema.sql", "--role", "setrole_owner", "--output-json", "plan.json")
	require.NoError(t, err)
	_, err = run("apply", "--plan", "plan.json", "--auto-approve", "--role", "setrole_other")
	require.ErrorContains(t, err, "the plan was made with --role setrole_owner, not setrole_other")
	_, err = run("plan", "--file", "schema.sql", "--output-json", "login.json")
	require.NoError(t, err)
	_, err = run("apply", "--plan", "login.json", "--auto-approve", "--role", "setrole_owner")
	require.ErrorContains(t, err, "the plan was made without --role, not with setrole_owner")
	require.Equal(t, "item=setrole_owner", owners())

	// apply --file plans and applies as the role.
	_, err = run("apply", "--file", "schema.sql", "--auto-approve", "--role", "setrole_owner")
	require.NoError(t, err)
	require.Equal(t, "item=setrole_owner, part=setrole_owner", owners())

	// The role must exist, and the login must be allowed to become it.
	for role, problem := range map[string]string{
		"setrole_missing": `role "setrole_missing" does not exist`,
		"setrole_other":   `permission denied to set role "setrole_other"`,
	} {
		for _, command := range [][]string{{"plan", "--file", "schema.sql"}, {"dump"}, {"apply", "--file", "schema.sql", "--auto-approve"}} {
			_, err := run(command[0], append(command[1:], "--role", role)...)
			require.ErrorContains(t, err, "--role "+role, "%v", command)
			require.ErrorContains(t, err, problem, "%v", command)
		}
	}

	// The role is the one running the plan, so the plan may not alter it.
	writeFile(t, "pgschema.toml", "[cluster.roles.setrole_owner]\ncreatedb = true\nmembers = [\"setrole_login\"]\n")
	_, err = run("plan", "--file", "schema.sql", "--role", "setrole_owner")
	require.ErrorContains(t, err, "setrole_owner, which is the role running it")
}

// A role is shown every object of the schema, whatever its privileges on it. A
// plan must not create what is already there, and a dump must not leave it out.
func TestSetRole_ObjectsOfAnotherRole(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE unseen_owner;
		CREATE ROLE unseen_login LOGIN PASSWORD 'pw';
		GRANT unseen_owner TO unseen_login;
		GRANT CREATE ON SCHEMA public TO unseen_owner;

		-- No privilege at all.
		CREATE TABLE tier (code text PRIMARY KEY, price numeric(10,2) NOT NULL DEFAULT 0, label varchar(40));
		CREATE VIEW tier_code AS SELECT code FROM tier;
		-- A privilege on one column only.
		CREATE TABLE note (id integer GENERATED ALWAYS AS IDENTITY, body text);
		GRANT SELECT (id) ON note TO PUBLIC;
		-- Routines nobody but their owner may run.
		CREATE FUNCTION secret() RETURNS integer LANGUAGE sql AS 'SELECT 1';
		REVOKE EXECUTE ON FUNCTION secret() FROM PUBLIC;
		CREATE PROCEDURE cleanup() LANGUAGE sql AS 'SELECT 1';
		REVOKE EXECUTE ON PROCEDURE cleanup() FROM PUBLIC;
	`)
	t.Cleanup(func() {
		_, _ = db.Conn.Exec("REVOKE CREATE ON SCHEMA public FROM unseen_owner")
	})
	login := db.as("unseen_login", "pw")
	asRole := func(command string, args ...string) (string, error) {
		t.Helper()
		return login.cli(t, command, append([]string{"--schema", "public", "--role", "unseen_owner"}, args...)...)
	}

	// The dump is the one the owner of the objects gets.
	want, err := db.cli(t, "dump", "--schema", "public")
	require.NoError(t, err)
	got, err := asRole("dump")
	require.NoError(t, err)
	require.Equal(t, want, got)

	// Nothing to do for the objects as they are.
	writeFile(t, "schema.sql", want)
	out, err := asRole("plan", "--file", "schema.sql")
	require.NoError(t, err)
	require.Contains(t, out, "No changes detected")

	// A new table is the only thing a plan adds.
	writeFile(t, "schema.sql", want+"\nCREATE TABLE item (id integer);\n")
	out, err = asRole("plan", "--file", "schema.sql", "--output-human", "stdout")
	require.NoError(t, err)
	require.Contains(t, out, "Plan: 1 to add.")
	require.Contains(t, out, "+ item")
	require.NotContains(t, out, "tier")

	// A schema the role has no privilege on is there all the same.
	db.Exec(t, `
		CREATE SCHEMA unseen;
		CREATE TABLE unseen.ledger (id integer PRIMARY KEY, amount numeric(12,2));
	`)
	want, err = db.cli(t, "dump", "--schema", "unseen")
	require.NoError(t, err)
	got, err = login.cli(t, "dump", "--schema", "unseen", "--role", "unseen_owner")
	require.NoError(t, err)
	require.Equal(t, want, got)
}
