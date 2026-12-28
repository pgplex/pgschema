package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/apply"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// TestDatabaseOwner covers [database] owner: the database the run targets ends
// up owned by the configured role and no other database does, the public schema
// that follows its owner is taken into account, and the next plan is empty.
func TestDatabaseOwner(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	t.Chdir(t.TempDir())
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)
	conn, host, port, _, user, password := target.CreateDatabase(t)
	exec := func(statement string) {
		t.Helper()
		_, err := conn.Exec(statement)
		require.NoError(t, err)
	}
	ownerOf := func(database string) string {
		t.Helper()
		var owner string
		require.NoError(t, conn.QueryRow("SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", database).Scan(&owner))
		return owner
	}
	planOn := func(database, planUser, planPassword string) *plan.Plan {
		t.Helper()
		p, err := generatePlan(host, port, database, planUser, planPassword, "public", "schema.sql", sharedEmbeddedPG)
		require.NoError(t, err)
		return p
	}
	applyOn := func(database string, p *plan.Plan, applyUser, applyPassword string) error {
		return apply.ApplyMigration(&apply.ApplyConfig{
			TargetConnection: &util.ConnectionConfig{Host: host, Port: port, Database: database, User: applyUser, Password: applyPassword},
			Schema:           "public", Plan: p, AutoApprove: true, Quiet: true,
		}, nil)
	}
	sqlOf := func(p *plan.Plan) string { return strings.TrimSpace(p.ToSQL(plan.SQLFormatRaw)) }
	configure := func(content string) {
		t.Helper()
		require.NoError(t, os.WriteFile("pgschema.toml", []byte(content), 0600))
	}

	// Two databases with nothing to tell them apart but the name, one of
	// which needs quotes.
	const first, second = "Dbo-first", "dbo_second"
	exec(`CREATE DATABASE "` + first + `"`)
	exec("CREATE DATABASE " + second)
	require.NoError(t, os.WriteFile("schema.sql", nil, 0600))

	// The owner must exist, or be created by the same plan.
	configure("[database]\nowner = \"dbo_owner\"\n")
	_, err := generatePlan(host, port, first, user, password, "public", "schema.sql", sharedEmbeddedPG)
	require.ErrorContains(t, err, "role dbo_owner is the [database] owner in pgschema.toml but does not exist")

	// public belongs to pg_database_owner, so with one owner for both levels
	// it follows the database and needs no step of its own.
	configure("[cluster.roles.dbo_owner]\n[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_owner\"\n")
	p := planOn(first, user, password)
	require.Equal(t, "CREATE ROLE dbo_owner;\n\nALTER DATABASE \"Dbo-first\" OWNER TO dbo_owner;", sqlOf(p))
	planJSON, err := p.ToJSON()
	require.NoError(t, err)
	loaded, err := plan.FromJSON([]byte(planJSON))
	require.NoError(t, err)
	for _, summary := range []string{p.HumanColored(false), loaded.HumanColored(false)} {
		require.Contains(t, summary, "databases: 1 to modify\n")
		require.Contains(t, summary, "Databases:\n  ~ Dbo-first\n")
	}
	require.NoError(t, applyOn(first, loaded, user, password))
	require.Equal(t, "dbo_owner", ownerOf(first))
	require.Equal(t, user, ownerOf(second))
	require.Empty(t, sqlOf(planOn(first, user, password)))

	// A plan saved for one database is refused on another with the same
	// schema and owner: its ALTER DATABASE would change the first.
	exec("CREATE ROLE dbo_other")
	exec(`ALTER DATABASE "` + first + `" OWNER TO ` + user)
	saved := planOn(first, user, password)
	require.ErrorContains(t, applyOn(second, saved, user, password), "schema fingerprint mismatch")
	require.Equal(t, user, ownerOf(first))

	// So is one whose database changed hands since.
	exec(`ALTER DATABASE "` + first + `" OWNER TO dbo_other`)
	require.ErrorContains(t, applyOn(first, saved, user, password), "schema fingerprint mismatch")

	// Different owners: public would follow the database to the wrong one. The
	// database's old owner can be retired by the same plan.
	exec("CREATE ROLE dbo_schema")
	configure("[cluster.roles.dbo_other]\nstate = \"absent\"\n[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_schema\"\n")
	p = planOn(first, user, password)
	require.Equal(t, "ALTER DATABASE \"Dbo-first\" OWNER TO dbo_owner;\n\nALTER SCHEMA public OWNER TO dbo_schema;\n\nDROP ROLE dbo_other;", sqlOf(p))
	require.NoError(t, applyOn(first, p, user, password))
	require.Empty(t, sqlOf(planOn(first, user, password)))

	// The schema owner owns the database now and public with it, but not once
	// the database has gone to another role.
	exec("ALTER DATABASE " + second + " OWNER TO dbo_schema")
	configure("[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_schema\"\n")
	p = planOn(second, user, password)
	require.Equal(t, "ALTER DATABASE dbo_second OWNER TO dbo_owner;\n\nALTER SCHEMA public OWNER TO dbo_schema;", sqlOf(p))
	require.NoError(t, applyOn(second, p, user, password))
	require.Empty(t, sqlOf(planOn(second, user, password)))

	// Without the key the owner is not managed, and stays.
	configure("[schema]\nowner = \"dbo_schema\"\n")
	require.Empty(t, sqlOf(planOn(second, user, password)))
	require.Equal(t, "dbo_owner", ownerOf(second))

	// A role that is not a superuser: it owns the database, has CREATEDB and
	// is a member of both owners. It goes on to create objects in public.
	exec("CREATE ROLE dbo_deploy LOGIN CREATEDB PASSWORD 'dbo_deploy_pw'")
	exec("GRANT dbo_owner, dbo_schema TO dbo_deploy")
	exec("CREATE DATABASE dbo_third OWNER dbo_deploy")
	configure("[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_schema\"\n")
	require.NoError(t, os.WriteFile("schema.sql", []byte("CREATE TABLE item (id integer PRIMARY KEY);\n"), 0600))
	p = planOn("dbo_third", "dbo_deploy", "dbo_deploy_pw")
	require.NoError(t, applyOn("dbo_third", p, "dbo_deploy", "dbo_deploy_pw"), "plan:\n%s", sqlOf(p))
	require.Equal(t, "dbo_owner", ownerOf("dbo_third"))
	require.Empty(t, sqlOf(planOn("dbo_third", "dbo_deploy", "dbo_deploy_pw")))
}
