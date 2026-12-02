package dump

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/testutil"
)

func TestDumpCommand_Issue728DefaultPrivilegeRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	const setup = `
CREATE ROLE anon NOLOGIN;
CREATE ROLE authenticated NOLOGIN;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO anon;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO anon;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE ON SEQUENCES TO anon;
CREATE FUNCTION is_root_user() RETURNS boolean LANGUAGE sql STABLE AS $$ SELECT false $$;
REVOKE EXECUTE ON FUNCTION is_root_user() FROM PUBLIC, anon;
GRANT EXECUTE ON FUNCTION is_root_user() TO authenticated;
CREATE FUNCTION visible_to_anon() RETURNS boolean LANGUAGE sql AS $$ SELECT true $$;
CREATE TABLE accounts (id integer);
REVOKE SELECT ON TABLE accounts FROM anon;
CREATE SEQUENCE account_ids;
REVOKE USAGE ON SEQUENCE account_ids FROM anon;
`
	if _, err := conn.ExecContext(context.Background(), setup); err != nil {
		t.Fatalf("Failed to set up schema: %v", err)
	}

	for _, multiFile := range []bool{false, true} {
		name := "single-file"
		if multiFile {
			name = "multi-file"
		}
		t.Run(name, func(t *testing.T) {
			mainPath := filepath.Join(t.TempDir(), "main.sql")
			output, err := ExecuteDump(&DumpConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password,
				Schema: "public", MultiFile: multiFile, File: mainPath, NoComments: !multiFile,
			})
			if err != nil {
				t.Fatalf("Dump command failed: %v", err)
			}
			if !multiFile {
				if err := os.WriteFile(mainPath, []byte(output), 0600); err != nil {
					t.Fatal(err)
				}
			}

			config := &plan.PlanConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password,
				Schema: "public", File: mainPath,
				PlanDBHost: host, PlanDBPort: port, PlanDBDatabase: dbname,
				PlanDBUser: user, PlanDBPassword: password,
			}
			provider, err := plan.CreateDesiredStateProvider(config)
			if err != nil {
				t.Fatalf("Failed to create desired state provider: %v", err)
			}
			defer provider.Stop()
			migrationPlan, err := plan.GeneratePlan(config, provider)
			if err != nil {
				t.Fatalf("Failed to plan dumped schema: %v", err)
			}
			if len(migrationPlan.Groups) != 0 {
				t.Errorf("Planning the database's own dump must produce no changes: %+v", migrationPlan.Groups)
			}
		})
	}
}
