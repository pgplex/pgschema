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
// OWNER TO (issue #602), ALTER DEFAULT PRIVILEGES without IN SCHEMA
// (issue #603), and extended statistics while manage_statistics is off
// (issue #778).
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
		CREATE STATISTICS item_stats ON id, value FROM item;
		COMMENT ON STATISTICS item_stats IS 'not managed';
		ALTER TABLE item ALTER COLUMN value SET STATISTICS 500;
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
	require.Contains(t, out, "Warning: statement has no effect: CREATE STATISTICS item_stats ON id, value FROM item")
	require.Contains(t, out, "Warning: statement has no effect: COMMENT ON STATISTICS item_stats IS")
	require.Contains(t, out, "manage_statistics = true")
	// A column's statistics target is not an extended statistics object.
	require.NotContains(t, out, "SET STATISTICS 500")
}
