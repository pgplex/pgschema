package dump

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

// dumpWithDataConfig dumps a database built from statements, with the given
// pgschema.toml.
func dumpWithDataConfig(t *testing.T, statements, projectConfig string) (string, error) {
	t.Helper()
	db := sharedPG.NewDatabase(t)
	db.Exec(t, statements)
	config := configFor(db, "public")
	config.ConfigFile = filepath.Join(t.TempDir(), "pgschema.toml")
	require.NoError(t, os.WriteFile(config.ConfigFile, []byte(projectConfig), 0644))
	return ExecuteDump(config)
}

// dump refuses a database whose [data] tables pgschema cannot manage: the
// files it writes are a desired state, and plan would refuse them.
func TestDump_RejectsUnmanageableDataTable(t *testing.T) {
	const statements = `
CREATE TABLE country (code text PRIMARY KEY, name text);
CREATE TABLE token (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), label text);
`
	_, err := dumpWithDataConfig(t, statements, "[data]\ntables = ['country', 'token']\n")
	require.ErrorContains(t, err, `table "token": primary key column "id" has a default`)

	// The same database, with only the table that follows the rules listed.
	output, err := dumpWithDataConfig(t, statements, "[data]\ntables = ['country']\n")
	require.NoError(t, err)
	require.Contains(t, output, "CREATE TABLE IF NOT EXISTS token")

	_, err = dumpWithDataConfig(t, statements, "[data]\ntables = ['country']\n\n[ignore]\ntables = ['country']\n")
	require.ErrorContains(t, err, "cannot be both managed and ignored")
}

// plan refuses schema files without a table that [data] names, so dump must
// not write them. Patterns that match nothing are fine.
func TestDump_ListedTableMissing(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	db.Exec(t, "CREATE TABLE country (id int PRIMARY KEY); CREATE VIEW region AS SELECT 1 AS id;")
	config := configFor(db, "public")
	config.ConfigFile = filepath.Join(t.TempDir(), "pgschema.toml")
	for _, tt := range []struct{ tables, missing string }{
		{"['country', 'city']", "city"},
		{"['region']", "region"},
		{"['country', 'ref_*']", ""},
		{"['country', 'city', '!city']", ""},
	} {
		t.Run(tt.tables, func(t *testing.T) {
			require.NoError(t, os.WriteFile(config.ConfigFile, []byte("[data]\ntables = "+tt.tables+"\n"), 0644))
			_, err := ExecuteDump(config)
			if tt.missing == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, `table "`+tt.missing+`" is not in schema "public" of the database`)
		})
	}
}

// The dump cannot be loaded without the referenced rows, so say which are
// missing. A row that references none, or an ignored column, needs no parent.
func TestDump_WarnsAboutMissingParentRows(t *testing.T) {
	db := sharedPG.NewDatabase(t)
	db.Exec(t, `
		CREATE TABLE users (id int PRIMARY KEY);
		CREATE TABLE country (id int PRIMARY KEY, author int REFERENCES users);
		CREATE TABLE region (id int PRIMARY KEY, author int REFERENCES users);
		INSERT INTO users VALUES (1);
		INSERT INTO country VALUES (1, 1);
		INSERT INTO region VALUES (1, NULL);`)
	for _, tt := range []struct {
		name string
		data ir.DataConfig
		want bool
	}{
		{"unlisted parent", ir.DataConfig{Tables: []string{"country", "region"}}, true},
		{"listed parent", ir.DataConfig{Tables: []string{"country", "users"}}, false},
		{"ignored column", ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"author"}}, false},
		{"no reference", ir.DataConfig{Tables: []string{"region"}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			projectConfig := util.Config{Data: &tt.data}
			schemaIR, err := projectConfig.InspectDatabase(&util.ConnectionConfig{
				Host: db.Host, Port: db.Port, Database: db.Name, User: db.User, Password: db.Password,
			}, "public", "")
			require.NoError(t, err)
			var warning strings.Builder
			warnMissingParentRows(&warning, schemaIR, "public")
			if !tt.want {
				require.Empty(t, warning.String())
				return
			}
			require.Equal(t, 1, strings.Count(warning.String(), "Warning:"))
			require.Contains(t, warning.String(), `rows of table "country" reference table "users"`)
		})
	}
}

