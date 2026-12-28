package cmd

import (
	"os"
	"strconv"
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// The locked read and the writes must target the same table as plan. The key
// order differs from the table's column order, and 2 sorts before 10 as an
// integer but after it as text.
func TestSavedDataPlanCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	db, host, port, database, user, password := target.CreateDatabase(t)
	const definition = `"Tax.Rate" (label text, region text, "No" integer, PRIMARY KEY ("No", region));`
	_, err := db.Exec(`CREATE SCHEMA "Catalog";
        CREATE TABLE "Catalog".` + definition + `
        INSERT INTO "Catalog"."Tax.Rate" VALUES ('before','z',2), ('keep','a',10);
        CREATE TABLE public.` + definition + `
        INSERT INTO public."Tax.Rate" VALUES ('other','z',2);`)
	require.NoError(t, err)
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("pgschema.toml", []byte("[data]\ntables = ['Tax*']\n"), 0600))
	require.NoError(t, os.WriteFile("schema.sql", []byte(`CREATE TABLE `+definition+`
        INSERT INTO "Tax.Rate" VALUES ('after','z',2), ('keep','a',10);`), 0600))
	run := func(command string, args ...string) error {
		_, err := runCLI(t, append([]string{command, "--host", host, "--port", strconv.Itoa(port), "--db", database, "--user", user, "--password", password, "--schema", "Catalog"}, args...)...)
		return err
	}
	require.NoError(t, run("plan", "--file", "schema.sql", "--output-json", "plan.json"))
	require.NoError(t, run("apply", "--plan", "plan.json", "--auto-approve"))
	var managed, other string
	require.NoError(t, db.QueryRow(`SELECT c.label, p.label FROM "Catalog"."Tax.Rate" c JOIN public."Tax.Rate" p USING ("No", region)`).Scan(&managed, &other))
	require.Equal(t, "after", managed)
	require.Equal(t, "other", other)
}
