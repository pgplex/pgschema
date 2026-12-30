package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// PGOPTIONS can make the login run as another role. The role exists on the
// target only, so the setting must not reach the embedded plan database,
// which would refuse the connection.
func TestPGOptionsRole(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE ROLE pgoptions_owner;
		CREATE ROLE pgoptions_login LOGIN PASSWORD 'pw';
		GRANT pgoptions_owner TO pgoptions_login;
		GRANT CREATE ON SCHEMA public TO pgoptions_owner;
	`)
	t.Cleanup(func() {
		_, _ = db.Conn.Exec("DROP TABLE IF EXISTS public.item; REVOKE CREATE ON SCHEMA public FROM pgoptions_owner")
	})
	login := db.as("pgoptions_login", "pw")
	writeFile(t, "schema.sql", "CREATE TABLE item (id serial PRIMARY KEY);\n")
	t.Setenv("PGOPTIONS", "-c role=pgoptions_owner")

	out, err := login.cli(t, "plan", "--schema", "public", "--file", "schema.sql")
	require.NoError(t, err)
	require.Contains(t, out, "CREATE TABLE IF NOT EXISTS item")

	_, err = login.cli(t, "apply", "--schema", "public", "--file", "schema.sql", "--auto-approve")
	require.NoError(t, err)
	var owners string
	require.NoError(t, db.Conn.QueryRow(`
		SELECT string_agg(c.relname || '=' || pg_get_userbyid(c.relowner), ', ' ORDER BY c.relname)
		FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'S')`).Scan(&owners))
	require.Equal(t, "item=pgoptions_owner, item_id_seq=pgoptions_owner", owners)

	out, err = login.cli(t, "plan", "--schema", "public", "--file", "schema.sql")
	require.NoError(t, err)
	require.Contains(t, out, "No changes detected")

	out, err = login.cli(t, "dump", "--schema", "public")
	require.NoError(t, err)
	require.Contains(t, out, "CREATE TABLE IF NOT EXISTS item")
}
