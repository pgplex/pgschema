package dump

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/internal/include"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestDumpCommand_Issue728DefaultPrivilegeOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	pg := testutil.SetupPostgres(t)
	defer pg.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, pg)
	defer conn.Close()
	ctx := context.Background()
	fixture, err := os.ReadFile("../../testdata/dump/issue_728_default_privilege_order/pgdump.sql")
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, string(fixture))
	require.NoError(t, err)

	// Compare catalog ACL entries directly so privilege diff filtering cannot
	// conceal a grant that replay accidentally restores.
	const aclQuery = `
		SELECT string_agg(kind || ':' || name || ':' || acl::text, E'\n' ORDER BY kind, name, acl::text)
		FROM (
			SELECT 'routine' AS kind, proname AS name, unnest(proacl) AS acl
			FROM pg_proc WHERE pronamespace = 'public'::regnamespace
			UNION ALL
			SELECT 'relation', relname, unnest(relacl)
			FROM pg_class WHERE relnamespace = 'public'::regnamespace
		) AS privileges`
	var originalACL string
	require.NoError(t, conn.QueryRowContext(ctx, aclQuery).Scan(&originalACL))

	for _, multiFile := range []bool{false, true} {
		for _, noComments := range []bool{false, true} {
			t.Run(fmt.Sprintf("multi=%v/noComments=%v", multiFile, noComments), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "schema.sql")
				config := &DumpConfig{
					Host: host, Port: port, DB: dbname, User: user, Password: password,
					Schema: "public", SSLMode: "disable", File: path,
					MultiFile: multiFile, NoComments: noComments,
				}
				output, err := ExecuteDump(config)
				require.NoError(t, err)
				if !multiFile {
					require.NoError(t, os.WriteFile(path, []byte(output), 0600))
					if !noComments {
						expected, err := os.ReadFile("../../testdata/dump/issue_728_default_privilege_order/pgschema.sql")
						require.NoError(t, err)
						compareSchemaOutputs(t, output, string(expected), "issue_728_default_privilege_order")
					}
				}

				// Exercise the external plan database flow from the issue against
				// the source before replacing any of its objects.
				planConfig := &plan.PlanConfig{
					Host: host, Port: port, DB: dbname, User: user, Password: password,
					Schema: "public", SSLMode: "disable", File: path,
					PlanDBHost: host, PlanDBPort: port, PlanDBDatabase: dbname,
					PlanDBUser: user, PlanDBPassword: password, PlanDBSSLMode: "disable",
				}
				provider, err := plan.CreateDesiredStateProvider(planConfig)
				require.NoError(t, err)
				defer provider.Stop()
				migration, err := plan.GeneratePlan(planConfig, provider)
				require.NoError(t, err)
				require.Empty(t, migration.Groups, "planning against the original source must produce no changes")

				sqlText, err := include.NewProcessor(filepath.Dir(path)).ProcessFile(path)
				require.NoError(t, err)
				_, err = conn.ExecContext(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;")
				require.NoError(t, err)
				_, err = conn.ExecContext(ctx, sqlText)
				require.NoError(t, err)
				var restoredACL string
				require.NoError(t, conn.QueryRowContext(ctx, aclQuery).Scan(&restoredACL))
				require.Equal(t, originalACL, restoredACL)
			})
		}
	}
}
