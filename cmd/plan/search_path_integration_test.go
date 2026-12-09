package plan

import (
	"context"
	"fmt"
	"testing"

	"github.com/pgplex/pgschema/cmd/dump"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestPlan_EmptySearchPathEntries(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	target := testutil.SetupPostgres(t)
	defer target.Stop()
	db, host, port, name, user, password := testutil.ConnectToPostgres(t, target)
	defer db.Close()
	_, err := db.ExecContext(context.Background(), `
		CREATE SCHEMA extensions;
		CREATE FUNCTION public.demo_fn() RETURNS integer
		LANGUAGE plpgsql SECURITY DEFINER
		SET search_path = '', public, extensions
		AS $$ BEGIN RETURN 1; END; $$;
	`)
	require.NoError(t, err)
	dumped, err := dump.ExecuteDump(&dump.DumpConfig{
		Host: host, Port: port, DB: name, User: user, Password: password,
		Schema: "public", NoComments: true,
	})
	require.NoError(t, err)
	require.Contains(t, dumped, "SET search_path = '', public, extensions")
	file := writeSchemaFile(t, dumped)

	for _, external := range []bool{false, true} {
		t.Run(fmt.Sprintf("external=%t", external), func(t *testing.T) {
			config := &PlanConfig{
				Host: host, Port: port, DB: name, User: user, Password: password,
				Schema: "public", File: file,
			}
			if external {
				config.PlanDBHost, config.PlanDBPort, config.PlanDBDatabase = host, port, name
				config.PlanDBUser, config.PlanDBPassword = user, password
			}
			p := generateTestPlan(t, config)
			require.False(t, p.HasAnyChanges(), p.HumanColored(false))
		})
	}
}
