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

// These authority tests build steps directly. Declare their matching
// scope so the saved-plan checks can proceed to the PostgreSQL checks.
func declaredRoles(steps []plan.Step) *ir.ClusterConfig {
	roles := make(map[string]ir.RoleConfig)
	for _, step := range steps {
		if step.Type != "role" && step.Type != "role.membership" {
			continue
		}
		names := diff.SplitPath(step.Path)
		role := roles[names[0]]
		if step.Type == "role.membership" && step.Operation != "drop" {
			role.Members = append(role.Members, ir.MembershipConfig{Role: names[1]})
		}
		roles[names[0]] = role
	}
	return &ir.ClusterConfig{Roles: roles}
}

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
		return &util.Config{
			Database: &util.DatabaseConfig{DefaultPrivileges: creators},
			Cluster: &ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
				"new_team": {Members: []ir.MembershipConfig{{Role: "deploy"}}},
				"gateway":  {Members: []ir.MembershipConfig{{Role: "manager"}}},
				"team":     {Members: []ir.MembershipConfig{{Role: "manager", Admin: new(false)}}},
			}},
		}
	}
	check := func(name, user, want string, steps ...plan.Step) {
		t.Run(name, func(t *testing.T) {
			target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: user, Password: "pw"}
			p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: steps}}}
			cfg := project("new_team", "staff", "team")
			cfg.Cluster = declaredRoles(steps)
			for i, member := range cfg.Cluster.Roles["team"].Members {
				if member.Role == "manager" {
					cfg.Cluster.Roles["team"].Members[i].Admin = new(false)
				}
			}
			refusal := checkRolePermissions(p, target, cfg)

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
		require.ErrorContains(t, checkRolePermissions(p, target, project()), "outside the configured")
		require.ErrorContains(t, checkRolePermissions(p, target, project("new_team")), "require role new_team")
	})
	const denied = "cannot change database default privileges for "
	check("grant before defaults", "deploy", "", create, grant("new_team", "deploy"), defaults("new_team"))
	check("grant after defaults", "deploy", denied+"new_team", create, defaults("new_team"), grant("new_team", "deploy"))
	check("create without CREATEROLE", "manager", "CREATEROLE", create)
	check("grant without CREATEROLE", "manager", "", grant("team", "reader"))
	check("create then grant", "deploy", "", create, grant("new_team", "reader"))
	check("quoted attribute name", "deploy", "", role("create", `a." WITH SUPERUSER`, `CREATE ROLE "a."" WITH SUPERUSER" WITH LOGIN;`))
	check("create superuser", "privileged", "SUPERUSER", role("create", "elevated", "CREATE ROLE elevated WITH SUPERUSER;"))
	check("alter superuser", "deploy", "SUPERUSER", role("alter", "root_role", "ALTER ROLE root_role WITH LOGIN;"))
	check("grant superuser", "deploy", "SUPERUSER", grant("root_role", "reader"))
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
	check("grant without admin", "deploy", admin, grant("staff", "reader"))
	check("remove CREATEDB", "deploy", createdb, role("alter", "team", "ALTER ROLE team WITH NOCREATEDB;"))
	check("create with CREATEDB", "deploy", createdb, role("create", "writer", "CREATE ROLE writer WITH CREATEDB;"))
	check("create with REPLICATION", "deploy", replication, role("create", "writer", "CREATE ROLE writer WITH REPLICATION;"))
	check("create with BYPASSRLS", "deploy", bypass, role("create", "writer", "CREATE ROLE writer WITH BYPASSRLS;"))
	check("create with own attributes", "privileged", elevated, role("create", "writer", "CREATE ROLE writer WITH CREATEDB REPLICATION BYPASSRLS;"))
	demote := plan.Step{Type: "role.membership", Operation: "alter", Path: "team.manager", SQL: "REVOKE ADMIN OPTION FOR team FROM manager;"}
	if version >= 16 {
		demote.SQL = "GRANT team TO manager WITH ADMIN FALSE GRANTED BY " + ir.QuoteIdentifier(db.User) + ";"
	}
	t.Run("saved demotion conflicts with admin = true", func(t *testing.T) {
		target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: db.User, Password: db.Password}
		p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{demote}}}}
		require.NoError(t, checkRolePermissions(p, target, project()))
		cfg := project()
		// An entry without the option also means no ADMIN.
		cfg.Cluster.Roles["team"].Members[0].Admin = nil
		require.NoError(t, checkRolePermissions(p, target, cfg))
		cfg.Cluster.Roles["team"].Members[0].Admin = new(true)
		require.ErrorContains(t, checkRolePermissions(p, target, cfg), "lists with admin = true")
		cfg.Cluster = nil
		require.ErrorContains(t, checkRolePermissions(p, target, cfg), "outside the configured")
	})
	if version < 16 {
		check("demotion retains membership", "manager", "", demote, defaults("team"))
		check("demotion removes grant authority", "manager", "ADMIN OPTION", demote, grant("team", "reader"))
		return
	}

	t.Run("cannot disable creator ADMIN", func(t *testing.T) {
		target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: "deploy", Password: "pw"}
		add := grant("new_team", "deploy")
		add.SQL = "GRANT new_team TO deploy WITH ADMIN FALSE;"
		p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{create, add}}}}
		require.ErrorContains(t, checkRolePermissions(p, target, project()), "ADMIN FALSE conflicts")
	})
	check("cannot alter bootstrap grant", "deploy", "privileges of grantor", demote)

	// ALTER ROLE can follow a non-inheriting path to an administrator.
	// Granting membership requires actually inheriting its privileges.
	db.Exec(t, `
CREATE ROLE gateway;
GRANT staff TO gateway WITH ADMIN OPTION;
GRANT gateway TO deploy WITH INHERIT FALSE, SET TRUE;
GRANT gateway TO manager WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;`)
	check("indirect admin for alter", "deploy", "", role("alter", "staff", "ALTER ROLE staff WITH LOGIN;"))
	check("non-inherited admin for grant", "deploy", "ADMIN OPTION", grant("staff", "reader"))
	check("earlier grant enables admin", "manager", "", grant("gateway", "manager"), grant("staff", "reader"))

	db.Exec(t, "GRANT gateway TO manager GRANTED BY manager;")
	disable := plan.Step{Type: "role.membership", Operation: "alter", Path: "gateway.manager", SQL: "GRANT gateway TO manager WITH INHERIT FALSE GRANTED BY manager;"}
	check("disable inheritance after defaults", "manager", "", defaults("staff"), disable)
	check("disable inheritance before defaults", "manager", denied+"staff", disable, defaults("staff"))
	check("disabling inheritance retains separate admin grant", "manager", "", disable, grant("gateway", "reader"))
	t.Run("protected creator grant", func(t *testing.T) {
		target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: db.User, Password: db.Password}
		alter := disable
		alter.SQL = "GRANT gateway TO manager WITH SET TRUE GRANTED BY " + ir.QuoteIdentifier(db.User) + ";"
		p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{alter}}}}
		require.ErrorContains(t, checkRolePermissions(p, target, project()), "protected administrator grant")
	})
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
	change := plan.Step{Type: "role.membership", Operation: "alter", Path: "team.reader",
		SQL: `grant team to reader with ADMIN TRUE, SET FALSE granted by "other. GRANTED BY admin";`}
	check("alter as another grantor", "deploy", `privileges of grantor "other. GRANTED BY admin"`, change)
	db.Exec(t, `GRANT "other. GRANTED BY admin" TO deploy;`)
	check("inherited grantor", "deploy", "", revoke, other)
	check("alter as inherited grantor", "deploy", "", change)
	db.Exec(t, `GRANT team TO "other. GRANTED BY admin" WITH ADMIN FALSE;`)
	check("revoke after grantor loses admin", "deploy", "", revoke, other)
	check("cannot alter after grantor loses admin", "deploy", "ADMIN OPTION", change)
	t.Run("implicit grantor cannot be demoted with a new dependent grant", func(t *testing.T) {
		db.Exec(t, `CREATE ROLE devteam;
GRANT devteam TO manager WITH ADMIN TRUE;
GRANT devteam TO deploy WITH ADMIN TRUE GRANTED BY manager;
GRANT manager TO deploy;`)
		target := &util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: "deploy", Password: "pw"}
		cfg := project()
		cfg.Cluster.Roles["devteam"] = ir.RoleConfig{Members: []ir.MembershipConfig{{Role: "deploy", Admin: new(false)}, {Role: "reader"}}}
		reduce := plan.Step{Type: "role.membership", Operation: "alter", Path: "devteam.deploy", SQL: "GRANT devteam TO deploy WITH ADMIN FALSE GRANTED BY manager;"}
		p := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{reduce}}}}
		require.NoError(t, checkRolePermissions(p, target, cfg))
		p.Groups[0].Steps = []plan.Step{grant("devteam", "reader"), reduce}
		require.ErrorContains(t, checkRolePermissions(p, target, cfg), "depends on this administrator")
	})

	db.Exec(t, "ALTER ROLE deploy SET createrole_self_grant = 'set'")
	check("creator SET alone", "deploy", denied+"new_team", create, defaults("new_team"))
	check("repeating creator SET grant", "deploy", denied+"new_team", create, grant("new_team", "deploy"), defaults("new_team"))
	db.Exec(t, "ALTER ROLE deploy SET createrole_self_grant = 'inherit'")
	check("creator INHERIT", "deploy", "", create, defaults("new_team"))
}
