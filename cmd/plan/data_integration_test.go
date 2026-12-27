package plan

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

// planWithDataConfig plans the desired state against a target database built
// from targetSQL, with the given pgschema.toml.
func planWithDataConfig(t *testing.T, targetSQL, desiredSQL, projectConfig string) (*plan.Plan, error) {
	t.Helper()
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	conn, host, port, dbname, user, password := sharedTarget.CreateDatabase(t)
	_, err := conn.Exec(targetSQL)
	require.NoError(t, err)
	_, planHost, planPort, planDatabase, planUser, planPassword := sharedPlanDB.CreateDatabase(t)

	dir := t.TempDir()
	schemaFile := filepath.Join(dir, "schema.sql")
	require.NoError(t, os.WriteFile(schemaFile, []byte(desiredSQL), 0644))
	configFile := filepath.Join(dir, "pgschema.toml")
	require.NoError(t, os.WriteFile(configFile, []byte(projectConfig), 0644))

	config := &PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", File: schemaFile, ConfigFile: configFile, ApplicationName: "pgschema-test",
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
// contradiction in pgschema.toml, reported whichever database shows it first.
func TestPlan_RejectsDataTableThatIsIgnored(t *testing.T) {
	const country = `CREATE TABLE country (code text PRIMARY KEY, name text);`
	_, err := planWithDataConfig(t, country, country, "[data]\ntables = ['country']\n\n[ignore]\ntables = ['count*']\n")
	require.ErrorContains(t, err, `table "country" is listed under [data] tables and matched by [ignore] tables`)
	require.ErrorContains(t, err, "cannot be both managed and ignored")
}
