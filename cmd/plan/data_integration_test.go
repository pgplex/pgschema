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
	const changed = `the value of column "name" in the row with primary key (AU) was changed while loading`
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
			want:    changed,
		},
		// A dollar-quoted string is rewritten for the plan database as a
		// function body is, where it names the schema like these do.
		"dollar-quoted value names the schema": {
			desired: countryTable + `INSERT INTO country VALUES ('AU', $$Lists the tables in schema public.$$);`,
			want:    changed,
		},
		"dollar-quoted value sets search_path": {
			desired: countryTable + `INSERT INTO country VALUES ('AU', $body$SET SEARCH_PATH TO PUBLIC;$body$);`,
			want:    changed,
		},
		"trigger writes the temporary schema": {
			desired: countryTable + `
CREATE FUNCTION stamp_schema() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.name := TG_TABLE_SCHEMA; RETURN NEW; END $$;
CREATE TRIGGER stamp BEFORE INSERT ON country FOR EACH ROW EXECUTE FUNCTION stamp_schema();
INSERT INTO country VALUES ('AU', 'Australia');`,
			want: changed,
		},
		"key taken from a sequence": {
			desired: `CREATE TABLE country (code serial PRIMARY KEY, name text); INSERT INTO country (name) VALUES ('Australia');`,
			want:    `took its primary key from a sequence`,
		},
		"composite attributes in another order": {
			target:  `CREATE TYPE c AS (a integer, b integer); CREATE TABLE country (code text PRIMARY KEY, v c); INSERT INTO country VALUES ('AU', '(1,2)');`,
			desired: `CREATE TYPE c AS (b integer, a integer); CREATE TABLE country (code text PRIMARY KEY, v c); INSERT INTO country VALUES ('AU', '(1,2)');`,
			want:    `whose attributes are (b, a) in the schema files and (a, b) in the database once this plan has run`,
		},
		// PostgreSQL numbers the rows the table has, and no UPDATE can then
		// give them the numbers of the schema files.
		"new always-identity column": {
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text PRIMARY KEY, name text, position integer GENERATED ALWAYS AS IDENTITY); INSERT INTO country (code, name) VALUES ('AU', 'Australia'), ('NZ', 'New Zealand');`,
			want:    `column "position" is GENERATED ALWAYS AS IDENTITY, which an UPDATE cannot set`,
		},
		"column holds rows of a view": {
			desired: `CREATE TABLE ref (target integer); CREATE VIEW ref_view AS SELECT target FROM ref; CREATE TABLE country (code text PRIMARY KEY, value ref_view[]);`,
			want:    `which holds a row of`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, tc.target, tc.desired, countryListed)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// The rules for a listed table are not applied to the target database: a table
// that breaks one there is repaired by the plan, which must therefore be made.
func TestPlan_RepairsDataTableOfTarget(t *testing.T) {
	migration, err := planWithDataConfig(t,
		`CREATE TABLE country (code uuid PRIMARY KEY DEFAULT gen_random_uuid(), name text);`,
		`CREATE TABLE country (code uuid PRIMARY KEY, name text);`, countryListed)
	require.NoError(t, err)
	require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "ALTER TABLE country ALTER COLUMN code DROP DEFAULT;")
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

// Ordinary and escape strings reach the plan database as they are written,
// schema names included. So does a qualified name in a dollar-quoted string:
// those are rewritten in function bodies only, which follow AS.
func TestLoadDesiredState_KeepsRowText(t *testing.T) {
	const noteRows = `
CREATE TABLE note (id integer PRIMARY KEY, body text);
INSERT INTO public.note VALUES
    (1, 'see public.country'),
    (2, E'it\'s in schema public, see public.country'),
    (3, 'SET search_path = public, pg_temp'),
    (4, 'costs $$ in schema public $$'),
    (5, $$see public.country$$),
    (6, $note$SELECT * FROM "public"."country"$note$);
`
	want := [][]any{
		{"1", "see public.country"},
		{"2", "it's in schema public, see public.country"},
		{"3", "SET search_path = public, pg_temp"},
		{"4", "costs $$ in schema public $$"},
		{"5", "see public.country"},
		{"6", `SELECT * FROM "public"."country"`},
	}
	for name, external := range map[string]bool{"external plan database": true, "embedded plan database": false} {
		t.Run(name, func(t *testing.T) {
			config := dataPlanConfig(t, "public", ``, ``, ``)
			if external {
				usePlanDatabase(t, config)
			}
			provider, err := CreateDesiredStateProvider(config)
			require.NoError(t, err)
			defer provider.Stop()

			// country is a table of the schema files: the external plan database
			// rewrites the qualified names of those only.
			require.Equal(t, want, loadDataRows(t, config, provider, countryTable+noteRows, "note"))
		})
	}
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

// A literal the pins do not cover is read by the settings of the database it
// is loaded into, in a statement that creates a table as in one that inserts
// a row. Listing a table under [data] therefore changes nothing about the
// plan of another: the defaults and the constraint below mean in the plan
// database what they mean in the target, which is configured the same way.
func TestPlan_DataTableLeavesLiteralsOfOtherStatementsAlone(t *testing.T) {
	const configure = `
