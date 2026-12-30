package cmd

import (
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// The target database has its own session settings, from ALTER DATABASE or
// ALTER ROLE, and the embedded plan database has PostgreSQL's defaults. Both
// are read the same: the plan after an apply is empty, and so is the plan of
// what dump wrote.
func TestSessionSettingsOfTheTarget(t *testing.T) {
	for _, setting := range testutil.SessionSettings {
		t.Run(setting, func(t *testing.T) {
			db := newTargetDB(t)
			db.SetDefault(t, setting)

			writeFile(t, "schema.sql", testutil.SessionSettingsSchema)
			db.apply(t, "public", db.plan(t, "public"))
			db.requireNoChanges(t, "public")

			dump, err := db.cli(t, "dump")
			require.NoError(t, err)
			writeFile(t, "schema.sql", dump)
			db.requireNoChanges(t, "public")
		})
	}
}

// A setting of the role that logs in, or of PGOPTIONS, is in force for the
// target's sessions like one of the database.
func TestSessionSettingsOfTheTarget_FromRoleAndPGOPTIONS(t *testing.T) {
	t.Run("role", func(t *testing.T) {
		db := newTargetDB(t)
		db.Exec(t, `
			CREATE ROLE berlin_login LOGIN SUPERUSER PASSWORD 'pw';
			ALTER ROLE berlin_login SET TimeZone = 'Europe/Berlin';
		`)
		login := db.as("berlin_login", "pw")

		writeFile(t, "schema.sql", testutil.SessionSettingsSchema)
		login.apply(t, "public", login.plan(t, "public"))
		login.requireNoChanges(t, "public")
	})

	t.Run("PGOPTIONS", func(t *testing.T) {
		db := newTargetDB(t)
		t.Setenv("PGOPTIONS", "-c TimeZone=America/New_York")

		writeFile(t, "schema.sql", testutil.SessionSettingsSchema)
		_, err := db.cli(t, "apply", "--file", "schema.sql", "--auto-approve")
		require.NoError(t, err)
		out, err := db.cli(t, "plan", "--file", "schema.sql")
		require.NoError(t, err)
		require.Contains(t, out, "No changes detected")
	})
}

// Only inspection pins the time zone. A migration runs under the settings of
// the target, so a cast it makes reads the text of a column in the time zone
// of that database.
func TestSessionSettingsOfTheTarget_KeptByApply(t *testing.T) {
	db := newTargetDB(t)
	db.SetDefault(t, "TimeZone = 'Asia/Tokyo'")
	db.Exec(t, `
		CREATE TABLE visit (id integer PRIMARY KEY, at text);
		INSERT INTO visit VALUES (1, '2024-01-01 00:00:00');
	`)

	writeFile(t, "schema.sql", `CREATE TABLE visit (id integer PRIMARY KEY, at timestamptz);`)
	db.apply(t, "public", db.plan(t, "public"))
	db.requireNoChanges(t, "public")

	var at string
	require.NoError(t, db.Conn.QueryRow(
		`SELECT to_char(at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS') FROM visit`).Scan(&at))
	require.Equal(t, "2023-12-31 15:00:00", at)
}
