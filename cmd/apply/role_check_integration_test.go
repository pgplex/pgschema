package apply

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// Compare preflight with PostgreSQL's own decision for the same login and
// sequence of statements. Only the test actually issues the DDL.
func TestRoleAuthority(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, `
CREATE ROLE deploy LOGIN CREATEROLE PASSWORD 'pw';
CREATE ROLE manager LOGIN PASSWORD 'pw';
CREATE ROLE privileged LOGIN CREATEROLE CREATEDB REPLICATION BYPASSRLS PASSWORD 'pw';
CREATE ROLE team CREATEDB;
CREATE ROLE staff;
CREATE ROLE root_role SUPERUSER;
CREATE ROLE reader;
GRANT team TO manager, deploy WITH ADMIN OPTION;`)

	project := func(creators ...string) *util.Config {
		return &util.Config{Database: &util.DatabaseConfig{DefaultPrivileges: creators}}
	}
	check := func(name, user, want string, steps ...plan.Step) {
		t.Run(name, func(t *testing.T) {
			target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: user, Password: "pw"}
			p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: steps}}}
			refusal := checkRolePermissions(p, target, "public", project("new_team", "staff"))

			conn, err := util.Connect(target)
			require.NoError(t, err)
			defer conn.Close()
			tx, err := conn.Begin()
			require.NoError(t, err)
			defer tx.Rollback()
			for _, step := range steps {
				if _, err = tx.Exec(step.SQL); err != nil {
					break
				}
			}
			if want == "" {
				require.NoError(t, err)
				require.NoError(t, refusal)
			} else {
				// Older minor releases report a missing inheritable admin
				// as "no possible grantors" when choosing a grantor.
				if want == "ADMIN OPTION" && err != nil && strings.Contains(err.Error(), "no possible grantors") {
					require.ErrorContains(t, err, "SQLSTATE XX000")
				} else {
					require.ErrorContains(t, err, "SQLSTATE 42501")
				}
				require.ErrorContains(t, refusal, want)
			}
		})
	}
	role := func(op, name, sql string) plan.Step {
		return plan.Step{Type: "role", Operation: op, Path: diff.Path(name), SQL: sql}
	}
	grant := func(name, member string) plan.Step {
		return plan.Step{Type: "role.membership", Operation: "create", Path: diff.Path(name, member),
			SQL: "GRANT " + ir.QuoteIdentifier(name) + " TO " + ir.QuoteIdentifier(member) + ";"}
	}
	defaults := func(creator string) plan.Step {
		return plan.Step{Type: "global_default_privilege", Operation: "drop", Path: diff.Path(creator, "FUNCTIONS", "PUBLIC", "EXECUTE"),
			SQL: "ALTER DEFAULT PRIVILEGES FOR ROLE " + ir.QuoteIdentifier(creator) + " REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;"}
	}
	create := role("create", "new_team", "CREATE ROLE new_team;")
	t.Run("superuser still checks scope and creation order", func(t *testing.T) {
		target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: db.User, Password: db.Password}
		p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{defaults("new_team"), create}}}}
		require.ErrorContains(t, checkRolePermissions(p, target, "public", project()), "outside the configured")
		require.ErrorContains(t, checkRolePermissions(p, target, "public", project("new_team")), "require role new_team")
	})
	const denied = "cannot change database default privileges for "
	check("grant before defaults", "deploy", "", create, grant("new_team", "deploy"), defaults("new_team"))
	check("grant after defaults", "deploy", denied+"new_team", create, defaults("new_team"), grant("new_team", "deploy"))
	check("create without CREATEROLE", "manager", "CREATEROLE", create)
	check("grant without CREATEROLE", "manager", "", grant("team", "reader"))
	check("create then grant", "deploy", "", create, grant("new_team", "reader"))
	check("quoted attribute name", "deploy", "", role("create", `a." WITH SUPERUSER`, `CREATE ROLE "a."" WITH SUPERUSER" WITH LOGIN;`))
	check("create superuser", "privileged", "SUPERUSER", role("create", "elevated", "CREATE ROLE elevated WITH SUPERUSER;"))
	check("drop superuser", "deploy", "SUPERUSER", role("drop", "root_role", "DROP ROLE root_role;"))
	check("grant superuser", "deploy", "SUPERUSER", grant("root_role", "reader"))
	check("drop as administrator", "deploy", "", role("drop", "team", "DROP ROLE team;"))
	check("alter as administrator", "deploy", "", role("alter", "team", "ALTER ROLE team WITH LOGIN;"))

	check("reformatted saved alter", "deploy", "", role("alter", "team", "alter /* SUPERUSER */ role TEAM with login;"))
	check("reformatted elevated attribute", "deploy", "SUPERUSER", role("create", "elevated", "create role elevated with SuperUser;"))

	var admin, createdb, replication, bypass, elevated string
	if version >= 16 {
		admin, createdb, replication, bypass = "ADMIN OPTION", "CREATEDB", "REPLICATION", "BYPASSRLS"
	} else {
		replication, bypass, elevated = "SUPERUSER", "SUPERUSER", "SUPERUSER"
	}
	check("alter without admin", "deploy", admin, role("alter", "staff", "ALTER ROLE staff WITH LOGIN;"))
	check("drop without admin", "deploy", admin, role("drop", "staff", "DROP ROLE staff;"))
	check("grant without admin", "deploy", admin, grant("staff", "reader"))
	check("remove CREATEDB", "deploy", createdb, role("alter", "team", "ALTER ROLE team WITH NOCREATEDB;"))
	check("create with CREATEDB", "deploy", createdb, role("create", "writer", "CREATE ROLE writer WITH CREATEDB;"))
	check("create with REPLICATION", "deploy", replication, role("create", "writer", "CREATE ROLE writer WITH REPLICATION;"))
	check("create with BYPASSRLS", "deploy", bypass, role("create", "writer", "CREATE ROLE writer WITH BYPASSRLS;"))
	check("create with own attributes", "privileged", elevated, role("create", "writer", "CREATE ROLE writer WITH CREATEDB REPLICATION BYPASSRLS;"))
	if version < 16 {
		return
	}

	// ALTER and DROP can follow a non-inheriting path to an administrator.
	// Granting membership requires actually inheriting its privileges.
	db.Exec(t, `
CREATE ROLE gateway;
GRANT staff TO gateway WITH ADMIN OPTION;
GRANT gateway TO deploy WITH INHERIT FALSE, SET TRUE;
GRANT gateway TO manager WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;`)
	check("indirect admin for alter", "deploy", "", role("alter", "staff", "ALTER ROLE staff WITH LOGIN;"))
	check("indirect admin for drop", "deploy", "", role("drop", "staff", "DROP ROLE staff;"))
	check("non-inherited admin for grant", "deploy", "ADMIN OPTION", grant("staff", "reader"))
	check("earlier grant enables admin", "manager", "", grant("gateway", "manager"), grant("staff", "reader"))

	db.Exec(t, "GRANT gateway TO manager GRANTED BY manager;")
	removeAccess := plan.Step{Type: "role.membership", Operation: "drop", Path: "gateway.manager", SQL: "REVOKE gateway FROM manager GRANTED BY manager;"}
	check("inherit defaults through gateway", "manager", "", defaults("staff"), removeAccess)
	check("revoke before defaults", "manager", denied+"staff", removeAccess, defaults("staff"))
	check("earlier revoke removes admin access", "manager", "ADMIN OPTION", removeAccess, grant("staff", "reader"))

	db.Exec(t, `
CREATE ROLE "other. GRANTED BY admin";
GRANT team TO "other. GRANTED BY admin" WITH ADMIN OPTION;
GRANT team TO reader GRANTED BY "other. GRANTED BY admin";
GRANT team TO reader GRANTED BY deploy;`)
	revoke := plan.Step{Type: "role.membership", Operation: "drop", Path: "team.reader", SQL: "REVOKE team FROM reader GRANTED BY deploy;"}
	other := revoke
	other.Continuation = true
	other.SQL = `revoke team from reader granted by "other. GRANTED BY admin";`
	check("own grant", "deploy", "", revoke)
	check("second grantor", "deploy", `privileges of grantor "other. GRANTED BY admin"`, revoke, other)
	db.Exec(t, `GRANT "other. GRANTED BY admin" TO deploy;`)
	check("inherited grantor", "deploy", "", revoke, other)

	db.Exec(t, "ALTER ROLE deploy SET createrole_self_grant = 'set'")
	check("creator SET alone", "deploy", denied+"new_team", create, defaults("new_team"))
	check("repeating creator SET grant", "deploy", denied+"new_team", create, grant("new_team", "deploy"), defaults("new_team"))
	db.Exec(t, "ALTER ROLE deploy SET createrole_self_grant = 'inherit'")
	check("creator INHERIT", "deploy", "", create, defaults("new_team"))
}
