package apply

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// TestRefuseForbiddenOwnerChange runs each plan twice as the same limited role:
// through the check, and for real in a transaction that is rolled back. The
// check has to refuse what PostgreSQL refuses and nothing else.
//
// In the SQL, U is the applying role, O the new owner and X another role. The
// schema app belongs to O, which may therefore receive objects in it.
func TestRefuseForbiddenOwnerChange(t *testing.T) {
	alter := func(kind, path, sql string) plan.Step {
		return plan.Step{Type: kind + ".owner", Operation: "alter", Path: path, SQL: sql}
	}
	create := func(kind, path, sql string) plan.Step {
		return plan.Step{Type: kind + ".owner", Operation: "create", Path: path, SQL: sql}
	}
	tableToO := alter("table", "app.t", "ALTER TABLE app.t OWNER TO O;")
	tests := []struct {
		name       string
		minVersion int
		setup      string
		steps      []plan.Step
		want       []string // parts of the refusal; none when the plan is allowed
	}{
		{name: "owns the table and is a member", setup: "GRANT O TO U; CREATE TABLE app.t (); ALTER TABLE app.t OWNER TO U", steps: []plan.Step{tableToO}},
		{name: "not a member of the new owner", setup: "CREATE TABLE app.t (); ALTER TABLE app.t OWNER TO U", steps: []plan.Step{tableToO},
			want: []string{"cannot SET ROLE to O", "GRANT O TO U"}},
		{name: "table of another role", setup: "GRANT O TO U; CREATE TABLE app.t (); ALTER TABLE app.t OWNER TO X", steps: []plan.Step{tableToO},
			want: []string{"does not have the privileges of X, which owns table app.t"}},
		{name: "member of the current owner", setup: "GRANT O, X TO U; CREATE TABLE app.t (); ALTER TABLE app.t OWNER TO X", steps: []plan.Step{tableToO}},
		{name: "does not inherit from the current owner", setup: "ALTER ROLE U NOINHERIT; GRANT O, X TO U; CREATE TABLE app.t (); ALTER TABLE app.t OWNER TO X", steps: []plan.Step{tableToO},
			want: []string{"privileges of X"}},
		{name: "membership without SET", minVersion: 16, setup: "GRANT O TO U WITH SET FALSE; CREATE TABLE app.t (); ALTER TABLE app.t OWNER TO U", steps: []plan.Step{tableToO},
			want: []string{"cannot SET ROLE to O", "GRANT O TO U WITH SET TRUE"}},
		{name: "new object, not a member", setup: "GRANT CREATE ON SCHEMA app TO U", steps: []plan.Step{
			{Type: "table", Operation: "create", Path: "app.t", SQL: "CREATE TABLE app.t ();"}, create("table", "app.t", "ALTER TABLE app.t OWNER TO O;")},
			want: []string{"cannot SET ROLE to O"}},
		{name: "new object", setup: "GRANT O TO U", steps: []plan.Step{
			{Type: "table", Operation: "create", Path: "app.t", SQL: "CREATE TABLE app.t ();"}, create("table", "app.t", "ALTER TABLE app.t OWNER TO O;")}},
		{name: "schema without CREATE on the database", setup: "GRANT O TO U; CREATE SCHEMA s AUTHORIZATION U", steps: []plan.Step{alter("schema", "s", "ALTER SCHEMA s OWNER TO O;")},
			want: []string{"takes the CREATE privilege on the database"}},
		{name: "schema", setup: "GRANT O TO U; CREATE SCHEMA s AUTHORIZATION U; GRANT CREATE ON DATABASE D TO U", steps: []plan.Step{alter("schema", "s", "ALTER SCHEMA s OWNER TO O;")}},
		{name: "schema of another role, with a dot in its name", setup: `GRANT O TO U; CREATE SCHEMA "sales.eu" AUTHORIZATION X; GRANT CREATE ON DATABASE D TO U`, steps: []plan.Step{
			alter("schema", diff.Path("sales.eu"), `ALTER SCHEMA "sales.eu" OWNER TO O;`)},
			want: []string{"privileges of X, which owns schema"}},
		{name: "database without CREATEDB", setup: "GRANT O TO U; ALTER DATABASE D OWNER TO U", steps: []plan.Step{alter("database", "D", "ALTER DATABASE D OWNER TO O;")},
			want: []string{"takes the CREATEDB attribute"}},
		{name: "database of another role", setup: "GRANT O TO U; ALTER ROLE U CREATEDB; ALTER DATABASE D OWNER TO X", steps: []plan.Step{alter("database", "D", "ALTER DATABASE D OWNER TO O;")},
			want: []string{"privileges of X, which owns database D"}},
		{name: "database, then the public schema that follows it", setup: "GRANT O, X TO U; ALTER ROLE U CREATEDB; ALTER DATABASE D OWNER TO U", steps: []plan.Step{
			alter("database", "D", "ALTER DATABASE D OWNER TO X;"), alter("schema", "public", "ALTER SCHEMA public OWNER TO O;")}},
		{name: "public schema lost with the database", setup: "ALTER ROLE U NOINHERIT CREATEDB; GRANT O, X TO U; ALTER DATABASE D OWNER TO U", steps: []plan.Step{
			alter("database", "D", "ALTER DATABASE D OWNER TO X;"), alter("schema", "public", "ALTER SCHEMA public OWNER TO O;")},
			want: []string{"privileges of X, which owns schema public"}},
		{name: "public schema of the database owner", setup: "GRANT O TO U; ALTER DATABASE D OWNER TO U", steps: []plan.Step{alter("schema", "public", "ALTER SCHEMA public OWNER TO O;")}},
		{name: "overload of another role that is dropped first", setup: "GRANT O TO U; " + overloads, steps: []plan.Step{
			{Type: "function", Operation: "drop", Path: "app.f", SQL: "DROP FUNCTION app.f(integer);"}, alter("function", "app.f", "ALTER FUNCTION app.f(text) OWNER TO O;")}},
		{name: "overload of another role", setup: "GRANT O TO U; " + overloads, steps: []plan.Step{
			alter("function", "app.f", "ALTER FUNCTION app.f(text) OWNER TO O;"), alter("function", "app.f", "ALTER FUNCTION app.f(integer) OWNER TO O;")},
			want: []string{"privileges of X, which owns function app.f"}},
		{name: "names that need quotes", setup: `GRANT O TO U; CREATE TABLE app."My.Table" (); ALTER TABLE app."My.Table" OWNER TO X`, steps: []plan.Step{
			alter("table", `app."My.Table"`, `ALTER TABLE app."My.Table" OWNER TO O;`)},
			want: []string{`which owns table app."My.Table"`}},
		{name: "every kind of object", setup: "GRANT O TO U; " + everyKind("X"), steps: everyKindSteps(),
			want: []string{"which owns aggregate app.a, domain app.d, function app.f, materialized view app.m, procedure app.p and 4 more"}},
		{name: "every kind of object, as a member", setup: "GRANT O, X TO U; " + everyKind("X"), steps: everyKindSteps()},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, host, port, database, _, _ := sharedTarget.CreateDatabase(t)
			version, err := testutil.GetMajorVersion(conn)
			require.NoError(t, err)
			if version < tt.minVersion {
				t.Skipf("needs PostgreSQL %d", tt.minVersion)
			}
			names := strings.NewReplacer(namePairs(map[string]string{
				"U": fmt.Sprintf("oc_user_%d", i), "O": fmt.Sprintf("oc_owner_%d", i), "X": fmt.Sprintf("oc_other_%d", i), "D": database,
			})...)
			fill := func(text string) string {
				return strings.TrimSpace(names.Replace(" " + strings.ReplaceAll(text, " ", "  ") + " "))
			}
			squeeze := func(text string) string { return strings.Join(strings.Fields(text), " ") }

			for _, statement := range strings.Split("CREATE ROLE U LOGIN PASSWORD 'pw'; CREATE ROLE O; CREATE ROLE X; CREATE SCHEMA app AUTHORIZATION O; GRANT USAGE ON SCHEMA app TO PUBLIC; "+tt.setup, "; ") {
				_, err := conn.Exec(squeeze(fill(statement)))
				require.NoError(t, err, statement)
			}
			steps := make([]plan.Step, len(tt.steps))
			for n, step := range tt.steps {
				step.SQL, step.Path = squeeze(fill(step.SQL)), squeeze(fill(step.Path))
				steps[n] = step
			}
			migrationPlan := &plan.Plan{Groups: []plan.ExecutionGroup{{Steps: steps}}}
			user := squeeze(fill("U"))
			connection := &util.ConnectionConfig{Host: host, Port: port, Database: database, User: user, Password: "pw"}

			refusal := refuseForbiddenOwnerChange(migrationPlan, connection)

			limited, err := util.Connect(connection)
			require.NoError(t, err)
			defer limited.Close()
			tx, err := limited.BeginTx(context.Background(), nil)
			require.NoError(t, err)
			defer tx.Rollback()
			var refused error
			for _, step := range steps {
				if _, refused = tx.Exec(step.SQL); refused != nil {
					break
				}
			}

			if len(tt.want) == 0 {
				require.NoError(t, refused, "PostgreSQL should allow the plan")
				require.NoError(t, refusal)
				return
			}
			require.ErrorContains(t, refused, "SQLSTATE 42501", "PostgreSQL should refuse the plan")
			for _, want := range tt.want {
				require.ErrorContains(t, refusal, squeeze(fill(want)))
			}
			require.ErrorContains(t, refusal, "role "+user+" may not make the ownership changes")
		})
	}
}

