package plan

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

// sessionSettingsSchema has an object of each kind whose inspection depends on
// a session setting: type modifiers and routines are found with patterns that
// hold a backslash, and defaults, constraints and view definitions are printed
// by PostgreSQL, which quotes names and doubles backslashes as the session
// says.
const sessionSettingsSchema = `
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

// setDatabaseDefault makes a setting the default of the sessions that connect
// to the database from now on. It skips the test when the server refuses the
// value: PostgreSQL 19 no longer turns standard_conforming_strings off.
func setDatabaseDefault(t *testing.T, conn *sql.DB, database, setting string) {
	t.Helper()
	if _, err := conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(database) + " SET " + setting); err != nil {
		t.Skipf("Skipping: the server does not accept %s: %v", setting, err)
	}
}

// The plan is the same whatever the databases have standard_conforming_strings
// and quote_all_identifiers set to: both change the text PostgreSQL gives for
// what is inspected, and the first also what pgschema's own queries mean.
func TestPlan_SameUnderSessionSettingsOfTheDatabases(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, setting := range []string{"standard_conforming_strings = off", "quote_all_identifiers = on"} {
		for _, where := range []string{"target", "plan database", "both"} {
			t.Run(setting+" in "+where, func(t *testing.T) {
				target, host, port, database, user, password := sharedTarget.CreateDatabase(t)
				planDB, planHost, planPort, planDatabase, planUser, planPassword := sharedPlanDB.CreateDatabase(t)
				_, err := target.Exec(sessionSettingsSchema)
				require.NoError(t, err)
				if where != "plan database" {
					setDatabaseDefault(t, target, database, setting)
				}
				if where != "target" {
					setDatabaseDefault(t, planDB, planDatabase, setting)
				}

				schemaFile := filepath.Join(t.TempDir(), "schema.sql")
				require.NoError(t, os.WriteFile(schemaFile, []byte(sessionSettingsSchema), 0644))
				config := &PlanConfig{
					Host: host, Port: port, DB: database, User: user, Password: password,
					Schema: "public", File: schemaFile, ApplicationName: "pgschema-test",
					PlanDBHost: planHost, PlanDBPort: planPort, PlanDBDatabase: planDatabase,
					PlanDBUser: planUser, PlanDBPassword: planPassword,
				}
				provider, err := CreateDesiredStateProvider(config)
				require.NoError(t, err)
				defer provider.Stop()

				migration, err := GeneratePlan(config, provider)
				require.NoError(t, err)
				require.Empty(t, migration.ToSQL(plan.SQLFormatRaw))
			})
		}
	}
}
