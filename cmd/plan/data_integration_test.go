package plan

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

// planWithDataConfig plans the desired state against a target database built
// from targetSQL, with the given pgschema.toml.
func planWithDataConfig(t *testing.T, targetSQL, desiredSQL, projectConfig string) (*plan.Plan, error) {
	t.Helper()
	return planSchemaWithDataConfig(t, "public", targetSQL, desiredSQL, projectConfig)
}

// planSchemaWithDataConfig is planWithDataConfig for a schema other than
// public. targetSQL runs with that schema, already created, as search_path.
func planSchemaWithDataConfig(t *testing.T, schema, targetSQL, desiredSQL, projectConfig string) (*plan.Plan, error) {
	t.Helper()
	config := dataPlanConfig(t, schema, targetSQL, desiredSQL, projectConfig)
	usePlanDatabase(t, config)
	return generateDataPlan(t, config)
}

// dataPlanConfig builds the target database from targetSQL and writes the
// schema file and pgschema.toml. The config names no plan database, so plan
// starts an embedded one; see usePlanDatabase.
func dataPlanConfig(t *testing.T, schema, targetSQL, desiredSQL, projectConfig string) *PlanConfig {
	t.Helper()
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	conn, host, port, dbname, user, password := sharedTarget.CreateDatabase(t)
	quoted := ir.QuoteIdentifier(schema)
	_, err := conn.Exec("CREATE SCHEMA IF NOT EXISTS " + quoted + "; SET search_path = " + quoted + "; " + targetSQL)
	require.NoError(t, err)

	dir := t.TempDir()
	schemaFile := filepath.Join(dir, "schema.sql")
	require.NoError(t, os.WriteFile(schemaFile, []byte(desiredSQL), 0644))
	configFile := filepath.Join(dir, "pgschema.toml")
	require.NoError(t, os.WriteFile(configFile, []byte(projectConfig), 0644))

	return &PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: schema, File: schemaFile, ConfigFile: configFile, ApplicationName: "pgschema-test",
	}
}

// usePlanDatabase points the config at a new database of the shared plan
// server and returns a connection to it.
func usePlanDatabase(t *testing.T, config *PlanConfig) *sql.DB {
	t.Helper()
	conn, host, port, database, user, password := sharedPlanDB.CreateDatabase(t)
	config.PlanDBHost, config.PlanDBPort, config.PlanDBDatabase = host, port, database
	config.PlanDBUser, config.PlanDBPassword = user, password
	return conn
}

func generateDataPlan(t *testing.T, config *PlanConfig) (*plan.Plan, error) {
	t.Helper()
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	return GeneratePlan(config, provider)
}

// captureWarnings collects what plan writes to its warning writer.
func captureWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var warnings bytes.Buffer
	previous := warningWriter
	warningWriter = &warnings
	t.Cleanup(func() { warningWriter = previous })
	return &warnings
}

const (
	countryTable  = `CREATE TABLE country (code text PRIMARY KEY, name text);`
	countryRows   = `INSERT INTO country VALUES ('AU', 'Australia'), ('NZ', 'New Zealand');`
	countryListed = "[data]\ntables = ['country']\n"
)

