package cmd

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// The locked read and the writes must target the same table as plan. The key
// order differs from the table's column order, and 2 sorts before 10 as an
// integer but after it as text.
func TestSavedDataPlanCLI(t *testing.T) {
	db := newTargetDB(t)
	const definition = `"Tax.Rate" (label text, region text, "No" integer, PRIMARY KEY ("No", region));`
	db.Exec(t, `CREATE SCHEMA "Catalog";
		CREATE TABLE "Catalog".`+definition+`
		INSERT INTO "Catalog"."Tax.Rate" VALUES ('before','z',2), ('keep','a',10);
		CREATE TABLE public.`+definition+`
		INSERT INTO public."Tax.Rate" VALUES ('other','z',2);`)
	writeFile(t, "pgschema.toml", "[data]\ntables = ['Tax*']\n")
	writeFile(t, "schema.sql", `CREATE TABLE `+definition+`
		INSERT INTO "Tax.Rate" VALUES ('after','z',2), ('keep','a',10);`)
	run := func(command string, args ...string) {
		t.Helper()
		_, err := runCLI(t, append([]string{command, "--host", db.Host, "--port", strconv.Itoa(db.Port), "--db", db.Name, "--user", db.User, "--password", db.Password, "--schema", "Catalog"}, args...)...)
		require.NoError(t, err)
	}
	run("plan", "--file", "schema.sql", "--output-json", "plan.json")
	run("apply", "--plan", "plan.json", "--auto-approve")
	var managed, other string
	require.NoError(t, db.Conn.QueryRow(`SELECT c.label, p.label FROM "Catalog"."Tax.Rate" c JOIN public."Tax.Rate" p USING ("No", region)`).Scan(&managed, &other))
	require.Equal(t, "after", managed)
	require.Equal(t, "other", other)
}
