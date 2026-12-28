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

// planWithEmbeddedPlanDatabase is planWithDataConfig with the plan database
// that plan starts itself, in place of the external one the other tests share.
func planWithEmbeddedPlanDatabase(t *testing.T, targetSQL, desiredSQL, projectConfig string) (*plan.Plan, error) {
	t.Helper()
	return generateDataPlan(t, dataPlanConfig(t, "public", targetSQL, desiredSQL, projectConfig))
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

const tokenWithRandomKey = `CREATE TABLE token (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), label text);`

// A desired state whose [data] table breaks a rule is rejected, whatever the
// target database looks like.
func TestPlan_RejectsUnmanageableDataTableInDesiredState(t *testing.T) {
	for name, targetSQL := range map[string]string{
		"table is new":          ``,
		"table breaks the rule": tokenWithRandomKey,
		"table is fine":         `CREATE TABLE token (id uuid PRIMARY KEY, label text);`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, targetSQL, tokenWithRandomKey, "[data]\ntables = ['token']\n")
			require.ErrorContains(t, err, `table "token": primary key column "id" has a default`)
		})
	}
}

// The rules are not applied to the target database: a table that breaks one
// there is repaired by the plan, which must therefore be made. The desired
// state, checked in the schema of the plan database, passes with the kinds of
// key whose spelling depends on that schema: an enum and a serial.
func TestPlan_AcceptsUnmanageableDataTableInCurrentState(t *testing.T) {
	const lookups = `
CREATE TYPE status AS ENUM ('active', 'retired');
CREATE TABLE status_label (status status PRIMARY KEY, label text);
CREATE TABLE color (id serial PRIMARY KEY, name text);
`
	migration, err := planWithDataConfig(t,
		tokenWithRandomKey+lookups,
		`CREATE TABLE token (id uuid PRIMARY KEY, label text);`+lookups,
		"[data]\ntables = ['token', 'status_label', 'color']\n")
	require.NoError(t, err)
	require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "ALTER TABLE token ALTER COLUMN id DROP DEFAULT;")
}

// A table listed by name under [data] and matched by [ignore] is a
// contradiction in pgschema.toml, reported when the file is loaded: before
// any database is inspected, and whether or not the table exists.
func TestPlan_RejectsDataTableThatIsIgnored(t *testing.T) {
	const country = `CREATE TABLE country (code text PRIMARY KEY, name text);`
	for name, statements := range map[string]string{
		"table exists":         country,
		"table does not exist": ``,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, statements, statements, "[data]\ntables = ['country']\n\n[ignore]\ntables = ['count*']\n")
			require.ErrorContains(t, err, `table "country" is listed under [data] tables and matched by [ignore] tables`)
			require.ErrorContains(t, err, "cannot be both managed and ignored")
			require.NotContains(t, err.Error(), "failed to")
		})
	}
}

// The types of the desired state are spelled with the target schema in place
// of the plan database's temporary one, and without quotes even when the name
// needs them. An enum key is still recognized, and an OID-alias type inside a
// domain is still found.
func TestPlan_DataTableTypesInSchemaThatNeedsQuoting(t *testing.T) {
	const lookups = `
CREATE TYPE status AS ENUM ('active', 'retired');
CREATE TABLE status_label (status status PRIMARY KEY, label text);
`
	const audit = `
CREATE DOMAIN ref AS regclass;
CREATE TABLE audit (id integer PRIMARY KEY, target ref);
`
	for _, schema := range []string{"My Schema", "my-schema"} {
		t.Run(schema, func(t *testing.T) {
			migration, err := planSchemaWithDataConfig(t, schema, ``, lookups, "[data]\ntables = ['status_label']\n")
			require.NoError(t, err)
			require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "CREATE TABLE IF NOT EXISTS status_label")

			_, err = planSchemaWithDataConfig(t, schema, lookups, lookups+audit, "[data]\ntables = ['status_label', 'audit']\n")
			require.ErrorContains(t, err, `table "audit": column "target" has type `)
			require.ErrorContains(t, err, `.ref, which contains regclass;`)
		})
	}
}

// [ignore] constraints cannot hide a foreign key of a [data] table.
func TestPlan_RejectsIgnoredForeignKeyOfDataTable(t *testing.T) {
	const category = `CREATE TABLE category (id integer PRIMARY KEY, parent_id integer REFERENCES category (id));`
	_, err := planWithDataConfig(t, ``, category, "[data]\ntables = ['category']\n\n[ignore]\nconstraints = ['category_parent_id_fkey']\n")
	require.ErrorContains(t, err, `foreign key "category_parent_id_fkey" on table "category" cannot be ignored`)
}

const (
	countryTable  = `CREATE TABLE country (code text PRIMARY KEY, name text);`
	countryRows   = `INSERT INTO country VALUES ('AU', 'Australia'), ('NZ', 'New Zealand');`
	countryListed = "[data]\ntables = ['country']\n"
	colorListed   = "[data]\ntables = ['color']\n"
)

