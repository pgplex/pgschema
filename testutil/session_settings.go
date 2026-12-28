package testutil

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// SessionSettingsSchema has an object of each kind whose inspection depends on
// a session setting: type modifiers and routines are found with patterns that
// hold a backslash, and defaults, constraints and view definitions are printed
// by PostgreSQL, which quotes names and doubles backslashes as the session
// says.
const SessionSettingsSchema = `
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

// SessionSettings are the settings that change what inspecting
// SessionSettingsSchema reads, unless pgschema pins them.
var SessionSettings = []string{"standard_conforming_strings = off", "quote_all_identifiers = on"}

// SetDefault makes a setting the default of the sessions that connect to the
// database from now on. It skips the test when the server refuses the value:
// PostgreSQL 19 no longer turns standard_conforming_strings off.
func (db *Database) SetDefault(t testing.TB, setting string) {
	t.Helper()
	if _, err := db.Conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(db.Name) + " SET " + setting); err != nil {
		t.Skipf("Skipping: the server does not accept %s: %v", setting, err)
	}
}
