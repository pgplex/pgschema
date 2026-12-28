package plan

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPlan_WarnsAboutNoEffectStatements verifies that statements pgschema never
// plans are reported instead of silently yielding an empty plan: object
// OWNER TO (issue #602) and ALTER DEFAULT PRIVILEGES without IN SCHEMA
// (issue #603).
//
// The statements name a role that exists nowhere. They are dropped before role
// validation and before the plan database, so neither rejects them.
func TestPlan_WarnsAboutNoEffectStatements(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	conn, host, port, dbname, user, password := sharedTarget.CreateDatabase(t)

	_, err := conn.ExecContext(ctx, `
		CREATE TABLE item (id integer PRIMARY KEY, value integer NOT NULL);
		CREATE TABLE note (id integer PRIMARY KEY);
	`)
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE TABLE item (id integer PRIMARY KEY, value integer NOT NULL);
		ALTER TABLE item OWNER TO absent_role;
		CREATE TABLE note (id integer);
		ALTER TABLE note OWNER TO absent_role, ADD PRIMARY KEY (id);
		ALTER DEFAULT PRIVILEGES FOR ROLE absent_role GRANT SELECT ON TABLES TO absent_role;
		ALTER SCHEMA public OWNER TO absent_role;
		ALTER DATABASE absent_database OWNER TO absent_role;
	`), 0644))

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	config := &PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", File: file, ApplicationName: "pgschema-test",
	}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.False(t, p.HasAnyChanges(), "plan should be empty, got:\n%s", p.HumanColored(false))

	out := warnings.String()
	require.Contains(t, out, "Warning: statement has no effect: ALTER TABLE item OWNER TO absent_role")
	require.Contains(t, out, "unsupported#object-ownership")
	// Only the OWNER TO action is dropped: the primary key still reaches the
	// plan database, or the plan above would not be empty.
	require.Contains(t, out, "Warning: OWNER TO action has no effect: ALTER TABLE note OWNER TO absent_role, ADD PRIMARY KEY (id)")
	require.Contains(t, out, "Warning: statement has no effect: ALTER DEFAULT PRIVILEGES FOR ROLE absent_role GRANT SELECT ON TABLES TO absent_role")
	require.Contains(t, out, "unsupported#global-default-privileges")
	require.Contains(t, out, "Warning: statement has no effect: ALTER SCHEMA public OWNER TO absent_role")
	require.Contains(t, out, "Warning: statement has no effect: ALTER DATABASE absent_database OWNER TO absent_role")
}

// TestPlan_ExternalPlanDatabaseKeepsOwners verifies that planning changes no
// owner. ALTER DATABASE and ALTER SCHEMA name their object, so on an external
// plan database they reach past the temporary schema: with the plan database on
// the target's cluster, plan used to hand the target database and the plan
// database's public schema to the role in the schema file.
func TestPlan_ExternalPlanDatabaseKeepsOwners(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	// Both databases are on one cluster, as when a plan database is created
	// next to the target.
	targetConn, host, port, targetDB, user, password := sharedTarget.CreateDatabase(t)
	planConn, _, _, planDB, _, _ := sharedTarget.CreateDatabase(t)

	const role = "no_effect_new_owner"
	_, err := targetConn.ExecContext(ctx, "CREATE ROLE "+role)
	require.NoError(t, err)

	// attribute is a valid unquoted schema name that the scanner must not take
	// for the keyword that introduces a renamed attribute.
	_, err = planConn.ExecContext(ctx, "CREATE SCHEMA attribute")
	require.NoError(t, err)

	owners := func() (database, public, attribute string) {
		require.NoError(t, targetConn.QueryRowContext(ctx,
			"SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", targetDB).Scan(&database))
		schemaOwner := "SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = $1"
		require.NoError(t, planConn.QueryRowContext(ctx, schemaOwner, "public").Scan(&public))
		require.NoError(t, planConn.QueryRowContext(ctx, schemaOwner, "attribute").Scan(&attribute))
		return database, public, attribute
	}
	databaseOwner, publicOwner, attributeOwner := owners()
	// The role cannot be dropped while it owns anything, so give back whatever
	// a failing run handed it.
	t.Cleanup(func() {
		_, _ = targetConn.ExecContext(ctx, "ALTER DATABASE "+targetDB+" OWNER TO "+databaseOwner)
		_, _ = planConn.ExecContext(ctx, "ALTER SCHEMA public OWNER TO "+publicOwner)
		_, _ = planConn.ExecContext(ctx, "ALTER SCHEMA attribute OWNER TO "+attributeOwner)
		_, _ = targetConn.ExecContext(ctx, "DROP ROLE IF EXISTS "+role)
	})

	file := filepath.Join(t.TempDir(), "schema.sql")
	require.NoError(t, os.WriteFile(file, []byte(`
		CREATE TABLE "O'Brien" (id integer PRIMARY KEY);
		ALTER DATABASE `+targetDB+` OWNER TO `+role+`;
		ALTER SCHEMA public OWNER TO `+role+`;
		ALTER SCHEMA attribute OWNER TO `+role+`;
	`), 0644))

	var warnings bytes.Buffer
	warningWriter = &warnings
	defer func() { warningWriter = os.Stderr }()

	config := &PlanConfig{
		Host: host, Port: port, DB: targetDB, User: user, Password: password,
		Schema: "public", File: file, ApplicationName: "pgschema-test",
		PlanDBHost: host, PlanDBPort: port, PlanDBDatabase: planDB, PlanDBUser: user, PlanDBPassword: password,
	}
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)
	defer provider.Stop()

	p, err := GeneratePlan(config, provider)
	require.NoError(t, err)
	require.True(t, p.HasAnyChanges(), "the table should still be planned")

	gotDatabaseOwner, gotPublicOwner, gotAttributeOwner := owners()
	require.Equal(t, databaseOwner, gotDatabaseOwner, "plan changed the target database's owner")
	require.Equal(t, publicOwner, gotPublicOwner, "plan changed the owner of the plan database's public schema")
	require.Equal(t, attributeOwner, gotAttributeOwner, "plan changed the owner of the plan database's attribute schema")

	out := warnings.String()
	require.Contains(t, out, "Warning: statement has no effect: ALTER DATABASE "+targetDB+" OWNER TO "+role)
	require.Contains(t, out, "Warning: statement has no effect: ALTER SCHEMA public OWNER TO "+role)
	require.Contains(t, out, "Warning: statement has no effect: ALTER SCHEMA attribute OWNER TO "+role)
}
