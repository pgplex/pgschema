package testutil

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// SessionSettingsSchema has an object of each kind whose inspection depends on
// a session setting: type modifiers and routines are found with patterns that
// hold a backslash, and defaults, constraints, partition bounds, index
// predicates and view definitions are printed by PostgreSQL, which quotes
// names, doubles backslashes and writes times, dates, intervals, floating
// point numbers and binary strings as the session says.
//
// Every literal means the same under any of SessionSettings, so the schema can
// be loaded by a session with any of them: a time has its zone, a date starts
// with the year and an interval has a sign on each part that needs one.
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
CREATE TABLE event (
    id integer PRIMARY KEY,
    at timestamptz NOT NULL DEFAULT '2024-01-01 00:00:00+00',
    day date DEFAULT '2024-03-04',
    span interval DEFAULT '1 day 02:00:00',
    ratio double precision DEFAULT '0.30000000000000004'::double precision,
    raw bytea DEFAULT '\xdeadbeef',
    CONSTRAINT event_after CHECK (at > '2020-01-01 00:00:00+00'::timestamptz AND day > '2020-01-31'::date)
);
CREATE INDEX event_recent ON event (id) WHERE at > '2023-06-01 00:00:00+00'::timestamptz;
CREATE TABLE reading (at timestamptz NOT NULL, v integer) PARTITION BY RANGE (at);
CREATE TABLE reading_2024 PARTITION OF reading FOR VALUES FROM ('2024-01-01 00:00:00+00') TO ('2025-01-01 00:00:00+00');
CREATE VIEW event_recent_spans AS
    SELECT id FROM event
    WHERE at > '2023-06-01 00:00:00+00'::timestamptz AND span > '-1 days +02:00:00'::interval AND raw <> '\x00ff'::bytea
        AND ratio < '0.30000000000000004'::double precision;
`

// SessionSettings are the settings that change what inspecting
// SessionSettingsSchema reads, unless pgschema pins them.
var SessionSettings = []string{
	"standard_conforming_strings = off",
	"quote_all_identifiers = on",
	"TimeZone = 'Asia/Tokyo'",
	"DateStyle = 'SQL, DMY'",
	"IntervalStyle = 'sql_standard'",
	"bytea_output = 'escape'",
	"extra_float_digits = 0",
}

// SetDefault makes a setting the default of the sessions that connect to the
// database from now on. It skips the test when the server refuses the value:
// PostgreSQL 19 no longer turns standard_conforming_strings off.
func (db *Database) SetDefault(t testing.TB, setting string) {
	t.Helper()
	if _, err := db.Conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(db.Name) + " SET " + setting); err != nil {
		t.Skipf("Skipping: the server does not accept %s: %v", setting, err)
	}
}