DO $$ BEGIN
    EXECUTE format('ALTER DATABASE %I SET TimeZone = %L', current_database(), 'America/New_York');
    EXECUTE format('ALTER DATABASE %I SET DateStyle = %L', current_database(), 'ISO, DMY');
END $$;
SET TimeZone = 'America/New_York';
SET DateStyle = 'ISO, DMY';
`
	const event = `
CREATE TABLE event (id integer PRIMARY KEY, at timestamptz DEFAULT '2024-01-01 00:00:00',
    day date DEFAULT '01/02/2024',
    CONSTRAINT recent CHECK (at > '2020-06-01 00:00:00'::timestamptz));
`
	for name, projectConfig := range map[string]string{
		"no [data] table":   ``,
		"country is listed": countryListed,
	} {
		t.Run(name, func(t *testing.T) {
			config := dataPlanConfig(t, "public", configure+countryTable+countryRows+event, countryTable+countryRows+event, projectConfig)
			planDB := usePlanDatabase(t, config)
			_, err := planDB.Exec(configure)
			require.NoError(t, err)

			migration, err := generateDataPlan(t, config)
			require.NoError(t, err)
			require.Empty(t, migration.ToSQL(plan.SQLFormatRaw))
			require.False(t, migration.HasAnyChanges())
		})
	}
}

// Row-level security is left as the plan database has it while the schema
// files are loaded. Turned off, as it is where rows are read, it would make
// every statement fail that touches a table whose policies apply to the plan
// user, and such a table need not be listed under [data].
func TestPlan_DataTableLeavesRowSecurityAloneWhileLoading(t *testing.T) {
	const secret = `
CREATE TABLE secret (id integer PRIMARY KEY, body text);
ALTER TABLE secret ENABLE ROW LEVEL SECURITY;
ALTER TABLE secret FORCE ROW LEVEL SECURITY;
CREATE POLICY everything ON secret USING (true) WITH CHECK (true);
INSERT INTO secret VALUES (1, 'x');
CREATE MATERIALIZED VIEW secret_copy AS SELECT id, body FROM secret;
`
	for name, projectConfig := range map[string]string{
		"no [data] table":   ``,
		"country is listed": countryListed,
	} {
		t.Run(name, func(t *testing.T) {
			captureWarnings(t)
			config := dataPlanConfig(t, "public", ``, countryTable+countryRows+secret, projectConfig)
			planDB := usePlanDatabase(t, config)
			// The policies of a table apply to its owner under FORCE, unless
			// the owner is a superuser or has BYPASSRLS.
			const planner, plannerPassword = "pgschema_test_plain_planner", "plain_planner_password"
			_, err := planDB.Exec(fmt.Sprintf(`
DO $$ BEGIN
    CREATE ROLE %[1]s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%[2]s';
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;
GRANT ALL ON DATABASE %[3]s TO %[1]s;`, planner, plannerPassword, ir.QuoteIdentifier(config.PlanDBDatabase)))
			if err != nil {
				t.Skipf("Skipping: cannot create a plan user that is subject to row-level security: %v", err)
			}
			config.PlanDBUser, config.PlanDBPassword = planner, plannerPassword

			migration, err := generateDataPlan(t, config)
			require.NoError(t, err)
			require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "CREATE TABLE IF NOT EXISTS secret")
		})
	}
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

// The warning holds for a table that a "!" entry excludes, which is not to be
// added to the list but to be let into it, for a table that got its rows from
// another statement than INSERT, and for one that no statement of the schema
// files names: a trigger wrote its rows while the files were loaded.
// A listed table with no rows in the schema files is most often one whose data
// file was not included. A table that would be emptied is an error instead.
func TestPlan_WarnsAboutListedTableWithoutRows(t *testing.T) {
	const (
		listed  = "[data]\ntables = ['country', 'ref_*', '!ref_b']\n"
		desired = countryTable + `CREATE TABLE ref_a (id integer PRIMARY KEY); CREATE TABLE ref_b (id integer PRIMARY KEY); CREATE TABLE users (id integer PRIMARY KEY);`
		warning = `Warning: table %q is listed under [data], but the schema files have no rows for it`
	)
	for name, tc := range map[string]struct {
		target, desired string
		want            []string
		wantErr         string
	}{
		"new tables":            {``, desired, []string{"country", "ref_a"}, ""},
		"empty in the database": {desired, desired, []string{"country", "ref_a"}, ""},
		"one has rows":          {``, desired + countryRows, []string{"ref_a"}, ""},
		"rows in the database":  {desired + countryRows, desired, nil, "does not empty a table"},
	} {
		t.Run(name, func(t *testing.T) {
			warnings := captureWarnings(t)
			_, err := planWithDataConfig(t, tc.target, tc.desired, listed)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			for _, table := range tc.want {
				require.Contains(t, warnings.String(), fmt.Sprintf(warning, table))
			}
			require.Equal(t, len(tc.want), strings.Count(warnings.String(), "Warning: "), warnings.String())
		})
	}
}

func TestPlan_RowWarningIsTrueOfExcludedAndCopiedTables(t *testing.T) {
	warnings := captureWarnings(t)
	_, err := planWithDataConfig(t, ``, `
