package dump

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

// The dump of a database does not depend on what the database has
// standard_conforming_strings and quote_all_identifiers set to.
func TestDump_SameUnderSessionSettingsOfTheDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	const schemaSQL = `
CREATE TYPE mood AS ENUM ('happy', 'sad');
CREATE TYPE floatrange AS RANGE (subtype = float8);
CREATE DOMAIN price AS numeric(10,2) CHECK (VALUE >= 0);
CREATE TYPE dims AS (w numeric(6,2), label varchar(20));
CREATE TABLE color (
    id serial PRIMARY KEY,
    name varchar(10) NOT NULL DEFAULT 'a\b',
    codes varchar(5)[],
    amount numeric(10,2),
    cost price,
    size dims,
    feeling mood DEFAULT 'happy',
    path text CHECK (path <> 'c:\tmp'),
    span floatrange
);
COMMENT ON TABLE color IS 'back\slash';
CREATE INDEX color_lower ON color (lower(name));
CREATE FUNCTION add_one(n integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT AS $$ SELECT n + 1 $$;
CREATE PROCEDURE touch(n integer) LANGUAGE plpgsql AS $$ BEGIN NULL; END $$;
CREATE AGGREGATE total(numeric) (SFUNC = numeric_add, STYPE = numeric, INITCOND = '0');
CREATE VIEW color_names AS SELECT id, name FROM color WHERE name <> 'x\y';
`
	for _, setting := range []string{"standard_conforming_strings = off", "quote_all_identifiers = on"} {
		t.Run(setting, func(t *testing.T) {
			conn, host, port, database, user, password := sharedPG.CreateDatabase(t)
			_, err := conn.Exec(schemaSQL)
			require.NoError(t, err)
			config := &DumpConfig{Host: host, Port: port, DB: database, User: user, Password: password, Schema: "public"}

			before, err := ExecuteDump(config)
			require.NoError(t, err)
			require.Contains(t, before, "varchar(10)")
			require.Contains(t, before, "add_one")

			if _, err := conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(database) + " SET " + setting); err != nil {
				t.Skipf("Skipping: the server does not accept %s: %v", setting, err)
			}
			after, err := ExecuteDump(config)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}