func TestDump_Data(t *testing.T) {
	for _, fixture := range []struct {
		name, file string
		tables     []string
	}{
		{"dependencies", "../../testdata/dump/config_data/raw.sql", []string{"country", "city", "tax_rate"}},
		{"types", "../../testdata/diff/data/types/new.sql", []string{"setting"}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db := sharedPG.NewDatabase(t)
			db.Exec(t, readDumpFile(t, fixture.file))
			if fixture.name == "types" {
				// A line of text that looks like an include must stay in the value.
				db.Exec(t, "UPDATE setting SET note = $1 WHERE id = 1", "first\r\n\\i missing.sql\nlast\\")
			}
			cfg := *configFor(db, "public")
			cfg.ConfigFile = filepath.Join(filepath.Dir(fixture.file), "pgschema.toml")
			t.Run("single", func(t *testing.T) { checkDataDump(t, cfg, fixture.tables) })
			cfg.MultiFile = true
			t.Run("multi", func(t *testing.T) { checkDataDump(t, cfg, fixture.tables) })
			cfg.QualifySchema, cfg.NoComments = true, true
			t.Run("qualified without headers", func(t *testing.T) { checkDataDump(t, cfg, fixture.tables) })
		})
	}
}

func readDumpFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// Check the exact row blocks as well as loading them via the plan command.
func checkDataDump(t *testing.T, cfg DumpConfig, tables []string) {
	dir := t.TempDir()
	cfg.File = filepath.Join(dir, "main.sql")
	output, err := ExecuteDump(&cfg)
	require.NoError(t, err)
	if cfg.MultiFile {
		require.Empty(t, output)
		main := readDumpFile(t, cfg.File)
		var includes strings.Builder
		for _, table := range tables {
			rel := filepath.Join("data", table+".sql")
			includes.WriteString("\\i " + rel + "\n")
			output += readDumpFile(t, filepath.Join(dir, rel))
		}
		require.True(t, strings.HasSuffix(main, includes.String()), main)
		require.Equal(t, len(tables), strings.Count(main, "\\i data/"))
		require.NoFileExists(t, filepath.Join(dir, "data/users.sql"))
		require.NoFileExists(t, filepath.Join(dir, "data/empty_table.sql"))
	} else {
		require.NoError(t, os.WriteFile(cfg.File, []byte(output), 0600))
	}

	require.Equal(t, len(tables), strings.Count(output, "INSERT INTO "))
	if cfg.NoComments {
		require.NotContains(t, output, "Type: TABLE DATA")
	} else {
		require.Equal(t, len(tables), strings.Count(output, "Type: TABLE DATA"))
	}
	if cfg.QualifySchema {
		require.Equal(t, len(tables), strings.Count(output, "INSERT INTO public."))
		output = strings.ReplaceAll(output, "INSERT INTO public.", "INSERT INTO ")
	}
	if tables[0] == "setting" {
		require.Contains(t, output, "note) OVERRIDING SYSTEM VALUE VALUES")
		require.NotContains(t, output, "\r")
	} else {
		require.Contains(t, output, "INSERT INTO country (code, name) VALUES\n    ('CI', 'Côte d''Ivoire'),\n    ('NZ', 'New Zealand');")
		require.Contains(t, output, "INSERT INTO city (id, country_code) VALUES\n    (2, 'CI'),\n    (10, 'NZ');")
		require.True(t, strings.HasSuffix(strings.TrimSpace(output), "INSERT INTO tax_rate (city_id, rate) VALUES\n    (2, 18),\n    (10, NULL);"), output)
		require.NotContains(t, output, "unlisted user")
	}

	again, err := plan.GeneratePlan(&plan.PlanConfig{
		Host: cfg.Host, Port: cfg.Port, DB: cfg.DB, User: cfg.User, Password: cfg.Password,
		Schema: cfg.Schema, ConfigFile: cfg.ConfigFile, File: cfg.File,
	}, sharedPlanDB.Server(t))
	require.NoError(t, err)
	require.Empty(t, again.Groups)
}