// What plan can only tell with the plan database or with both states at hand.
// The target and the schema files list country unless the case says otherwise.
func TestPlan_RejectsDesiredRows(t *testing.T) {
	for _, tc := range []struct {
		name          string
		target        string
		desired       string
		projectConfig string
		want          []string
	}{
		{
			name:    "listed table is not in the schema files",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE city (id integer PRIMARY KEY);`,
			want:    []string{`table "country" is not in the schema files`},
		},
		{
			// A name in the list gets the error above. A table that only a
			// pattern selects must not be dropped with its rows instead.
			name:          "table that a pattern selects is not in the schema files",
			target:        `CREATE TABLE ref_country (code text PRIMARY KEY, name text); INSERT INTO ref_country VALUES ('AU', 'Australia');`,
			desired:       `CREATE TABLE city (id integer PRIMARY KEY);`,
			projectConfig: "[data]\ntables = ['ref_*']\n",
			want:          []string{`table "ref_country" is not in the schema files`, `would drop it`, `"!ref_country"`},
		},
		{
			name:          "table that a pattern selects is not in the schema files, and has no rows",
			target:        `CREATE TABLE ref_country (code text PRIMARY KEY, name text);`,
			desired:       `CREATE TABLE city (id integer PRIMARY KEY);`,
			projectConfig: "[data]\ntables = ['ref_*']\n",
			want:          []string{`table "ref_country" is not in the schema files`},
		},
		{
			name:          "table that a pattern selects is not in the schema files, and has no primary key",
			target:        `CREATE TABLE ref_country (code text, name text); INSERT INTO ref_country VALUES ('AU', 'Australia');`,
			desired:       `CREATE TABLE city (id integer PRIMARY KEY);`,
			projectConfig: "[data]\ntables = ['ref_*']\n",
			want:          []string{`table "ref_country" is not in the schema files`},
		},
		{
			// The row type of a table is not among the types pgschema looks
			// into: here it holds a regclass, whose text differs by database.
			name:          "column holds a row of another table",
			desired:       `CREATE TABLE ref (target regclass); CREATE TABLE color (id integer PRIMARY KEY, value ref);`,
			projectConfig: colorListed,
			want:          []string{`table "color": column "value" has type`, `which holds a row of`, `ref`, `ignore_columns`},
		},
		{
			name:          "column holds rows of a view, in an array",
			desired:       `CREATE TABLE ref (target integer); CREATE VIEW ref_view AS SELECT target FROM ref; CREATE TABLE color (id integer PRIMARY KEY, value ref_view[]);`,
			projectConfig: colorListed,
			want:          []string{`table "color": column "value" has type`, `which holds a row of`, `ref_view`},
		},
		{
			name:          "column holds a row of another table, inside a composite",
			desired:       `CREATE TABLE ref (target integer); CREATE TYPE pair AS (label text, r ref); CREATE TABLE color (id integer PRIMARY KEY, value pair);`,
			projectConfig: colorListed,
			want:          []string{`table "color": column "value" has type`, `which holds a row of`, `ref`},
		},
		{
			name:    "listed name is a view in the schema files",
			desired: `CREATE TABLE nation (code text PRIMARY KEY, name text); CREATE VIEW country AS SELECT code, name FROM nation;`,
			want:    []string{`table "country" is not in the schema files`},
		},
		{
			name:    "no INSERT, and the database has rows",
			target:  countryTable + countryRows,
			desired: countryTable,
			want:    []string{`table "country" has no rows in the schema files`, `2 in the database`, "pgschema dump"},
		},
		{
			name:    "INSERT that selects nothing, and the database has rows",
			target:  countryTable + countryRows,
			desired: countryTable + `INSERT INTO country SELECT 'AU', 'Australia' WHERE false;`,
			want:    []string{`table "country" has no rows in the schema files`, "pgschema dump"},
		},
		{
			name:          "serial key left out by one INSERT",
			desired:       `CREATE TABLE color (id serial PRIMARY KEY, name text); INSERT INTO color (name) VALUES ('red'); INSERT INTO color VALUES (2, 'green');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `took its primary key from a sequence`},
		},
		{
			name:          "identity key left out",
			desired:       `CREATE TABLE color (id integer GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name text); INSERT INTO color (name) VALUES ('red');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `took its primary key from a sequence`},
		},
		{
			name:          "always-identity key left out",
			desired:       `CREATE TABLE color (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text); INSERT INTO color (name) VALUES ('red');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `took its primary key from a sequence`},
		},
		{
			name: "key of an owned sequence left out",
			desired: `CREATE TABLE color (id integer PRIMARY KEY, name text);
CREATE SEQUENCE color_id_seq OWNED BY color.id;
ALTER TABLE color ALTER COLUMN id SET DEFAULT nextval('color_id_seq');
INSERT INTO color (name) VALUES ('red');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `took its primary key from a sequence`},
		},
		{
			name:          "one column of a composite key left out",
			desired:       `CREATE TABLE color (palette text, id serial, name text, PRIMARY KEY (palette, id)); INSERT INTO color (palette, name) VALUES ('warm', 'red');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `took its primary key from a sequence`},
		},
		{
			// The check looks at the sequence, not at the rows: it cannot tell
			// which table drew from it. The message says so.
			name: "serial key given, and another table draws from the sequence",
			desired: `CREATE TABLE color (id serial PRIMARY KEY, name text); INSERT INTO color VALUES (1, 'red');
CREATE TABLE color_copy (LIKE color INCLUDING DEFAULTS); INSERT INTO color_copy (name) VALUES ('red');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `took its primary key from a sequence`, `another table that uses the sequence, a failed INSERT or a setval()`},
		},
		{
			name:    "primary key columns differ",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text, name text PRIMARY KEY);` + countryRows,
			want:    []string{`table "country"`, `primary key is (code) in the database and (name) in the schema files`},
		},
		{
			name:    "primary key gains a column",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text, name text, PRIMARY KEY (code, name));` + countryRows,
			want:    []string{`primary key is (code) in the database and (code, name) in the schema files`},
		},
		{
			name:          "primary key column type differs",
			target:        `CREATE TABLE color (id integer PRIMARY KEY, name text); INSERT INTO color VALUES (1, 'red');`,
			desired:       `CREATE TABLE color (id text PRIMARY KEY, name text); INSERT INTO color VALUES ('1', 'red');`,
			projectConfig: colorListed,
			want:          []string{`table "color"`, `primary key column "id" has type integer in the database and text in the schema files`},
		},
		{
			name:    "database table has no primary key",
			target:  `CREATE TABLE country (code text, name text);` + countryRows,
			desired: countryTable + countryRows,
			want:    []string{`table "country" has no primary key in the database`},
		},
		{
			name:    "database table is a partition",
			target:  `CREATE TABLE region (code text, name text) PARTITION BY LIST (code); CREATE TABLE country PARTITION OF region DEFAULT;` + countryRows,
			desired: countryTable + countryRows,
			want:    []string{`table "country" is a partition of "region" in the database`},
		},
		{
			name:    "database table is partitioned",
			target:  `CREATE TABLE country (code text PRIMARY KEY, name text) PARTITION BY LIST (code); CREATE TABLE country_rest PARTITION OF country DEFAULT;` + countryRows,
			desired: countryTable + countryRows,
			want:    []string{`table "country" is partitioned in the database`},
		},
		{
			name:    "INHERITS child in another schema",
			target:  countryTable + countryRows + `CREATE SCHEMA archive; CREATE TABLE archive.old_country () INHERITS (country);`,
			desired: countryTable + countryRows,
			want:    []string{`table "country" has INHERITS children`, `"archive"."old_country"`},
		},
		{
			// A table of the schema files with the name of the child is another
			// table: it is not the child, and the plan does not detach the child.
			name:    "INHERITS child in another schema, named like a table of the schema files",
			target:  countryTable + countryRows + `CREATE SCHEMA archive; CREATE TABLE archive.city () INHERITS (country);`,
			desired: countryTable + countryRows + `CREATE TABLE city (id integer PRIMARY KEY);`,
			want:    []string{`table "country" has INHERITS children`, `"archive"."city"`},
		},
		{
			name:    "INHERITS child the schema files do not have",
			target:  countryTable + countryRows + `CREATE TABLE old_country () INHERITS (country);`,
			desired: countryTable + countryRows,
			want:    []string{`table "country" has INHERITS children`, `"old_country"`},
		},
		{
			// The rows read from the database include those of the child, and
			// were read before the plan detaches it: a row of the child would
			// be deleted from the table for not being in the schema files.
			name:    "INHERITS child that the plan detaches",
			target:  countryTable + countryRows + `CREATE TABLE old_country () INHERITS (country); INSERT INTO old_country VALUES ('SU', 'Soviet Union');`,
			desired: countryTable + countryRows + `CREATE TABLE old_country (code text NOT NULL, name text);`,
			want:    []string{`table "country" has INHERITS children in the database ("old_country")`, `in a plan of its own, with the table left out of [data] tables`},
		},
		{
			name:    "INHERITS child that the plan detaches, and neither table has rows",
			target:  countryTable + `CREATE TABLE old_country () INHERITS (country);`,
			desired: countryTable + `CREATE TABLE old_country (code text NOT NULL, name text);`,
			want:    []string{`table "country" has INHERITS children in the database ("old_country")`},
		},
		{
			// PostgreSQL numbers the rows the table has, and no UPDATE can
			// then give them the numbers of the schema files.
			name:    "new always-identity column, and the database has rows",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text PRIMARY KEY, name text, position integer GENERATED ALWAYS AS IDENTITY); INSERT INTO country (code, name) VALUES ('AU', 'Australia'), ('NZ', 'New Zealand');`,
			want:    []string{`table "country": column "position" is GENERATED ALWAYS AS IDENTITY, which an UPDATE cannot set`, `ignore_columns`},
		},
		{
			name:    "new NOT NULL column without a default, and the database has rows",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text PRIMARY KEY, name text, region text NOT NULL); INSERT INTO country VALUES ('AU', 'Australia', 'Oceania'), ('NZ', 'New Zealand', 'Oceania');`,
			want:    []string{`table "country"`, `column "region"`, `NOT NULL`, `give the column a default`, `add it without NOT NULL first`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectConfig := tc.projectConfig
			if projectConfig == "" {
				projectConfig = countryListed
			}
			_, err := planWithDataConfig(t, tc.target, tc.desired, projectConfig)
			require.Error(t, err)
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
		})
	}
}

// The same situations, one step short of the error.
func TestPlan_AcceptsDesiredRows(t *testing.T) {
	const countryWithRegion = `CREATE TABLE country (code text PRIMARY KEY, name text, region text NOT NULL%s); INSERT INTO country VALUES ('AU', 'Australia', 'Oceania'), ('NZ', 'New Zealand', 'Oceania');`
	for _, tc := range []struct {
		name          string
		target        string
		desired       string
		projectConfig string
		wantSQL       string
	}{
		{
			name:    "no rows on either side",
			target:  countryTable,
			desired: countryTable,
		},
		{
			name:    "no rows in the schema files, and the table is new",
			desired: countryTable,
			wantSQL: "CREATE TABLE IF NOT EXISTS country",
		},
		{
			name:    "rows in the schema files only",
			target:  countryTable,
			desired: countryTable + countryRows,
		},
		{
			// The way out of the error for a table that a pattern selects.
			name:          "table excluded from the pattern is dropped",
			target:        `CREATE TABLE ref_country (code text PRIMARY KEY, name text); INSERT INTO ref_country VALUES ('AU', 'Australia');`,
			desired:       `CREATE TABLE city (id integer PRIMARY KEY);`,
			projectConfig: "[data]\ntables = ['ref_*', '!ref_country']\n",
			wantSQL:       "DROP TABLE IF EXISTS ref_country",
		},
		{
			name:    "table that is not selected is dropped as before",
			target:  countryTable + countryRows + `CREATE TABLE city (id integer PRIMARY KEY); INSERT INTO city VALUES (1);`,
			desired: countryTable + countryRows,
			wantSQL: "DROP TABLE IF EXISTS city",
		},
		{
			name:          "pattern that matches no table",
			target:        countryTable + countryRows,
			desired:       countryTable,
			projectConfig: "[data]\ntables = ['ref_*']\n",
		},
		{
			name:          "name that a later entry excludes",
			desired:       `CREATE TABLE city (id integer PRIMARY KEY);`,
			projectConfig: "[data]\ntables = ['country', '!country']\n",
		},
		{
			name:          "serial key given by every INSERT",
			target:        `CREATE TABLE color (id serial PRIMARY KEY, name text); INSERT INTO color (name) VALUES ('red'), ('green');`,
			desired:       `CREATE TABLE color (id serial PRIMARY KEY, name text); INSERT INTO color VALUES (1, 'red'); INSERT INTO color (id, name) VALUES (2, 'green');`,
			projectConfig: colorListed,
		},
		{
			name:          "always-identity key given by every INSERT",
			desired:       `CREATE TABLE color (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text); INSERT INTO color OVERRIDING SYSTEM VALUE VALUES (1, 'red');`,
			projectConfig: colorListed,
		},
		{
			name:          "sequence of a column that is not in the key",
			desired:       `CREATE TABLE color (code text PRIMARY KEY, sort_order serial); INSERT INTO color (code) VALUES ('red');`,
			projectConfig: colorListed,
		},
		{
			name:          "primary key column made longer",
			target:        `CREATE TABLE color (code varchar(3) PRIMARY KEY); INSERT INTO color VALUES ('red');`,
			desired:       `CREATE TABLE color (code varchar(5) PRIMARY KEY); INSERT INTO color VALUES ('red'), ('green');`,
			projectConfig: colorListed,
			wantSQL:       "ALTER TABLE color ALTER COLUMN code TYPE varchar(5);",
		},
		{
			// The default of a domain fills the column as one of its own does.
			name:    "new NOT NULL column whose domain has a default",
			target:  `CREATE DOMAIN status AS text DEFAULT 'new' NOT NULL; ` + countryTable + countryRows,
			desired: `CREATE DOMAIN status AS text DEFAULT 'new' NOT NULL; CREATE TABLE country (code text PRIMARY KEY, name text, state status NOT NULL); INSERT INTO country VALUES ('AU', 'Australia', 'old'), ('NZ', 'New Zealand', 'new');`,
			wantSQL: "ALTER TABLE country ADD COLUMN state status NOT NULL;",
		},
		{
			name:          "ignored NOT NULL column whose domain has a default",
			target:        `CREATE DOMAIN status AS text DEFAULT 'new'; CREATE TABLE country (code text PRIMARY KEY, name text, state status NOT NULL);`,
			desired:       `CREATE DOMAIN status AS text DEFAULT 'new'; CREATE TABLE country (code text PRIMARY KEY, name text, state status NOT NULL); INSERT INTO country (code, name) VALUES ('AU', 'Australia');`,
			projectConfig: "[data]\ntables = ['country']\nignore_columns = ['state']\n",
		},
		{
			name:    "new NOT NULL column with a default",
			target:  countryTable + countryRows,
			desired: fmt.Sprintf(countryWithRegion, ` DEFAULT ''`),
			wantSQL: "ALTER TABLE country ADD COLUMN region text DEFAULT '' NOT NULL;",
		},
		{
			name:    "new NOT NULL column without a default, and the database has no rows",
			target:  countryTable,
			desired: fmt.Sprintf(countryWithRegion, ``),
			wantSQL: "ALTER TABLE country ADD COLUMN region text NOT NULL;",
		},
		{
			name:    "new nullable column",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text PRIMARY KEY, name text, region text); INSERT INTO country VALUES ('AU', 'Australia', 'Oceania'), ('NZ', 'New Zealand', NULL);`,
			wantSQL: "ALTER TABLE country ADD COLUMN region text;",
		},
		{
			// An identity column is NOT NULL and has no default, and PostgreSQL
			// fills it in for the rows the table has.
			name:    "new identity column",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text PRIMARY KEY, name text, position integer GENERATED BY DEFAULT AS IDENTITY); INSERT INTO country (code, name) VALUES ('AU', 'Australia'), ('NZ', 'New Zealand');`,
			wantSQL: "ALTER TABLE country ADD COLUMN position integer GENERATED BY DEFAULT AS IDENTITY",
		},
		{
			name:    "new NOT NULL generated column",
			target:  countryTable + countryRows,
			desired: `CREATE TABLE country (code text PRIMARY KEY, name text, code_lower text NOT NULL GENERATED ALWAYS AS (lower(code)) STORED);` + countryRows,
		},
		{
			// The way out that the INHERITS error names: with the table left
			// out of [data] tables the plan detaches the child, and no row of
			// either table is read.
			name:          "INHERITS child that the plan detaches, with the table not listed",
			target:        countryTable + countryRows + `CREATE TABLE old_country () INHERITS (country); INSERT INTO old_country VALUES ('SU', 'Soviet Union');`,
			desired:       countryTable + `CREATE TABLE old_country (code text NOT NULL, name text);`,
			projectConfig: "[data]\ntables = ['ref_*']\n",
			wantSQL:       "ALTER TABLE old_country NO INHERIT country;",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectConfig := tc.projectConfig
			if projectConfig == "" {
				projectConfig = countryListed
			}
			migration, err := planWithDataConfig(t, tc.target, tc.desired, projectConfig)
			require.NoError(t, err)
			if tc.wantSQL != "" {
				require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), tc.wantSQL)
			}
		})
	}
}

// The embedded plan database loads the schema files into a temporary schema
// too, and its sequences are as new as those of an external one.
func TestPlan_RejectsKeyFromSequenceWithEmbeddedPlanDatabase(t *testing.T) {
	const color = `CREATE TABLE color (id serial PRIMARY KEY, name text);`
	_, err := planWithEmbeddedPlanDatabase(t, ``, color+`INSERT INTO color (name) VALUES ('red');`, colorListed)
	require.ErrorContains(t, err, `table "color"`)
	require.ErrorContains(t, err, `took its primary key from a sequence`)

	_, err = planWithEmbeddedPlanDatabase(t, ``, color+`INSERT INTO color VALUES (1, 'red');`, colorListed)
	require.NoError(t, err)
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

// A composite value is written by position, and a plan cannot give the
// attributes of a type the order the schema files have them in: it adds at
// the end and never moves one. Where the two orders would differ, the rows of
// the files would mean something else in the database, so there is no plan.
func TestPlan_RejectsCompositeAttributeOrderOfDataTable(t *testing.T) {
	const listed = "[data]\ntables = ['t']\n"
	const table = `CREATE TABLE t (id integer PRIMARY KEY, v c);`
	for name, tc := range map[string]struct {
		target, desired, want string
	}{
		"attribute added in the middle": {
			target:  `CREATE TYPE c AS (a integer, b integer);` + table + `INSERT INTO t VALUES (1, '(1,2)');`,
			desired: `CREATE TYPE c AS (a integer, x integer, b integer);` + table + `INSERT INTO t VALUES (1, ROW(1,9,2));`,
			want:    "(a, x, b) in the schema files and (a, b, x) in the database",
		},
		// The row reads (1,2) in both states, and means a=1 in one and b=1
		// in the other.
		"other order and no row change": {
			target:  `CREATE TYPE c AS (a integer, b integer);` + table + `INSERT INTO t VALUES (1, ROW(1,2));`,
			desired: `CREATE TYPE c AS (b integer, a integer);` + table + `INSERT INTO t VALUES (1, '(1,2)');`,
			want:    "(b, a) in the schema files and (a, b) in the database",
		},
		"other order and only inserts": {
			target:  `CREATE TYPE c AS (a integer, b integer);` + table + `INSERT INTO t VALUES (1, ROW(1,2));`,
			desired: `CREATE TYPE c AS (b integer, a integer);` + table + `INSERT INTO t VALUES (1, ROW(2,1)), (2, ROW(20,10));`,
			want:    "(b, a) in the schema files and (a, b) in the database",
		},
		"other order and a new table": {
			target:  `CREATE TYPE c AS (a integer, b integer);`,
			desired: `CREATE TYPE c AS (b integer, a integer);` + table + `INSERT INTO t VALUES (1, ROW(2,1));`,
			want:    "(b, a) in the schema files and (a, b) in the database",
		},
		"first attribute renamed": {
			target:  `CREATE TYPE c AS (a integer, b integer);` + table + `INSERT INTO t VALUES (1, ROW(1,2));`,
			desired: `CREATE TYPE c AS (z integer, b integer);` + table + `INSERT INTO t VALUES (1, ROW(1,2));`,
			want:    "(z, b) in the schema files and (b, z) in the database",
		},
		"in an array": {
			target:  `CREATE TYPE c AS (a integer, b integer); CREATE TABLE t (id integer PRIMARY KEY, v c[]); INSERT INTO t VALUES (1, ARRAY[ROW(1,2)::c]);`,
			desired: `CREATE TYPE c AS (a integer, x integer, b integer); CREATE TABLE t (id integer PRIMARY KEY, v c[]); INSERT INTO t VALUES (1, ARRAY[ROW(1,9,2)::c]);`,
			want:    "(a, x, b) in the schema files and (a, b, x) in the database",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, tc.target, tc.desired, listed)
			require.ErrorContains(t, err, `table "t": column "v" holds values of composite type "c", whose attributes are `+tc.want+` once this plan has run`)
			require.ErrorContains(t, err, "new ones last")
		})
	}

	// An attribute added at the end, and a type that is new, are planned.
	migration, err := planWithDataConfig(t,
		`CREATE TYPE c AS (a integer, b integer);`+table+`INSERT INTO t VALUES (1, ROW(1,2));`,
		`CREATE TYPE c AS (a integer, b integer, x integer);`+table+`INSERT INTO t VALUES (1, ROW(1,2,9));`, listed)
	require.NoError(t, err)
	require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "UPDATE t SET v = '(1,2,9)' WHERE id = 1;")
	_, err = planWithDataConfig(t, ``, `CREATE TYPE c AS (b integer, a integer);`+table+`INSERT INTO t VALUES (1, ROW(2,1));`, listed)
	require.NoError(t, err)
}

// A column that the plan adds is written for every row unless the rows are
// known to get NULL there. They are not where the default comes from a type
// of another schema, which the plan does not look at, or from the parent of
// an INHERITS child.
func TestPlan_WritesAddedColumnWhoseDefaultCannotBeTold(t *testing.T) {
	const listed = "[data]\ntables = ['t']\n"
	const setNull = "UPDATE t SET v = NULL WHERE id = 1;"

	t.Run("domain of another schema", func(t *testing.T) {
		const other = `CREATE SCHEMA other; CREATE DOMAIN other.d5 AS integer DEFAULT 5;`
		config := dataPlanConfig(t, "public",
			other+`CREATE TABLE t (id integer PRIMARY KEY, a integer); INSERT INTO t VALUES (1, 1), (2, 2);`,
			`CREATE TABLE t (id integer PRIMARY KEY, a integer, v other.d5); INSERT INTO t VALUES (1, 1, NULL), (2, 2, 7);`,
			listed)
		_, err := usePlanDatabase(t, config).Exec(other)
		require.NoError(t, err)
		migration, err := generateDataPlan(t, config)
		require.NoError(t, err)
		require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), setNull)
	})

	t.Run("INHERITS child", func(t *testing.T) {
		migration, err := planWithDataConfig(t,
			`CREATE TABLE p (a integer); CREATE TABLE t (id integer PRIMARY KEY) INHERITS (p); INSERT INTO t (id, a) VALUES (1, 1), (2, 2);`,
			`CREATE TABLE p (a integer, v integer DEFAULT 5); CREATE TABLE t (id integer PRIMARY KEY) INHERITS (p);
