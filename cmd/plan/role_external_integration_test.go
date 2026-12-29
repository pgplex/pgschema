package plan

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestExternalDatabase_StubsReferencedRoles verifies that an external plan
// database gets stub roles for the schema's grantees, and that only the roles
// pgschema created are dropped, as soon as the plan is generated (issue #450).
func TestExternalDatabase_StubsReferencedRoles(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
	target.Exec(t, `
		CREATE ROLE app_workspace;
		CREATE ROLE shared_role;
		CREATE TABLE users (id integer PRIMARY KEY);
		GRANT SELECT ON users TO app_workspace, shared_role;
	`)

	// shared_role already exists on the plan host; app_workspace does not.
	planDB.Exec(t, "CREATE ROLE shared_role")

	roleExists := func(name string) bool {
		return planDB.Count(t, "SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname = $1", name) == 1
	}

	config := externalConfig(target, planDB, writeSchemaFile(t, `
		CREATE TABLE users (id integer PRIMARY KEY);
		GRANT SELECT ON users TO app_workspace, shared_role;
	`))
	provider, err := CreateDesiredStateProvider(config)
	require.NoError(t, err)

	// The GRANT to app_workspace only applies in the plan database if a stub
	// stands in for it there.
	require.False(t, roleExists("app_workspace"))
	p, err := GeneratePlan(config, provider)
	require.NoError(t, err, "plan must succeed without CREATE ROLE in the desired state")
	require.False(t, p.HasAnyChanges(), "desired state matches target; plan should be empty, got:\n%s", p.HumanColored(false))
	// Not only on Stop: apply runs the plan before that, and on a shared
	// cluster the stub would be in the way of a role the plan creates.
	require.False(t, roleExists("app_workspace"), "stub role must be dropped once the plan is generated")

	require.NoError(t, provider.Stop())
	require.False(t, roleExists("app_workspace"))
	require.True(t, roleExists("shared_role"), "pre-existing role must never be dropped")
}
