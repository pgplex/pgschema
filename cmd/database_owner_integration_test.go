package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

// TestDatabaseOwner covers [database] owner: the database the run targets ends
// up owned by the configured role and no other database does, the public schema
// that follows its owner is taken into account, and the next plan is empty.
func TestDatabaseOwner(t *testing.T) {
	db := newTargetDB(t)
	exec := func(statement string) { t.Helper(); db.Exec(t, statement) }
	ownerOf := func(database string) string {
		t.Helper()
		var owner string
		require.NoError(t, db.Conn.QueryRow("SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", database).Scan(&owner))
		return owner
	}
	planSQL := func(p *plan.Plan) string { return strings.TrimSpace(sqlOf(p)) }
	configure := func(content string) { t.Helper(); writeFile(t, "pgschema.toml", content) }

	// Two databases with nothing to tell them apart but the name, one of
	// which needs quotes.
	const firstName, secondName = "Dbo-first", "dbo_second"
	exec(`CREATE DATABASE "` + firstName + `"`)
	exec("CREATE DATABASE " + secondName)
	first, second := db.named(firstName), db.named(secondName)
	writeFile(t, "schema.sql", "")

	// The owner must exist, or be created by the same plan.
	configure("[database]\nowner = \"dbo_owner\"\n")
	_, err := first.tryPlan("public")
	require.ErrorContains(t, err, "role dbo_owner is the [database] owner in pgschema.toml but does not exist on the target database; create it on the target first, or add a [cluster.roles] section for it in pgschema.toml")

	// public belongs to pg_database_owner, so with one owner for both levels
	// it follows the database and needs no step of its own.
	configure("[cluster.roles.dbo_owner]\n[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_owner\"\n")
	p := first.plan(t, "public")
	require.Equal(t, "CREATE ROLE dbo_owner;\n\nALTER DATABASE \"Dbo-first\" OWNER TO dbo_owner;", planSQL(p))
	loaded := reload(t, p)
	for _, summary := range []string{p.HumanColored(false), loaded.HumanColored(false)} {
		require.Contains(t, summary, "databases: 1 to modify\n")
		require.Contains(t, summary, "Databases:\n  ~ Dbo-first (OWNER TO dbo_owner)\n")
	}
	first.apply(t, "public", loaded)
	require.Equal(t, "dbo_owner", ownerOf(firstName))
	require.Equal(t, db.User, ownerOf(secondName))
	require.Empty(t, planSQL(first.plan(t, "public")))

	// A plan saved for one database is refused on another with the same
	// schema and owner: its ALTER DATABASE would change the first.
	exec("CREATE ROLE dbo_other")
	exec(`ALTER DATABASE "` + firstName + `" OWNER TO ` + db.User)
	saved := first.plan(t, "public")
	require.ErrorContains(t, second.tryApply("public", saved), "schema fingerprint mismatch")
	require.Equal(t, db.User, ownerOf(firstName))

	// So is one whose database changed hands since.
	exec(`ALTER DATABASE "` + firstName + `" OWNER TO dbo_other`)
	require.ErrorContains(t, first.tryApply("public", saved), "schema fingerprint mismatch")

	// With different owners, public needs its own transfer. The previous
	// database owner remains on the cluster.
	exec("CREATE ROLE dbo_schema")
	configure("[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_schema\"\n")
	p = first.plan(t, "public")
	require.Equal(t, "ALTER DATABASE \"Dbo-first\" OWNER TO dbo_owner;\n\nALTER SCHEMA public OWNER TO dbo_schema;", planSQL(p))
	first.apply(t, "public", p)
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'dbo_other'"))
	require.Empty(t, planSQL(first.plan(t, "public")))

	// The schema owner owns the database now and public with it, but not once
	// the database has gone to another role.
	exec("ALTER DATABASE " + secondName + " OWNER TO dbo_schema")
	configure("[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_schema\"\n")
	p = second.plan(t, "public")
	require.Equal(t, "ALTER DATABASE dbo_second OWNER TO dbo_owner;\n\nALTER SCHEMA public OWNER TO dbo_schema;", planSQL(p))
	second.apply(t, "public", p)
	require.Empty(t, planSQL(second.plan(t, "public")))

	// Without the key the owner is not managed, and stays.
	configure("[schema]\nowner = \"dbo_schema\"\n")
	require.Empty(t, planSQL(second.plan(t, "public")))
	require.Equal(t, "dbo_owner", ownerOf(secondName))

	// A role that is not a superuser: it owns the database, has CREATEDB and
	// is a member of both owners. It goes on to create objects in public.
	exec("CREATE ROLE dbo_deploy LOGIN CREATEDB PASSWORD 'dbo_deploy_pw'")
	exec("GRANT dbo_owner, dbo_schema TO dbo_deploy")
	exec("CREATE DATABASE dbo_third OWNER dbo_deploy")
	configure("[database]\nowner = \"dbo_owner\"\n[schema]\nowner = \"dbo_schema\"\n")
	writeFile(t, "schema.sql", "CREATE TABLE item (id integer PRIMARY KEY);\n")
	third := db.named("dbo_third").as("dbo_deploy", "dbo_deploy_pw")
	third.apply(t, "public", third.plan(t, "public"))
	require.Equal(t, "dbo_owner", ownerOf("dbo_third"))
	var tableOwner string
	require.NoError(t, third.Connect(t).QueryRow("SELECT tableowner FROM pg_tables WHERE schemaname='public' AND tablename='item'").Scan(&tableOwner))
	require.Equal(t, "dbo_deploy", tableOwner)
	third.requireNoChanges(t, "public")
}