ALTER TABLE t ALTER COLUMN v DROP DEFAULT;
INSERT INTO t (id, a, v) VALUES (1, 1, NULL), (2, 2, 7);`,
			listed)
		require.NoError(t, err)
		require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), setNull)
	})
}

const noteTable = `CREATE TABLE note (id integer PRIMARY KEY, body text);`
const noteListed = "[data]\ntables = ['note']\n"

// A dollar-quoted block is rewritten for the plan database where it sets a
// search_path or names the schema of default privileges, whatever the block
// is. A row value written that way would reach the plan changed, so plan
// stops. So it does for a value that is computed from the schema it is loaded
// into.
func TestPlan_RejectsRowValueChangedWhileLoading(t *testing.T) {
	requireChanged := func(t *testing.T, err error) {
		t.Helper()
		require.ErrorContains(t, err, `table "note"`)
		require.ErrorContains(t, err, `column "body"`)
		require.ErrorContains(t, err, `primary key (2)`)
		require.ErrorContains(t, err, `was changed while loading`)
		require.ErrorContains(t, err, `write the value as an ordinary string`)
		require.ErrorContains(t, err, `a trigger or a default that records the name of the schema`)
	}
	values := map[string]string{
		"schema of privileges":      `$$Lists the tables in schema public.$$`,
		"search_path":               `$body$SET search_path = public, pg_temp$body$`,
		"search_path, upper case":   `$$SET SEARCH_PATH TO PUBLIC;$$`,
		"value from current schema": `current_schema()`,
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, ``, noteTable+`INSERT INTO note VALUES (1, 'fine'), (2, `+value+`);`, noteListed)
			requireChanged(t, err)
		})
	}
	t.Run("value from a trigger", func(t *testing.T) {
		_, err := planWithDataConfig(t, ``, noteTable+`
