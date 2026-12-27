package plan

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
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
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	conn, host, port, dbname, user, password := sharedTarget.CreateDatabase(t)
	quoted := ir.QuoteIdentifier(schema)
	_, err := conn.Exec("CREATE SCHEMA IF NOT EXISTS " + quoted + "; SET search_path = " + quoted + "; " + targetSQL)
	require.NoError(t, err)
	_, planHost, planPort, planDatabase, planUser, planPassword := sharedPlanDB.CreateDatabase(t)

	dir := t.TempDir()
	schemaFile := filepath.Join(dir, "schema.sql")
	require.NoError(t, os.WriteFile(schemaFile, []byte(desiredSQL), 0644))
	configFile := filepath.Join(dir, "pgschema.toml")
	require.NoError(t, os.WriteFile(configFile, []byte(projectConfig), 0644))

	config := &PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: schema, File: schemaFile, ConfigFile: configFile, ApplicationName: "pgschema-test",
		PlanDBHost: planHost, PlanDBPort: planPort, PlanDBDatabase: planDatabase,
		PlanDBUser: planUser, PlanDBPassword: planPassword,
	}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	return GeneratePlan(config, provider)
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
	const projectConfig = "[data]\ntables = ['status_label', 'audit']\n"
	for _, schema := range []string{"My Schema", "my-schema"} {
		t.Run(schema, func(t *testing.T) {
			migration, err := planSchemaWithDataConfig(t, schema, ``, lookups, projectConfig)
			require.NoError(t, err)
			require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "CREATE TABLE IF NOT EXISTS status_label")

			_, err = planSchemaWithDataConfig(t, schema, lookups, lookups+audit, projectConfig)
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