// namePairs makes the replacements of the one-letter names, where they stand
// alone or before punctuation.
func namePairs(names map[string]string) []string {
	var pairs []string
	for letter, name := range names {
		for _, after := range []string{" ", ";", ","} {
			pairs = append(pairs, " "+letter+after, " "+name+after)
		}
	}
	return pairs
}

const overloads = "CREATE FUNCTION app.f(integer) RETURNS integer LANGUAGE sql AS 'SELECT 1'; CREATE FUNCTION app.f(text) RETURNS integer LANGUAGE sql AS 'SELECT 1'; " +
	"ALTER FUNCTION app.f(integer) OWNER TO X; ALTER FUNCTION app.f(text) OWNER TO U"

// ownableKinds is every kind an ownership step can have inside a schema.
var ownableKinds = []struct{ stepType, keyword, path, name, create string }{
	{"table", "TABLE", "app.t", "app.t", "CREATE TABLE app.t (n integer)"},
	{"view", "VIEW", "app.v", "app.v", "CREATE VIEW app.v AS SELECT 1 AS n"},
	{"materialized_view", "MATERIALIZED VIEW", "app.m", "app.m", "CREATE MATERIALIZED VIEW app.m AS SELECT 1 AS n"},
	{"sequence", "SEQUENCE", "app.s", "app.s", "CREATE SEQUENCE app.s"},
	{"function", "FUNCTION", "app.f", "app.f(integer)", "CREATE FUNCTION app.f(integer) RETURNS integer LANGUAGE sql AS 'SELECT 1'"},
	{"procedure", "PROCEDURE", "app.p", "app.p()", "CREATE PROCEDURE app.p() LANGUAGE sql AS 'SELECT 1'"},
	{"aggregate", "AGGREGATE", "app.a", "app.a(integer)", "CREATE AGGREGATE app.a(integer) (SFUNC = int4pl, STYPE = integer)"},
	{"type", "TYPE", "app.e", "app.e", "CREATE TYPE app.e AS ENUM ('a')"},
	{"domain", "DOMAIN", "app.d", "app.d", "CREATE DOMAIN app.d AS integer"},
}