CREATE FUNCTION stamp_schema() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id = 2 THEN NEW.body := TG_TABLE_SCHEMA; END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER note_stamp_schema BEFORE INSERT ON note FOR EACH ROW EXECUTE FUNCTION stamp_schema();
INSERT INTO note VALUES (1, 'fine'), (2, 'stamped');`, noteListed)
		requireChanged(t, err)
	})
	t.Run("embedded plan database", func(t *testing.T) {
		_, err := planWithEmbeddedPlanDatabase(t, ``, noteTable+`INSERT INTO note VALUES (1, 'fine'), (2, `+values["schema of privileges"]+`);`, noteListed)
		requireChanged(t, err)
	})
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
			require.Equal(t, want, loadDataRows(t, config, provider, countryTable+noteTable+noteRows, "note"))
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

// The session is left alone when no table is listed: the settings exist for
// the rows, and a project without [data] plans as it always did.
func TestDataLoadSettings(t *testing.T) {
	require.Empty(t, dataLoadSettings(nil))
	require.Empty(t, dataLoadSettings(&ir.DataConfig{}))
	require.Empty(t, dataLoadSettings(&ir.DataConfig{IgnoreColumns: []string{"updated_at"}}))
	require.Equal(t, ir.DataLoadSettings, dataLoadSettings(&ir.DataConfig{Tables: []string{"country"}}))
	require.NotEmpty(t, dataLoadSettings(&ir.DataConfig{Tables: []string{"country"}}))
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

// Without a listed table nothing is managed, and plan does not go looking
// for rows.
func TestPlan_NoRowWarningWithoutListedTable(t *testing.T) {
	for name, projectConfig := range map[string]string{
		"no [data] table":   ``,
		"empty tables list": "[data]\ntables = []\n",
	} {
		t.Run(name, func(t *testing.T) {
			warnings := captureWarnings(t)
			_, err := planWithDataConfig(t, ``, countryTable+countryRows, projectConfig)
			require.NoError(t, err)
			require.Empty(t, warnings.String())
		})
	}
}

// An INSERT in the schema files writes to the temporary schema of the plan
// database or fails. The search path of the load ends in public, and a table
// of that name there (a plan database that holds a copy of the real schema)
// must not take the row: it would outlive the plan, and the desired state
// would be read without it.
func TestPlan_InsertStaysInTemporarySchema(t *testing.T) {
	for name, desiredSQL := range map[string]string{
		"table is not created":              `CREATE TABLE city (id integer PRIMARY KEY); INSERT INTO public.country VALUES ('AU', 'Australia');`,
		"table is created after":            `INSERT INTO country VALUES ('AU', 'Australia'); ` + countryTable,
		"comment between the key words":     `INSERT /* rows */ INTO "country" VALUES ('AU', 'Australia'); ` + countryTable,
		"table is created after, no [data]": `INSERT INTO country VALUES ('AU', 'Australia'); ` + countryTable,
	} {
		t.Run(name, func(t *testing.T) {
			projectConfig := countryListed
			if strings.HasSuffix(name, "no [data]") {
				projectConfig = ``
			}
			config := dataPlanConfig(t, "public", countryTable, desiredSQL, projectConfig)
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

// A role that may read only some columns of a listed table is told so.
// information_schema.columns hides the others, and the rows would be read,
// compared and dumped without them.
func TestPlan_RejectsDataTableWithHiddenColumns(t *testing.T) {
	const reader, readerPassword = "pgschema_test_column_reader", "column_reader_password"
	const color = `CREATE TABLE color (id integer PRIMARY KEY, name text NOT NULL); INSERT INTO color VALUES (1, 'red');`
	grants := fmt.Sprintf(`
