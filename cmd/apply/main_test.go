package apply

import (
	"os"
	"path/filepath"
	"testing"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

var (
	// sharedEmbeddedPG builds the desired state for the tests of this package.
	sharedEmbeddedPG *postgres.EmbeddedPostgres
	// sharedTarget hosts the databases that tests apply to. It is separate from
	// sharedEmbeddedPG because roles are shared by all databases of a server.
	sharedTarget testutil.SharedPostgres
)

func TestMain(m *testing.M) {
	util.DataEnabled = true
	sharedEmbeddedPG = testutil.SetupPostgres(nil)
	defer sharedEmbeddedPG.Stop()
	defer sharedTarget.Stop()

	m.Run()
}

// writeSchemaFile writes desired-state SQL to a temporary file and returns its path.
func writeSchemaFile(t *testing.T, sql string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(sql), 0644))
	return file
}

// planFile plans a schema file against a schema of the database.
func planFile(t *testing.T, db *testutil.Database, schema, file string) *plan.Plan {
	t.Helper()
	p, err := planCmd.GeneratePlan(&planCmd.PlanConfig{
		Host: db.Host, Port: db.Port, DB: db.Name, User: db.User, Password: db.Password,
		Schema: schema, File: file, ApplicationName: "pgschema",
	}, sharedEmbeddedPG)
	require.NoError(t, err)
	return p
}

// configFor returns the settings to apply to a schema of the database without
// questions or output. The caller adds a Plan or a File.
func configFor(db *testutil.Database, schema string) *ApplyConfig {
	return &ApplyConfig{
		Host: db.Host, Port: db.Port, DB: db.Name, User: db.User, Password: db.Password,
		Schema: schema, AutoApprove: true, NoColor: true, Quiet: true, ApplicationName: "pgschema",
	}
}

// applyPlanTo applies a plan to the public schema of the database.
func applyPlanTo(db *testutil.Database, p *plan.Plan) error {
	config := configFor(db, "public")
	config.Plan = p
	return ApplyMigration(config, nil)
}

// requireContainsAll checks that text has each of the parts.
func requireContainsAll(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		require.Contains(t, text, part)
	}
}