CREATE TABLE ref_a (id integer PRIMARY KEY);
INSERT INTO ref_a VALUES (1);
CREATE TABLE audit (id integer);
CREATE TABLE ref_b (id integer PRIMARY KEY);
CREATE FUNCTION log_ref_b() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO audit VALUES (NEW.id);
    RETURN NULL;
END;
$$;
CREATE TRIGGER ref_b_audit AFTER INSERT ON ref_b FOR EACH ROW EXECUTE FUNCTION log_ref_b();
INSERT INTO ref_b VALUES (1);
CREATE TABLE copy AS SELECT id FROM ref_b;
`, "[data]\ntables = ['ref_*', '!ref_a']\n")
	require.NoError(t, err)

	out := warnings.String()
	const notManaged = `are not managed: loading the schema files leaves rows in the table, and they are not part of the plan`
	require.Contains(t, out, `Warning: rows for table "ref_a" `+notManaged)
	require.Contains(t, out, `Warning: rows for table "copy" `+notManaged)
	require.Contains(t, out, `Warning: rows for table "audit" `+notManaged)
	require.Equal(t, 3, strings.Count(out, "Warning: "), out)
	require.NotContains(t, out, "add ")
	require.NotContains(t, out, "insert")
	require.NotContains(t, out, "INSERT")
}

// An INSERT in the schema files writes to the temporary schema of the plan
// database or fails. The search path of the load ends in public, and a table
// of that name there (a plan database that holds a copy of the real schema)
// must not take the row: it would outlive the plan, and the desired state
// would be read without it.
func TestPlan_InsertStaysInTemporarySchema(t *testing.T) {
	const early = `INSERT INTO country VALUES ('AU', 'Australia'); ` + countryTable
	for name, tc := range map[string]struct{ desired, projectConfig string }{
		"table is not created":            {`CREATE TABLE city (id integer PRIMARY KEY); INSERT INTO public.country VALUES ('AU', 'Australia');`, countryListed},
		"table is created after":          {early, countryListed},
		"table is created after, no data": {early, ``},
		"comment between the key words":   {`INSERT /* rows */ INTO "country" VALUES ('AU', 'Australia'); ` + countryTable, countryListed},
	} {
		t.Run(name, func(t *testing.T) {
			config := dataPlanConfig(t, "public", countryTable, tc.desired, tc.projectConfig)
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

// So does every other statement that changes rows. A table of public in the
// plan database, which may be the target database itself, keeps its rows when
// the schema files name it before they create it, or do not create it at all.
func TestPlan_WritesStayInTemporarySchema(t *testing.T) {
	const city = `CREATE TABLE city (id integer PRIMARY KEY); `
	for name, desired := range map[string]string{
		"delete before the table":   `DELETE FROM country WHERE code = 'AU'; ` + countryTable + countryRows,
		"update before the table":   `UPDATE country SET name = 'changed'; ` + countryTable + countryRows,
		"truncate before the table": `TRUNCATE country; ` + countryTable + countryRows,
		"merge before the table":    `MERGE INTO country USING (SELECT 1) AS s ON true WHEN MATCHED THEN DELETE; ` + countryTable + countryRows,
		"update of a misspelt name": city + `UPDATE country SET name = 'changed';`,
		"delete with the schema":    city + `DELETE FROM public.country;`,
		"truncate of several":       city + `TRUNCATE TABLE city, ONLY country;`,
		"delete in a CTE":           city + `WITH gone AS (DELETE FROM country RETURNING code) SELECT count(*) FROM gone;`,
	} {
		t.Run(name, func(t *testing.T) {
			config := dataPlanConfig(t, "public", countryTable+countryRows, desired, countryListed)
			planDB := usePlanDatabase(t, config)
			_, err := planDB.Exec(countryTable + countryRows)
			require.NoError(t, err)

			_, err = generateDataPlan(t, config)
			require.ErrorContains(t, err, "does not exist")

			var names string
			require.NoError(t, planDB.QueryRow(`SELECT coalesce(string_agg(name, ', ' ORDER BY code), '') FROM public.country`).Scan(&names))
			require.Equal(t, "Australia, New Zealand", names, "the plan changed rows outside its temporary schema")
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