DO $$ BEGIN
    CREATE ROLE %[1]s LOGIN NOSUPERUSER PASSWORD '%[2]s';
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;
GRANT USAGE ON SCHEMA public TO %[1]s;
GRANT SELECT (id) ON color TO %[1]s;`, reader, readerPassword)

	config := dataPlanConfig(t, "public", color+grants, color, colorListed)
	usePlanDatabase(t, config)
	config.User, config.Password = reader, readerPassword

	_, err := generateDataPlan(t, config)
	require.ErrorContains(t, err, `table "color"`)
	require.ErrorContains(t, err, `1 of its 2 columns`)
}

// Rows are matched by the text of their key, read with a cast to text. A cast
// function of the user's own for the type of a key column decides that text,
// and need not keep two keys apart.
func TestPlan_RejectsKeyWithCastToText(t *testing.T) {
	const mood = `
CREATE TYPE mood AS ENUM ('red', 'blue');
CREATE FUNCTION mood_label(mood) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT 'label' $$;
CREATE TABLE color (id mood PRIMARY KEY, name text);
INSERT INTO color VALUES ('red', 'Red'), ('blue', 'Blue');
`
	for name, tc := range map[string]struct {
		target string
		want   string
	}{
		"cast function":                      {mood + `CREATE CAST (mood AS text) WITH FUNCTION mood_label(mood);`, `user-defined cast`},
		"cast that uses the output function": {mood + `CREATE CAST (mood AS text) WITH INOUT;`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planWithDataConfig(t, tc.target, mood, colorListed)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, `table "color": primary key column "id"`)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A foreign key with CASCADE, SET NULL or SET DEFAULT changes rows of the
// referencing table without a statement in the plan. So a plan that deletes a
// row of a table with such an ON DELETE action on it, or updates a column
// with such an ON UPDATE action on it, is not made: whether or not the
// referencing table is listed, wherever it is, and whether or not it has a
// row that the action would reach.
func TestPlan_RejectsRowChangesThatSetOffForeignKeyActions(t *testing.T) {
	const (
		country      = `CREATE TABLE country (id integer PRIMARY KEY, code text UNIQUE, name text);`
		twoCountries = `INSERT INTO country VALUES (1, 'AU', 'Australia'), (2, 'NZ', 'New Zealand');`
		oneCountry   = `INSERT INTO country VALUES (1, 'AU', 'Australia');`
		listed       = "[data]\ntables = ['country']\n"
	)
	taxRate := func(references string) string {
		return `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_id integer DEFAULT 0 REFERENCES country (id) ` + references + `, rate numeric);`
	}

	// The way out depends on where the foreign key with the action is.
	const (
		// In both states.
		changeAction = `that no statement of the plan names. Change the action of the foreign key to NO ACTION or RESTRICT in a plan of its own, before this row change, or make this row change in the database by hand: the next plan then has nothing left to do for it`
		// In the database, and no plan of this schema changes it.
		changeActionElsewhere = `that no statement of the plan names. Change the action of the foreign key to NO ACTION or RESTRICT, or make this row change in the database by hand: the next plan then has nothing left to do for it`
		// In the database, and the schema files take it away.
		keyChangeFirst = `The schema files drop that foreign key or change its action, but a row change is planned only once the database has no such action. Make the foreign key change in a plan of its own first, with table "country" left out of [data] tables, and list the table afterwards`
		// In the schema files.
		rowChangeFirst = `The plan adds that foreign key, or gives it that action, before it changes rows, and PostgreSQL would then change rows of "tax_rate" that no statement of the plan names. Leave the foreign key as the database has it for now (out of the schema files, if it is new), apply this row change, and add the foreign key or the action in the next plan`
	)

	for _, action := range []string{"CASCADE", "SET NULL", "SET DEFAULT"} {
		onDelete, onUpdate := "ON DELETE "+action, "ON UPDATE "+action
		byCode := `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU' REFERENCES country (code) ` + onUpdate + `);`
		const slugCountry = `CREATE TABLE country (id integer PRIMARY KEY, name text, slug text GENERATED ALWAYS AS (lower(name)) STORED UNIQUE);`
		bySlug := `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_slug text DEFAULT 'x' REFERENCES country (slug) ` + onUpdate + `);`
		// where is the place of the foreign key, when it is not in both.
		deletes := func(where string) string {
			return `table "country": the plan deletes rows, and ` + where + `foreign key "tax_rate_country_id_fkey" of table "tax_rate" references the table with ` + onDelete + `. `
		}
		updates := func(where, column string) string {
			return `table "country": the plan updates column "` + column + `", and ` + where + `foreign key "tax_rate_country_` + column + `_fkey" of table "tax_rate" references the column with ` + onUpdate + `. `
		}

		for name, tc := range map[string]struct {
			target, desired, config, want, wayOut string
		}{
			"delete, referencing table not listed": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + taxRate(onDelete) + oneCountry,
				config:  listed,
				want:    deletes(""),
				wayOut:  changeAction,
			},
			"delete, referencing table listed": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + taxRate(onDelete) + oneCountry,
				config:  "[data]\ntables = ['country', 'tax_rate']\n",
				want:    deletes(""),
				wayOut:  changeAction,
			},
			"delete, referencing column of a listed table ignored": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + taxRate(onDelete) + oneCountry,
				config:  "[data]\ntables = ['country', 'tax_rate']\nignore_columns = ['tax_rate.country_id']\n",
				want:    deletes(""),
				wayOut:  changeAction,
			},
			// The schema files never show the foreign key of an ignored table
			// or of another schema: no plan of this schema changes it.
			"delete, referencing table ignored": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + oneCountry,
				config:  listed + "\n[ignore]\ntables = ['tax_rate']\n",
				want:    deletes("in the database "),
				wayOut:  changeActionElsewhere,
			},
			// A table of the same name in the managed schema is another table.
			"delete, referencing table in another schema": {
				target: country + twoCountries + `CREATE TABLE users (id integer PRIMARY KEY); CREATE SCHEMA app;
CREATE TABLE app.users (id integer PRIMARY KEY, country_id integer DEFAULT 0 REFERENCES country (id) ` + onDelete + `);`,
				desired: country + oneCountry + `CREATE TABLE users (id integer PRIMARY KEY);`,
				config:  listed,
				want:    `table "country": the plan deletes rows, and in the database foreign key "users_country_id_fkey" of table "app"."users" references the table with ` + onDelete + `. `,
				wayOut:  changeActionElsewhere,
			},
			// The row with id 1 goes before the row with id 2 takes its code.
			"delete that runs early": {
				target:  country + taxRate(onDelete) + oneCountry,
				desired: country + taxRate(onDelete) + `INSERT INTO country VALUES (2, 'AU', 'Australia');`,
				config:  listed,
				want:    deletes(""),
				wayOut:  changeAction,
			},
			// Only the database has the action: the plan is what takes it
			// away, and it is told to do that on its own first.
			"delete, foreign key that the plan drops": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_id integer DEFAULT 0, rate numeric);` + oneCountry,
				config:  listed,
				want:    deletes("in the database "),
				wayOut:  keyChangeFirst,
			},
			"delete, foreign key whose action the plan takes away": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + taxRate("") + oneCountry,
				config:  listed,
				want:    deletes("in the database "),
				wayOut:  keyChangeFirst,
			},
			"delete, referencing table that the plan drops": {
				target:  country + taxRate(onDelete) + twoCountries,
				desired: country + oneCountry,
				config:  listed,
				want:    deletes("in the database "),
				wayOut:  keyChangeFirst,
			},
			// Only the schema files have the action: the row change goes
			// first, and the foreign key into the next plan.
			"delete, foreign key that the plan adds": {
				target:  country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_id integer DEFAULT 0, rate numeric);` + twoCountries,
				desired: country + taxRate(onDelete) + oneCountry,
				config:  listed,
				want:    deletes("in the schema files "),
				wayOut:  rowChangeFirst,
			},
			"delete, foreign key that the plan gives the action": {
				target:  country + taxRate("") + twoCountries,
				desired: country + taxRate(onDelete) + oneCountry,
				config:  listed,
				want:    deletes("in the schema files "),
				wayOut:  rowChangeFirst,
			},
			"update of a referenced unique column": {
				target:  country + byCode + oneCountry,
				desired: country + byCode + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				config:  listed,
				want:    updates("", "code"),
				wayOut:  changeAction,
			},
			"update, foreign key whose action the plan takes away": {
				target:  country + byCode + oneCountry,
				desired: country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU' REFERENCES country (code));` + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				config:  listed,
				want:    updates("in the database ", "code"),
				wayOut:  keyChangeFirst,
			},
			"update, foreign key that the plan adds": {
				target:  country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU');` + oneCountry,
				desired: country + byCode + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				config:  listed,
				want:    updates("in the schema files ", "code"),
				wayOut:  rowChangeFirst,
			},
			// The plan adds the column, fills it, and adds the foreign key to
			// it: the key waits for the next plan.
			"update, new column with a foreign key that the plan adds": {
				target:  `CREATE TABLE country (id integer PRIMARY KEY, name text); CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU'); INSERT INTO country VALUES (1, 'Australia');`,
				desired: `CREATE TABLE country (id integer PRIMARY KEY, name text, code text UNIQUE);` + byCode + `INSERT INTO country VALUES (1, 'Australia', 'AU');`,
				config:  listed,
				want:    updates("in the schema files ", "code"),
				wayOut:  rowChangeFirst,
			},
			// The statement sets name first and code second.
			"update of two columns, the referenced one second": {
				target:  `CREATE TABLE country (id integer PRIMARY KEY, name text, code text UNIQUE);` + byCode + `INSERT INTO country VALUES (1, 'Australia', 'AU');`,
				desired: `CREATE TABLE country (id integer PRIMARY KEY, name text, code text UNIQUE);` + byCode + `INSERT INTO country VALUES (1, 'Commonwealth of Australia', 'AUS');`,
				config:  listed,
				want:    updates("", "code"),
				wayOut:  changeAction,
			},
			// The delete sets nothing off; the update of the other row does.
			"delete and update, and the action is for updates": {
				target:  country + byCode + twoCountries,
				desired: country + byCode + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				config:  listed,
				want:    updates("", "code"),
				wayOut:  changeAction,
			},
			"delete and update, and the plan adds the action for updates": {
				target:  country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU');` + twoCountries,
				desired: country + byCode + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				config:  listed,
				want:    updates("in the schema files ", "code"),
				wayOut:  rowChangeFirst,
			},
			// pgschema does not work out what a generated column is computed
			// from: it counts as updated with its row.
			"update of a row with a referenced generated column": {
				target:  slugCountry + bySlug + `INSERT INTO country (id, name) VALUES (1, 'Australia');`,
				desired: slugCountry + bySlug + `INSERT INTO country (id, name) VALUES (1, 'Commonwealth of Australia');`,
				config:  listed,
				want:    updates("", "slug"),
				wayOut:  changeAction,
			},
			// Every foreign key is looked at, in both states, and every table
			// with a row change: the ones before it in name order are fine.
			"harmless foreign key before the one in the database": {
				target: country + taxRate(onDelete) + twoCountries +
					`CREATE TABLE audit (id integer PRIMARY KEY, country_code text REFERENCES country (code) ` + onUpdate + `);`,
				desired: country + taxRate(onDelete) + oneCountry +
					`CREATE TABLE audit (id integer PRIMARY KEY, country_code text REFERENCES country (code) ` + onUpdate + `);`,
				config: listed,
				want:   deletes(""),
				wayOut: changeAction,
			},
			"harmless foreign key before the one in the schema files": {
				target: country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_id integer DEFAULT 0, rate numeric);` + twoCountries +
					`CREATE TABLE audit (id integer PRIMARY KEY, country_id integer);`,
				desired: country + taxRate(onDelete) + oneCountry +
					`CREATE TABLE audit (id integer PRIMARY KEY, country_id integer REFERENCES country (id));`,
				config: listed,
				want:   deletes("in the schema files "),
				wayOut: rowChangeFirst,
			},
			"table with a row change before the one that is blocked": {
				target: country + taxRate(onDelete) + twoCountries +
					`CREATE TABLE color (id integer PRIMARY KEY, name text); INSERT INTO color VALUES (1, 'red');`,
				desired: country + taxRate(onDelete) + oneCountry +
					`CREATE TABLE color (id integer PRIMARY KEY, name text); INSERT INTO color VALUES (1, 'crimson');`,
				config: "[data]\ntables = ['color', 'country']\n",
				want:   deletes(""),
				wayOut: changeAction,
			},
		} {
			t.Run(action+"/"+name, func(t *testing.T) {
				_, err := planWithDataConfig(t, tc.target, tc.desired, tc.config)
				require.ErrorContains(t, err, tc.want)
				require.ErrorContains(t, err, tc.wayOut)
			})
		}

		// One step short of each error.
		for name, tc := range map[string]struct {
			target, desired, statement string
		}{
			"only inserts": {
				target:    country + taxRate(onDelete+" "+onUpdate) + oneCountry,
				desired:   country + taxRate(onDelete+" "+onUpdate) + twoCountries,
				statement: "INSERT INTO country (id, code, name) VALUES (2, 'NZ', 'New Zealand');",
			},
			"update of a column the foreign key does not reference": {
				target:    country + byCode + oneCountry,
				desired:   country + byCode + `INSERT INTO country VALUES (1, 'AU', 'Commonwealth of Australia');`,
				statement: "UPDATE country SET name = 'Commonwealth of Australia' WHERE id = 1;",
			},
			// The values of a primary key never change.
			"update, and the action is on the primary key": {
				target:    country + taxRate(onUpdate) + oneCountry,
				desired:   country + taxRate(onUpdate) + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				statement: "UPDATE country SET code = 'AUS' WHERE id = 1;",
			},
			"delete, and the action is for updates": {
				target:    country + taxRate(onUpdate) + twoCountries,
				desired:   country + taxRate(onUpdate) + oneCountry,
				statement: "DELETE FROM country WHERE id = 2;",
			},
			"update of the referenced column, and the action is for deletes": {
				target:    country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU' REFERENCES country (code) ` + onDelete + `);` + oneCountry,
				desired:   country + `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text DEFAULT 'AU' REFERENCES country (code) ` + onDelete + `);` + `INSERT INTO country VALUES (1, 'AUS', 'Australia');`,
				statement: "UPDATE country SET code = 'AUS' WHERE id = 1;",
			},
		} {
			t.Run(action+"/accepts "+name, func(t *testing.T) {
				// A foreign key to another table is not one to this table,
				// in the database or in the schema files.
				others := `CREATE TABLE region (id integer PRIMARY KEY, code text UNIQUE);
CREATE TABLE city (id integer PRIMARY KEY, code text DEFAULT 'x' REFERENCES region (code) ` + onDelete + " " + onUpdate + `);`
				migration, err := planWithDataConfig(t, tc.target+others, tc.desired+others, listed)
				require.NoError(t, err)
				require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), tc.statement)
			})
		}
	}

	// With NO ACTION, which is the default, and with RESTRICT, PostgreSQL
	// itself refuses the statement when a row depends on it.
	for _, action := range []string{"NO ACTION", "RESTRICT"} {
		t.Run(action, func(t *testing.T) {
			references := "ON DELETE " + action + " ON UPDATE " + action
			migration, err := planWithDataConfig(t, country+taxRate(references)+twoCountries, country+taxRate(references)+oneCountry, listed)
			require.NoError(t, err)
			require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "DELETE FROM country WHERE id = 2;")

			byCode := `CREATE TABLE tax_rate (id integer PRIMARY KEY, country_code text REFERENCES country (code) ` + references + `);`
			migration, err = planWithDataConfig(t, country+byCode+oneCountry, country+byCode+`INSERT INTO country VALUES (1, 'AUS', 'Australia');`, listed)
			require.NoError(t, err)
			require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "UPDATE country SET code = 'AUS' WHERE id = 1;")
		})
	}

	// A table that references itself in the database only: the plan drops
	// the foreign key, and is told to do that first.
	t.Run("self-reference that the plan drops", func(t *testing.T) {
		_, err := planWithDataConfig(t,
			`CREATE TABLE node (id integer PRIMARY KEY, parent_id integer REFERENCES node ON DELETE CASCADE); INSERT INTO node VALUES (1, NULL), (2, 1), (4, NULL);`,
			`CREATE TABLE node (id integer PRIMARY KEY, parent_id integer); INSERT INTO node VALUES (2, 1), (4, NULL);`,
			"[data]\ntables = ['node']\n")
		require.ErrorContains(t, err, `table "node": the plan deletes rows, and in the database foreign key "node_parent_id_fkey" of table "node" references the table with ON DELETE CASCADE. The schema files drop that foreign key or change its action, but a row change is planned only once the database has no such action. Make the foreign key change in a plan of its own first, with table "node" left out of [data] tables, and list the table afterwards`)
	})

	// A foreign key is the same one in both states by its name and its table.
	t.Run("same foreign key", func(t *testing.T) {
		rate := func(table, constraint string) string {
			return `CREATE TABLE ` + table + ` (id integer PRIMARY KEY, country_id integer, CONSTRAINT ` + constraint + ` FOREIGN KEY (country_id) REFERENCES country (id) ON DELETE CASCADE);`
		}
		const inDatabase = `table "country": the plan deletes rows, and in the database foreign key `

		// Another name on the same table: the plan drops one and adds one.
		_, err := planWithDataConfig(t, country+rate("tax_rate", "old_fk")+twoCountries, country+rate("tax_rate", "new_fk")+oneCountry, listed)
		require.ErrorContains(t, err, inDatabase+`"old_fk" of table "tax_rate" references the table with ON DELETE CASCADE. `+keyChangeFirst)

		// The same name on another table.
		_, err = planWithDataConfig(t,
			country+rate("a_rate", "shared_fk")+`CREATE TABLE b_rate (id integer PRIMARY KEY, country_id integer);`+twoCountries,
			country+`CREATE TABLE a_rate (id integer PRIMARY KEY, country_id integer);`+rate("b_rate", "shared_fk")+oneCountry, listed)
		require.ErrorContains(t, err, inDatabase+`"shared_fk" of table "a_rate" references the table with ON DELETE CASCADE. `+keyChangeFirst)

		// The same name on a table of the same name in another schema.
		_, err = planWithDataConfig(t,
			country+rate("tax_rate", "shared_fk")+twoCountries+`CREATE SCHEMA app;`+rate("app.tax_rate", "shared_fk"),
			country+rate("tax_rate", "shared_fk")+oneCountry, listed)
		require.ErrorContains(t, err, inDatabase+`"shared_fk" of table "app"."tax_rate" references the table with ON DELETE CASCADE. PostgreSQL would then change rows of "app"."tax_rate" `+changeActionElsewhere)
	})

	// One row-changing action in the database and another in the schema
	// files: the foreign key is in both, and both actions are named.
	t.Run("another action in the schema files", func(t *testing.T) {
		_, err := planWithDataConfig(t,
			country+taxRate("ON DELETE CASCADE")+twoCountries,
			country+taxRate("ON DELETE SET NULL")+oneCountry, listed)
		require.ErrorContains(t, err, `table "country": the plan deletes rows, and foreign key "tax_rate_country_id_fkey" of table "tax_rate" references the table with ON DELETE CASCADE (ON DELETE SET NULL in the schema files). PostgreSQL would then change rows of "tax_rate" `+changeAction)
	})

	// The second column of the key is updated, and the referencing table is
	// partitioned: one foreign key, with a catalog row for each partition.
	t.Run("key of two columns from a partitioned table", func(t *testing.T) {
		const tables = `CREATE TABLE country (id integer PRIMARY KEY, code text, region text, name text, UNIQUE (region, code));
CREATE TABLE visit (id integer, region text, code text, CONSTRAINT visit_country FOREIGN KEY (region, code) REFERENCES country (region, code) ON UPDATE CASCADE) PARTITION BY RANGE (id);
CREATE TABLE visit_1 PARTITION OF visit FOR VALUES FROM (0) TO (10);
CREATE TABLE visit_2 PARTITION OF visit FOR VALUES FROM (10) TO (20);`
		_, err := planWithDataConfig(t,
			tables+`INSERT INTO country VALUES (1, 'AU', 'Oceania', 'Australia');`,
			tables+`INSERT INTO country VALUES (1, 'AUS', 'Oceania', 'Australia');`, listed)
		require.ErrorContains(t, err, `table "country": the plan updates column "code", and foreign key "visit_country" of table "visit" references the column with ON UPDATE CASCADE`)

		migration, err := planWithDataConfig(t,
			tables+`INSERT INTO country VALUES (1, 'AU', 'Oceania', 'Australia');`,
			tables+`INSERT INTO country VALUES (1, 'AU', 'Oceania', 'Commonwealth of Australia');`, listed)
		require.NoError(t, err)
		require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "UPDATE country SET name = 'Commonwealth of Australia' WHERE id = 1;")
	})

	// In a managed schema other than public, and one whose name needs
	// quoting: a table of public is then the one named with its schema.
	t.Run("another managed schema", func(t *testing.T) {
		_, err := planSchemaWithDataConfig(t, "My Schema",
			country+taxRate("ON DELETE CASCADE")+twoCountries,
			country+taxRate("ON DELETE CASCADE")+oneCountry, listed)
		require.ErrorContains(t, err, `table "country": the plan deletes rows, and foreign key "tax_rate_country_id_fkey" of table "tax_rate" references the table with ON DELETE CASCADE`)

		_, err = planSchemaWithDataConfig(t, "My Schema",
			country+twoCountries+`CREATE TABLE public.users (id integer PRIMARY KEY, country_id integer REFERENCES country (id) ON DELETE SET NULL);`,
			country+oneCountry, listed)
		require.ErrorContains(t, err, `table "country": the plan deletes rows, and in the database foreign key "users_country_id_fkey" of table "public"."users" references the table with ON DELETE SET NULL. PostgreSQL would then change rows of "public"."users" `+changeActionElsewhere)

		// A table of the same name in another schema is another table.
		migration, err := planSchemaWithDataConfig(t, "My Schema",
			country+twoCountries+`CREATE TABLE public.country (id integer PRIMARY KEY);
CREATE TABLE public.users (id integer PRIMARY KEY, country_id integer REFERENCES public.country (id) ON DELETE CASCADE);`,
			country+oneCountry, listed)
		require.NoError(t, err)
		require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "DELETE FROM country WHERE id = 2;")

		// So is the one that a foreign key of the schema files references.
		const publicCountry = `CREATE TABLE public.country (id integer PRIMARY KEY);`
		const visit = `CREATE TABLE visit (id integer PRIMARY KEY, country_id integer REFERENCES public.country (id) ON DELETE CASCADE);`
		config := dataPlanConfig(t, "My Schema", publicCountry+country+visit+twoCountries, country+visit+oneCountry, listed)
		_, err = usePlanDatabase(t, config).Exec(publicCountry)
		require.NoError(t, err)
		migration, err = generateDataPlan(t, config)
		require.NoError(t, err)
		require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "DELETE FROM country WHERE id = 2;")
	})
}
