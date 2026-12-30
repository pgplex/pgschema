package postgres_test

import (
	"testing"

	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestApplySchemaDataLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	embedded, err := postgres.StartEmbeddedPostgres(testEmbeddedConfig(t))
	require.NoError(t, err)
	defer embedded.Stop()
	db, host, port, database, user, password := testutil.ConnectToPostgres(t, embedded)
	defer db.Close()
	major, err := testutil.GetMajorVersion(db)
	require.NoError(t, err)
	external, err := postgres.NewExternalDatabase(&postgres.ExternalDatabaseConfig{
		Host: host, Port: port, Database: database, Username: user, Password: password,
		TargetMajorVersion: major,
	})
	require.NoError(t, err)
	defer external.Stop()

	_, err = db.Exec("CREATE TABLE public.country (code text); INSERT INTO public.country VALUES ('XX')")
	require.NoError(t, err)
	for name, provider := range map[string]postgres.DesiredStateProvider{"embedded": embedded, "external": external} {
		t.Run(name, func(t *testing.T) {
			// The temporary schema has no country table yet. An unqualified
			// write on the provider's search path would land in public.
			// That holds with no table listed under [data] too: the settings
			// are empty then.
			for _, settings := range []string{ir.DataLoadSettings, ""} {
				for _, write := range []string{
					"INSERT INTO country VALUES ('AU');",
					"UPDATE country SET code = 'AU';",
					"UPDATE ONLY (country) SET code = 'AU';",
					"DELETE FROM country;",
					"TRUNCATE country;",
					"TRUNCATE TABLE ONLY country;",
					"MERGE INTO country USING (SELECT 'AU') AS s (code) ON false WHEN NOT MATCHED THEN INSERT VALUES (s.code);",
					"COPY country FROM PROGRAM 'echo AU';",
					"WITH gone AS (DELETE FROM country RETURNING code) SELECT count(*) FROM gone;",
				} {
					err := provider.ApplySchema(t.Context(), "public", write, settings)
					require.ErrorContains(t, err, "does not exist", write)
					var codes string
					require.NoError(t, db.QueryRow("SELECT coalesce(string_agg(code, ','), '') FROM public.country").Scan(&codes))
					require.Equal(t, "XX", codes, write)
				}
			}

			// A function that writes to a table of another schema on the
			// search path is only defined, not run.
			require.NoError(t, provider.ApplySchema(t.Context(), "app", `
				CREATE FUNCTION add_country() RETURNS void LANGUAGE sql BEGIN ATOMIC INSERT INTO country VALUES ('AU'); END;`, ""))

			// A session setting must reach the connection running the INSERT.
			settings := ir.DataLoadSettings + "; SET pgschema.test_code = 'AU'"
			err := provider.ApplySchema(t.Context(), "public", `
				CREATE TABLE country (code text);
				INSERT INTO public.country VALUES (current_setting('pgschema.test_code'));
				INSERT INTO country VALUES ('nz'), ('XX');
				UPDATE ONLY country SET code = upper(code) WHERE code = 'nz';
				DELETE FROM public.country WHERE code = 'XX';`, settings)
			require.NoError(t, err)
			var codes string
			table := ir.QuoteIdentifier(provider.GetSchemaName()) + ".country"
			require.NoError(t, db.QueryRow("SELECT string_agg(code, ',' ORDER BY code) FROM "+table).Scan(&codes))
			require.Equal(t, "AU,NZ", codes)
			require.NoError(t, db.QueryRow("SELECT string_agg(code, ',') FROM public.country").Scan(&codes))
			require.Equal(t, "XX", codes)
		})
	}
}
