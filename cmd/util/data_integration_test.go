package util_test

import (
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// The [data] table of the project config reaches the inspector: the tables it
// lists come back with their rows, and without it nothing is loaded.
func TestInspectDatabaseLoadsDataRows(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	conn, host, port, db, user, password := target.CreateDatabase(t)
	_, err := conn.Exec(`
CREATE TABLE country (code text PRIMARY KEY, name text NOT NULL, updated_at timestamptz DEFAULT now());
INSERT INTO country (code, name) VALUES ('US', 'United States'), ('FR', 'France');
CREATE TABLE users (id integer PRIMARY KEY);
INSERT INTO users VALUES (1);
`)
	require.NoError(t, err)

	connection := &util.ConnectionConfig{
		Host: host, Port: port, Database: db, User: user, Password: password, SSLMode: "disable",
	}
	table := func(schemaIR *ir.IR, name string) *ir.Table {
		t.Helper()
		schema, ok := schemaIR.GetSchema("public")
		require.True(t, ok)
		found, ok := schema.GetTable(name)
		require.True(t, ok, "table %q not in IR", name)
		return found
	}

	project := util.Config{Data: &ir.DataConfig{
		Tables:        []string{"country"},
		IgnoreColumns: []string{"updated_at"},
	}}
	schemaIR, err := project.InspectDatabase(connection, "public", "")
	require.NoError(t, err)

	country := table(schemaIR, "country")
	require.True(t, country.DataManaged)
	require.Equal(t, []string{"updated_at"}, country.IgnoredDataColumns)
	var rows [][]string
	for _, row := range country.Rows {
		var values []string
		for _, value := range row.Values {
			require.NotNil(t, value)
			values = append(values, *value)
		}
		rows = append(rows, values)
	}
	require.Equal(t, [][]string{{"FR", "France"}, {"US", "United States"}}, rows)

	users := table(schemaIR, "users")
	require.False(t, users.DataManaged)
	require.Nil(t, users.Rows)

	// The same database without a [data] table.
	schemaIR, err = util.Config{}.InspectDatabase(connection, "public", "")
	require.NoError(t, err)
	country = table(schemaIR, "country")
	require.False(t, country.DataManaged)
	require.Nil(t, country.IgnoredDataColumns)
	require.Nil(t, country.Rows)
}
