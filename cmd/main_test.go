package cmd

import (
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pgplex/pgschema/cmd/apply"
	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

var (
	generate = flag.Bool("generate", false, "generate expected test output files instead of comparing")
	// sharedEmbeddedPG builds the desired state for the tests of this package.
	sharedEmbeddedPG *postgres.EmbeddedPostgres
	// sharedTarget hosts the databases that tests plan against and apply to.
	// It is separate from sharedEmbeddedPG because roles are shared by all
	// databases of a server.
	sharedTarget testutil.SharedPostgres
)

func TestMain(m *testing.M) {
	flag.Parse()
	util.DataEnabled = true

	sharedEmbeddedPG = testutil.SetupPostgres(nil)
	defer sharedEmbeddedPG.Stop()
	defer sharedTarget.Stop()

	m.Run()
}

// targetDB is a database of its own for one test, with the pgschema commands
// tests run against it.
type targetDB struct {
	*testutil.Database
}

// newTargetDB creates an empty target database and moves the test to an empty
// directory, where the commands look for pgschema.toml and tests put their
// schema files.
func newTargetDB(t *testing.T) *targetDB {
	t.Helper()
	db := &targetDB{sharedTarget.NewDatabase(t)}
	t.Chdir(t.TempDir())
	return db
}

// as returns the same database for commands that connect as another role.
func (db *targetDB) as(user, password string) *targetDB {
	other := *db.Database
	other.User, other.Password = user, password
	return &targetDB{&other}
}

// named returns another database of the same server for the commands. Its Conn
// is still connected to the first one.
func (db *targetDB) named(name string) *targetDB {
	other := *db.Database
	other.Name = name
	return &targetDB{&other}
}

func (db *targetDB) connection() *util.ConnectionConfig {
	return &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: db.User, Password: db.Password}
}

// tryPlan plans schema.sql, in the working directory, against a schema.
func (db *targetDB) tryPlan(schema string) (*plan.Plan, error) {
	return planCmd.GeneratePlan(&planCmd.PlanConfig{
		TargetConnection: db.connection(), Schema: schema, File: "schema.sql",
	}, sharedEmbeddedPG)
}

// plan is tryPlan for a plan that must succeed.
func (db *targetDB) plan(t *testing.T, schema string) *plan.Plan {
	t.Helper()
	p, err := db.tryPlan(schema)
	require.NoError(t, err)
	return p
}

// tryApply applies a plan to a schema.
func (db *targetDB) tryApply(schema string, p *plan.Plan) error {
	return apply.ApplyMigration(&apply.ApplyConfig{
		TargetConnection: db.connection(), Schema: schema, Plan: p, AutoApprove: true, Quiet: true,
	}, nil)
}

// apply is tryApply for a plan that must succeed.
func (db *targetDB) apply(t *testing.T, schema string, p *plan.Plan) {
	t.Helper()
	require.NoError(t, db.tryApply(schema, p), "plan:\n%s", sqlOf(p))
}

// requireNoChanges checks that planning schema.sql again finds nothing to do.
func (db *targetDB) requireNoChanges(t *testing.T, schema string) {
	t.Helper()
	p := db.plan(t, schema)
	require.False(t, p.HasAnyChanges(), "plan:\n%s", sqlOf(p))
}

// cli runs a pgschema command line against the database.
func (db *targetDB) cli(t *testing.T, command string, args ...string) (string, error) {
	t.Helper()
	return runCLI(t, append([]string{command, "--host", db.Host, "--port", strconv.Itoa(db.Port),
		"--db", db.Name, "--user", db.User, "--password", db.Password}, args...)...)
}

func sqlOf(p *plan.Plan) string { return p.ToSQL(plan.SQLFormatRaw) }

// reload passes a plan through its JSON file format, as apply --plan reads it.
func reload(t *testing.T, p *plan.Plan) *plan.Plan {
	t.Helper()
	data, err := p.ToJSON()
	require.NoError(t, err)
	loaded, err := plan.FromJSON([]byte(data))
	require.NoError(t, err)
	return loaded
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(name, []byte(content), 0600))
}

// runCLI runs pgschema through the root command and returns what it printed to
// stdout.
func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	command, _, err := RootCmd.Find(args)
	require.NoError(t, err)
	testutil.ResetFlags(t, command.Flags())

	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	require.NoError(t, err)
	defer stdout.Close()
	original := os.Stdout
	os.Stdout = stdout
	defer func() { os.Stdout = original }()

	RootCmd.SetArgs(args)
	runErr := RootCmd.Execute()

	output, err := os.ReadFile(stdout.Name())
	require.NoError(t, err)
	return string(output), runErr
}