func everyKind(owner string) string {
	var statements []string
	for _, kind := range ownableKinds {
		statements = append(statements, kind.create, "ALTER "+kind.keyword+" "+kind.name+" OWNER TO "+owner)
	}
	return strings.Join(statements, "; ")
}

func everyKindSteps() []plan.Step {
	var steps []plan.Step
	for _, kind := range ownableKinds {
		steps = append(steps, plan.Step{Type: kind.stepType + ".owner", Operation: "alter", Path: kind.path, SQL: "ALTER " + kind.keyword + " " + kind.name + " OWNER TO O;"})
	}
	return steps
}

// TestRefuseForbiddenOwnerChange_LeavesToPostgreSQL covers plans the check
// must let through because it cannot tell how they end.
func TestRefuseForbiddenOwnerChange_LeavesToPostgreSQL(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE ROLE ocl_user LOGIN PASSWORD 'pw'; CREATE ROLE ocl_owner; CREATE TABLE t (); ALTER TABLE t OWNER TO ocl_user")
	check := func(user, password string, steps ...plan.Step) error {
		return refuseForbiddenOwnerChange(&plan.Plan{Groups: []plan.ExecutionGroup{{Steps: steps}}},
			&util.ConnectionConfig{Host: db.Host, Port: db.Port, Database: db.Name, User: user, Password: password})
	}
	change := plan.Step{Type: "table.owner", Operation: "alter", Path: "public.t", SQL: "ALTER TABLE t OWNER TO ocl_owner;"}
	require.Error(t, check("ocl_user", "pw", change))
	require.NoError(t, check(db.User, db.Password, change), "a superuser may do anything")

	// The plan's own role steps can give the role what it lacks now.
	grant := plan.Step{Type: "role.membership", Operation: "create", Path: "ocl_owner.ocl_user", SQL: "GRANT ocl_owner TO ocl_user;"}
	require.NoError(t, check("ocl_user", "pw", grant, change))
	created := plan.Step{Type: "role", Operation: "create", Path: "ocl_new", SQL: "CREATE ROLE ocl_new;"}
	toCreated := plan.Step{Type: "table.owner", Operation: "alter", Path: "public.t", SQL: "ALTER TABLE t OWNER TO ocl_new;"}
	require.NoError(t, check("ocl_user", "pw", created, toCreated))
	require.ErrorContains(t, check("ocl_user", "pw", toCreated), "role ocl_new, the new owner, does not exist")

	// Unrelated role steps cannot make it possible to SET ROLE to ocl_owner.
	alter := plan.Step{Type: "role", Operation: "alter", Path: "ocl_other", SQL: "ALTER ROLE ocl_other LOGIN;"}
	otherGrant := plan.Step{Type: "role.membership", Operation: "create", Path: "ocl_owner.ocl_other", SQL: "GRANT ocl_owner TO ocl_other;"}
	revoke := plan.Step{Type: "role.membership", Operation: "drop", Path: "ocl_other.ocl_user", SQL: "REVOKE ocl_other FROM ocl_user;"}
	for _, unrelated := range []plan.Step{created, alter, otherGrant, revoke} {
		require.ErrorContains(t, check("ocl_user", "pw", unrelated, change), "cannot SET ROLE to ocl_owner")
	}
	db.Exec(t, "CREATE ROLE ocl_other; GRANT ocl_other TO ocl_user")
	require.NoError(t, check("ocl_user", "pw", otherGrant, change), "an indirect grant can help")

	// Dropping a role gives nothing.
	dropped := plan.Step{Type: "role", Operation: "drop", Path: "ocl_old", SQL: "DROP ROLE ocl_old;"}
	require.Error(t, check("ocl_user", "pw", change, dropped))
	// A plan without ownership changes needs no check, so no connection either.
	require.NoError(t, refuseForbiddenOwnerChange(&plan.Plan{Groups: []plan.ExecutionGroup{{Steps: []plan.Step{grant}}}}, &util.ConnectionConfig{Host: "invalid.invalid"}))
}
