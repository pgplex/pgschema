package apply

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The statements of a plan leave the objects of the target schema unqualified,
// and plan and the fingerprint check read the target schema by name. Apply has
// to run the statements where they were read: a search_path set for the role
// or the database, with another schema ahead of the target, must not send them
// there.
func TestApplyCommand_IgnoresDefaultSearchPath(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	// columns returns the columns of a table, in position order.
	columns := func(t *testing.T, conn *sql.DB, schema, table string) []string {
		t.Helper()
		rows, err := conn.QueryContext(ctx, `
			SELECT column_name FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2 ORDER BY ordinal_position`, schema, table)
		require.NoError(t, err)
		defer rows.Close()
		names := []string{}
		for rows.Next() {
			var name string
			require.NoError(t, rows.Scan(&name))
			names = append(names, name)
		}
		require.NoError(t, rows.Err())
		return names
	}

	tests := []struct {
		name string
		// setDefault sets the search_path that new sessions start with.
		setDefault func(dbname, user string) string
		target     string
	}{
		{
			name: "role default, target public",
			setDefault: func(_, user string) string {
				return `ALTER ROLE "` + user + `" SET search_path = audit, public`
			},
			target: "public",
		},
		{
			name: "database default, target public",
			setDefault: func(dbname, _ string) string {
				return `ALTER DATABASE "` + dbname + `" SET search_path = audit, public`
			},
			target: "public",
		},
		{
			name: "role default, target another schema",
			setDefault: func(_, user string) string {
				return `ALTER ROLE "` + user + `" SET search_path = audit, public`
			},
			target: "app",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The default applies to every new session of the server, so each
			// case has a server of its own.
			embeddedPG := testutil.SetupPostgres(t)
			defer embeddedPG.Stop()
			setup, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
			defer setup.Close()

			_, err := setup.ExecContext(ctx, `
				CREATE SCHEMA audit;
				CREATE SCHEMA app;
				CREATE TABLE audit.users (id integer PRIMARY KEY);
				CREATE TABLE `+tt.target+`.users (id integer PRIMARY KEY, name text);
			`)
			require.NoError(t, err)
			_, err = setup.ExecContext(ctx, tt.setDefault(dbname, user))
			require.NoError(t, err)

			// A new connection, to show that the default is in force.
			conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, embeddedPG)
			defer conn.Close()
			var path string
			require.NoError(t, conn.QueryRowContext(ctx, "SHOW search_path").Scan(&path))
			require.Equal(t, "audit, public", path, "the default search_path is not in force")

			schemaFile := filepath.Join(t.TempDir(), "schema.sql")
			require.NoError(t, os.WriteFile(schemaFile, []byte(`
				CREATE TABLE users (id integer PRIMARY KEY, name text, email text);
				CREATE TABLE orders (id integer PRIMARY KEY, user_id integer REFERENCES users (id));
			`), 0644))

			planConfig := &planCmd.PlanConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password,
				Schema: tt.target, File: schemaFile, ApplicationName: "pgschema",
			}
			migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
			require.NoError(t, err)

			err = ApplyMigration(&ApplyConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password,
				Schema: tt.target, Plan: migrationPlan, AutoApprove: true, Quiet: true,
				ApplicationName: "pgschema",
			}, nil)
			require.NoError(t, err)

			assert.Equal(t, []string{"id", "name", "email"}, columns(t, conn, tt.target, "users"),
				"the column was not added to %s.users", tt.target)
			assert.Equal(t, []string{"id", "user_id"}, columns(t, conn, tt.target, "orders"),
				"the table was not created in %s", tt.target)
			assert.Equal(t, []string{"id"}, columns(t, conn, "audit", "users"),
				"audit.users was changed")
			assert.Empty(t, columns(t, conn, "audit", "orders"), "orders was created in audit")

			// The foreign key of orders references the users of the target.
			var referenced string
			require.NoError(t, conn.QueryRowContext(ctx, `
				SELECT confrelid::regclass::text FROM pg_constraint
				WHERE contype = 'f' AND conrelid = to_regclass($1)`, tt.target+".orders").Scan(&referenced))
			// Qualified, since audit.users is ahead of it on this session's path.
			assert.Equal(t, tt.target+".users", referenced)

			// Nothing is left to do.
			again, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
			require.NoError(t, err)
			assert.False(t, again.HasAnyChanges(), "a second plan still has changes:\n%s", again.HumanColored(false))
		})
	}
}
