package apply

import (
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The statements of a plan leave the objects of the target schema unqualified,
// and plan and the fingerprint check read the target schema by name. Apply has
// to run the statements where they were read: a search_path set for the role
// or the database, with another schema ahead of the target, must not send them
// there.
func TestApplyCommand_IgnoresDefaultSearchPath(t *testing.T) {
	for _, tt := range []struct {
		name   string
		role   bool // the default is set for the role, not for the database
		target string
	}{
		{name: "role default, target public", role: true, target: "public"},
		{name: "database default, target public", target: "public"},
		{name: "role default, target another schema", role: true, target: "app"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sharedTarget.NewDatabase(t)
			db.Exec(t, `
				CREATE SCHEMA audit;
				CREATE SCHEMA app;
				CREATE TABLE audit.users (id integer PRIMARY KEY);
				CREATE TABLE `+tt.target+`.users (id integer PRIMARY KEY, name text);
			`)
			if tt.role {
				// A role's default outlives the database, so it gets one of its own.
				db.Exec(t, `
					CREATE ROLE search_path_role LOGIN SUPERUSER PASSWORD 'pw';
					ALTER ROLE search_path_role SET search_path = audit, public;
				`)
				db.User, db.Password = "search_path_role", "pw"
			} else {
				db.Exec(t, "ALTER DATABASE "+ir.QuoteIdentifier(db.Name)+" SET search_path = audit, public")
			}

			// A new connection, to show that the default is in force.
			conn := db.Connect(t)
			var path string
			require.NoError(t, conn.QueryRow("SHOW search_path").Scan(&path))
			require.Equal(t, "audit, public", path, "the default search_path is not in force")

			file := writeSchemaFile(t, `
				CREATE TABLE users (id integer PRIMARY KEY, name text, email text);
				CREATE TABLE orders (id integer PRIMARY KEY, user_id integer REFERENCES users (id));
			`)
			config := configFor(db, tt.target)
			config.Plan = planFile(t, db, tt.target, file)
			require.NoError(t, ApplyMigration(config, nil))

			assert.Equal(t, []string{"id", "name", "email"}, db.Columns(t, tt.target, "users"))
			assert.Equal(t, []string{"id", "user_id"}, db.Columns(t, tt.target, "orders"))
			assert.Equal(t, []string{"id"}, db.Columns(t, "audit", "users"))
			assert.Empty(t, db.Columns(t, "audit", "orders"))

			// The foreign key of orders references the users of the target.
			// Qualified, since audit.users is ahead of it on this session's path.
			var referenced string
			require.NoError(t, conn.QueryRow(`
				SELECT confrelid::regclass::text FROM pg_constraint
				WHERE contype = 'f' AND conrelid = to_regclass($1)`, tt.target+".orders").Scan(&referenced))
			assert.Equal(t, tt.target+".users", referenced)

			again := planFile(t, db, tt.target, file)
			assert.False(t, again.HasAnyChanges(), "a second plan still has changes:\n%s", again.HumanColored(false))
		})
	}
}

// A backslash in a literal of the migration is a backslash in the database,
// and the plan after the apply is empty, also when the target database has
// standard_conforming_strings off and quote_all_identifiers on. Under the
// first, the literal 'a\b' would otherwise be read as an escape.
func TestApplyCommand_SessionSettingsOfTheTarget(t *testing.T) {
	const schemaSQL = `
CREATE TABLE color (
    id serial PRIMARY KEY,
    name varchar(10) NOT NULL DEFAULT 'a\b',
    path text CHECK (path <> 'c:\tmp')
);
COMMENT ON TABLE color IS 'back\slash';
CREATE FUNCTION add_one(n integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT AS $$ SELECT n + 1 $$;
`
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "ALTER DATABASE "+ir.QuoteIdentifier(db.Name)+" SET quote_all_identifiers = on")
	// PostgreSQL 19 no longer turns this one off.
	if _, err := db.Conn.Exec("ALTER DATABASE " + ir.QuoteIdentifier(db.Name) + " SET standard_conforming_strings = off"); err != nil {
		t.Logf("the server does not accept standard_conforming_strings = off: %v", err)
	}

	file := writeSchemaFile(t, schemaSQL)
	config := configFor(db, "public")
	config.File = file
	require.NoError(t, ApplyMigration(config, sharedEmbeddedPG))

	var comment, name string
	require.NoError(t, db.Conn.QueryRow(`SELECT obj_description('public.color'::regclass)`).Scan(&comment))
	require.Equal(t, `back\slash`, comment)
	require.NoError(t, db.Conn.QueryRow(`INSERT INTO color DEFAULT VALUES RETURNING name`).Scan(&name))
	require.Equal(t, `a\b`, name)
	require.Empty(t, planFile(t, db, "public", file).ToSQL(plan.SQLFormatRaw))
}