// Each case is refused by another of the checks that GeneratePlan makes; the
// cases of one check are in the tests of its function.
func TestPlan_RejectsUnsafeDataPlans(t *testing.T) {
	const visit = `CREATE TABLE visit (id integer PRIMARY KEY, code text REFERENCES country (code) ON DELETE CASCADE);`
	for name, tc := range map[string]struct{ target, desired, want string }{
		"no primary key": {
			desired: `CREATE TABLE country (code text);`,
			want:    `table "country" has no primary key`,
		},
		"no rows in the schema files": {
			target:  countryTable + countryRows,
			desired: countryTable,
			want:    `table "country" has no rows in the schema files`,
		},
		"foreign key action": {
			target:  countryTable + countryRows + visit,
			desired: countryTable + `INSERT INTO country VALUES ('AU', 'Australia');` + visit,
			want:    `with ON DELETE CASCADE`,
		},
		"temporary schema in a value": {
			desired: countryTable + `INSERT INTO country VALUES ('AU', current_schema());`,
			want:    `the value of column "name" in the row with primary key (AU) was changed while loading`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, tc.target, tc.desired, countryListed)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// The rows of a table the plan creates are inserted under a guard as well.
func TestPlan_DataTableNewToTarget(t *testing.T) {
	migration, err := planWithDataConfig(t, ``, countryTable+countryRows, countryListed)
	require.NoError(t, err)
	require.Len(t, migration.DataGuards, 1)
	require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "INSERT INTO country (code, name) VALUES ('AU', 'Australia');")
}

// The types of a schema whose name needs quoting are spelled in two ways, and
// are the same types: rows that read the same need no statement.
func TestPlan_NoRowChangeForTypesInSchemaThatNeedsQuoting(t *testing.T) {
	const lookups = `
CREATE TYPE mood AS ENUM ('happy', 'sad');
CREATE DOMAIN any_mood AS mood;
CREATE TYPE span AS RANGE (subtype = integer);
CREATE TYPE pair AS (a integer, b text);
CREATE TABLE t (id integer PRIMARY KEY, w mood, x any_mood, y span, z pair, zz pair[]);
INSERT INTO t VALUES (1, 'sad', 'sad', '[1,5)', '(1,x)', '{"(1,x)"}');
`
	for _, schema := range []string{"My Schema", "public"} {
		t.Run(schema, func(t *testing.T) {
			migration, err := planSchemaWithDataConfig(t, schema, lookups, lookups, "[data]\ntables = ['t']\n")
			require.NoError(t, err)
			require.Empty(t, migration.ToSQL(plan.SQLFormatRaw))
		})
	}
}

// The key types of the two states are spelled differently when the schema
// name needs quoting: "My Schema".status in the database and My Schema.status
// in the desired state. They are the same type.
func TestPlan_SameEnumKeyInSchemaThatNeedsQuoting(t *testing.T) {
	const lookups = `
CREATE TYPE status AS ENUM ('active', 'retired');
CREATE TABLE status_label (status status PRIMARY KEY, label text);
INSERT INTO status_label VALUES ('active', 'Active');
`
	for _, schema := range []string{"My Schema", "public"} {
		t.Run(schema, func(t *testing.T) {
			_, err := planSchemaWithDataConfig(t, schema, lookups, lookups, "[data]\ntables = ['status_label']\n")
			require.NoError(t, err)
		})
	}
}

// loadDataRows loads the schema files as plan does and returns the rows of a
// table listed under [data], as text.
func loadDataRows(t *testing.T, config *PlanConfig, provider postgres.DesiredStateProvider, desiredSQL, table string) [][]any {
	t.Helper()
	projectConfig := &util.Config{Data: &ir.DataConfig{Tables: []string{table}}}
	desired, schema, err := loadDesiredState(context.Background(), config, provider, projectConfig, desiredSQL)
	require.NoError(t, err)
	loaded := desired.Schemas[schema].Tables[table]
	require.NotNil(t, loaded, "table %q is not in the desired state", table)
	require.NotNil(t, loaded.Rows, "rows of table %q were not read", table)

	result := make([][]any, len(loaded.Rows))
	for i, row := range loaded.Rows {
		result[i] = make([]any, len(row.Values))
		for j, value := range row.Values {
			if value != nil {
				result[i][j] = *value
			}
		}
	}
	return result
}

// The session that loads the schema files pins the settings that decide how
// the text of a row is read where no setting of a default configuration
// would read it otherwise: a row is then the same whatever the plan database
// defaults to. The settings that only decide how a value is printed are left
// alone, and the text printed under them reads back the same under any.
func TestLoadDesiredState_PinsWhatLiteralsMean(t *testing.T) {
	const sampleSQL = `
CREATE TABLE sample (id integer PRIMARY KEY, tags text[], amount money, path text, at timestamptz, day date, span interval);
INSERT INTO sample VALUES (1, '{a,NULL}', '12,50', 'C:\\temp', '2024-03-10 12:00:00+00', '2024-01-02', '-1 days +04:00:00');
`
	// Pinned: under array_nulls = off the second element is the string NULL,
	// where the decimal separator of money is a comma the amount is 12.50, and
	// under standard_conforming_strings = off two backslashes are one.
	// Not pinned, and the same all the same: a time with its zone, a date
	// with the year first and an interval with its signs, which is how the
	// rows of a database are printed. Without the + the hours would be
	// negative too under IntervalStyle sql_standard.
	want := [][]any{{"1", "{a,NULL}", "$1,250.00", `C:\\temp`, "2024-03-10 12:00:00+00", "2024-01-02", "-1 days +04:00:00"}}
	const probe = `DO $$ BEGIN
    IF current_setting('array_nulls') <> 'off' OR current_setting('DateStyle') <> 'German, DMY' THEN
        RAISE EXCEPTION 'the changed defaults are not in effect';
    END IF;
END $$;`

	defaults := func(t *testing.T, conn *sql.DB) []string {
		settings := []string{"array_nulls = off", "DateStyle = 'German, DMY'", "TimeZone = 'Asia/Tokyo'", "IntervalStyle = 'sql_standard'"}
		// Which locales exist depends on the machine.
		if locale := commaDecimalMonetaryLocale(t, conn); locale != "" {
			t.Logf("lc_monetary = %s", locale)
			settings = append(settings, "lc_monetary = '"+locale+"'")
		} else {
			t.Log("Skipping the lc_monetary part: no locale on this machine reads 12,50 as 12.50")
		}
		return settings
	}
	// requireDefaults waits until the session the provider loads schema files
	// in has the changed defaults. Without that, the test would prove nothing.
	requireDefaults := func(t *testing.T, provider postgres.DesiredStateProvider) {
		t.Helper()
		require.Eventually(t, func() bool {
			return provider.ApplySchema(context.Background(), "public", probe, "") == nil
		}, 10*time.Second, 50*time.Millisecond, "the plan database session does not have the changed defaults")
	}

	t.Run("external plan database", func(t *testing.T) {
		config := dataPlanConfig(t, "public", ``, ``, ``)
		planDB := usePlanDatabase(t, config)
		settings := defaults(t, planDB)
		// PostgreSQL 19 has the setting but accepts no value other than on.
		var versionNum int
		require.NoError(t, planDB.QueryRow("SELECT current_setting('server_version_num')::integer").Scan(&versionNum))
		if versionNum < 190000 {
			settings = append(settings, "standard_conforming_strings = off")
		}
		for _, setting := range settings {
			_, err := planDB.Exec("ALTER DATABASE " + config.PlanDBDatabase + " SET " + setting)
			require.NoError(t, err)
		}
		provider, err := CreateDesiredStateProvider(config)
		require.NoError(t, err)
		defer provider.Stop()
		requireDefaults(t, provider)

		require.Equal(t, want, loadDataRows(t, config, provider, sampleSQL, "sample"))
	})

	t.Run("embedded plan database", func(t *testing.T) {
		config := dataPlanConfig(t, "public", ``, ``, ``)
		provider, err := CreateDesiredStateProvider(config)
		require.NoError(t, err)
		defer provider.Stop()
		require.IsType(t, &postgres.EmbeddedPostgres{}, provider)

		// The provider is already connected, and ALTER DATABASE would reach new
		// sessions only. A reloaded configuration reaches every session.
		host, port, database, user, password := provider.GetConnectionDetails()
		admin, err := sql.Open("pgx", fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", user, password, host, port, database))
		require.NoError(t, err)
		defer admin.Close()
		for _, setting := range defaults(t, admin) {
			_, err := admin.Exec("ALTER SYSTEM SET " + setting)
			require.NoError(t, err)
		}
		_, err = admin.Exec("SELECT pg_reload_conf()")
		require.NoError(t, err)
		requireDefaults(t, provider)

		require.Equal(t, want, loadDataRows(t, config, provider, sampleSQL, "sample"))
	})
}

// Rows the schema files insert into a table that is not listed are not part
// of the plan. Plan says so instead of dropping them silently.
func TestPlan_WarnsAboutRowsOfUnlistedTable(t *testing.T) {
	warnings := captureWarnings(t)
	migration, err := planWithDataConfig(t, ``, countryTable+countryRows+`
CREATE TABLE users (id integer PRIMARY KEY, email text);
INSERT INTO users VALUES (1, 'a@example.com');
CREATE TABLE "Odd Name" (id integer PRIMARY KEY);
INSERT INTO "Odd Name" VALUES (1);
CREATE TABLE empty_one (id integer PRIMARY KEY);
CREATE TABLE event (id integer, day date) PARTITION BY RANGE (day);
CREATE TABLE event_2024 PARTITION OF event FOR VALUES FROM ('2024-01-01') TO ('2025-01-01');
INSERT INTO event VALUES (1, '2024-06-01');
CREATE TABLE base (id integer);
CREATE TABLE derived () INHERITS (base);
INSERT INTO derived VALUES (1);
`, countryListed)
	require.NoError(t, err)
	require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "CREATE TABLE IF NOT EXISTS users")

	out := warnings.String()
	for _, table := range []string{"users", "Odd Name", "event", "derived"} {
		require.Contains(t, out, fmt.Sprintf("Warning: rows for table %q are not managed", table))
	}
	require.Equal(t, 4, strings.Count(out, "Warning: "), "one warning for each table that holds rows:\n%s", out)
	require.Contains(t, out, "[data] tables")
}

// An INSERT in the schema files writes to the temporary schema of the plan
// database or fails. The search path of the load ends in public, and a table
// of that name there (a plan database that holds a copy of the real schema)
// must not take the row: it would outlive the plan, and the desired state
// would be read without it.
func TestPlan_InsertStaysInTemporarySchema(t *testing.T) {
	for name, desiredSQL := range map[string]string{
		"table is not created":          `CREATE TABLE city (id integer PRIMARY KEY); INSERT INTO public.country VALUES ('AU', 'Australia');`,
		"table is created after":        `INSERT INTO country VALUES ('AU', 'Australia'); ` + countryTable,
		"comment between the key words": `INSERT /* rows */ INTO "country" VALUES ('AU', 'Australia'); ` + countryTable,
	} {
		t.Run(name, func(t *testing.T) {
			config := dataPlanConfig(t, "public", countryTable, desiredSQL, countryListed)
			planDB := usePlanDatabase(t, config)
			_, err := planDB.Exec(countryTable)
			require.NoError(t, err)

			_, err = generateDataPlan(t, config)
			require.ErrorContains(t, err, "does not exist")

			var rows int
			require.NoError(t, planDB.QueryRow(`SELECT count(*) FROM public.country`).Scan(&rows))
			require.Zero(t, rows, "the plan wrote a row outside its temporary schema")
		})
	}
}

// commaDecimalMonetaryLocale returns a locale of the server's machine under
// which the money literal 12,50 is 12.50, or "" when there is none. Under C
// the comma separates thousands and the literal is 1250.
func commaDecimalMonetaryLocale(t *testing.T, conn *sql.DB) string {
	t.Helper()
	for _, locale := range []string{"de_DE.UTF-8", "fr_FR.UTF-8", "de_DE.utf8", "fr_FR.utf8", "de_DE", "fr_FR"} {
		tx, err := conn.Begin()
		require.NoError(t, err)
		var isDecimal bool
		_, err = tx.Exec("SET LOCAL lc_monetary = '" + locale + "'")
		if err == nil {
			err = tx.QueryRow("SELECT '12,50'::money = 12.5::numeric::money").Scan(&isDecimal)
		}
		require.NoError(t, tx.Rollback())
		if err == nil && isDecimal {
			return locale
		}
	}
	return ""
}
