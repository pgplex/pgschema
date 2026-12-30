package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Grants on an aggregate are part of the plan, and a plan that drops and
// creates the aggregate gives them back: PostgreSQL has no way to change an
// aggregate that keeps its ACL.
func TestAggregatePrivileges(t *testing.T) {
	const functions = `
CREATE FUNCTION agg_add(integer, integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT $1 + $2';
CREATE FUNCTION agg_cap(integer, integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT least($1 + $2, 1000)';
`
	// executes reports whether a role may call the aggregate. aggregate_other
	// holds no grant of its own, so it stands for PUBLIC.
	executes := func(t *testing.T, db *targetDB, role, signature string) bool {
		t.Helper()
		return db.Count(t, "SELECT has_function_privilege('"+role+"', '"+signature+"', 'EXECUTE')::int") == 1
	}
	newDB := func(t *testing.T) *targetDB {
		db := newTargetDB(t)
		db.Exec(t, "CREATE ROLE aggregate_reader; CREATE ROLE aggregate_other")
		return db
	}

	t.Run("new transition function", func(t *testing.T) {
		db := newDB(t)
		const acl = `
REVOKE EXECUTE ON FUNCTION "Order Total"(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION "Order Total"(integer) TO aggregate_reader WITH GRANT OPTION;
`
		for _, sfunc := range []string{"agg_add", "agg_cap"} {
			writeFile(t, "schema.sql", functions+`CREATE AGGREGATE "Order Total"(amount integer) (SFUNC = `+sfunc+`, STYPE = integer);`+acl)
			db.apply(t, "public", db.plan(t, "public"))
			require.Equal(t, 1, db.Count(t, `SELECT has_function_privilege('aggregate_reader', '"Order Total"(integer)', 'EXECUTE WITH GRANT OPTION')::int`))
			require.False(t, executes(t, db, "aggregate_other", `"Order Total"(integer)`))
			db.requireNoChanges(t, "public")
		}
	})

	t.Run("ordered-set aggregate", func(t *testing.T) {
		db := newDB(t)
		for _, parallel := range []string{"", ", PARALLEL = SAFE"} {
			writeFile(t, "schema.sql", `
CREATE AGGREGATE my_percentile(double precision ORDER BY anyelement) (
    SFUNC = ordered_set_transition, STYPE = internal,
    FINALFUNC = percentile_disc_final, FINALFUNC_EXTRA`+parallel+`
);
REVOKE EXECUTE ON FUNCTION my_percentile(double precision, anyelement) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION my_percentile(double precision, anyelement) TO aggregate_reader;
`)
			db.apply(t, "public", db.plan(t, "public"))
			require.True(t, executes(t, db, "aggregate_reader", "my_percentile(double precision, anyelement)"))
			require.False(t, executes(t, db, "aggregate_other", "my_percentile(double precision, anyelement)"))
			db.requireNoChanges(t, "public")
		}
	})

	// Only the aggregate whose definition changes loses its ACL.
	t.Run("overloads", func(t *testing.T) {
		db := newDB(t)
		for _, sfunc := range []string{"agg_add", "agg_cap"} {
			writeFile(t, "schema.sql", functions+`
CREATE FUNCTION agg_add3(integer, integer, integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT $1 + $2 + $3';
CREATE AGGREGATE total(integer) (SFUNC = `+sfunc+`, STYPE = integer);
CREATE AGGREGATE total(integer, integer) (SFUNC = agg_add3, STYPE = integer);
REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION total(integer, integer) TO aggregate_reader;
`)
			p := db.plan(t, "public")
			if sfunc == "agg_cap" {
				require.Contains(t, sqlOf(p), "REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;")
				require.NotContains(t, sqlOf(p), "total(integer, integer)")
			}
			db.apply(t, "public", p)
			require.False(t, executes(t, db, "aggregate_other", "total(integer)"))
			require.True(t, executes(t, db, "aggregate_other", "total(integer, integer)"))
			db.requireNoChanges(t, "public")
		}
	})

	// An aggregate over a view's row type goes away with the view and comes
	// back after it, whether or not its own definition changed.
	t.Run("recreated view", func(t *testing.T) {
		db := newDB(t)
		for _, columns := range []string{"id", "n, id"} {
			writeFile(t, "schema.sql", `
CREATE TABLE agg_item (id integer, n integer);
CREATE VIEW agg_item_view AS SELECT `+columns+` FROM agg_item;
CREATE FUNCTION agg_count(integer, agg_item_view) RETURNS integer LANGUAGE sql AS 'SELECT $1 + 1';
CREATE AGGREGATE view_count(agg_item_view) (SFUNC = agg_count, STYPE = integer, INITCOND = '0');
REVOKE EXECUTE ON FUNCTION view_count(agg_item_view) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION view_count(agg_item_view) TO aggregate_reader;
`)
			db.apply(t, "public", db.plan(t, "public"))
			require.True(t, executes(t, db, "aggregate_reader", "view_count(agg_item_view)"))
			require.False(t, executes(t, db, "aggregate_other", "view_count(agg_item_view)"))
			db.requireNoChanges(t, "public")
		}
	})

	t.Run("revoked and dropped", func(t *testing.T) {
		db := newDB(t)
		const aggregate = functions + `CREATE AGGREGATE total(integer) (SFUNC = agg_add, STYPE = integer);`
		writeFile(t, "schema.sql", aggregate+`
REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION total(integer) TO aggregate_reader;
`)
		db.apply(t, "public", db.plan(t, "public"))
		require.True(t, executes(t, db, "aggregate_reader", "total(integer)"))
		require.False(t, executes(t, db, "aggregate_other", "total(integer)"))
		db.requireNoChanges(t, "public")

		writeFile(t, "schema.sql", aggregate)
		db.apply(t, "public", db.plan(t, "public"))
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_proc, aclexplode(proacl) WHERE proname = 'total' AND grantee = 'aggregate_reader'::regrole"))
		require.True(t, executes(t, db, "aggregate_other", "total(integer)"))
		db.requireNoChanges(t, "public")

		writeFile(t, "schema.sql", functions)
		db.apply(t, "public", db.plan(t, "public"))
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_proc WHERE proname = 'total'"))
		db.requireNoChanges(t, "public")
	})

	// A database-wide default decides the ACL a new aggregate starts with. A
	// statement in the schema files that says otherwise takes effect in the
	// plan that creates the aggregate, and again in one that recreates it.
	t.Run("database-wide defaults", func(t *testing.T) {
		db := newDB(t)
		writeFile(t, "pgschema.toml", "[database]\ndefault_privileges = [\""+db.User+"\"]")
		for _, sfunc := range []string{"agg_add", "agg_cap"} {
			writeFile(t, "schema.sql", functions+`
CREATE AGGREGATE agg_open(integer) (SFUNC = `+sfunc+`, STYPE = integer);
GRANT EXECUTE ON FUNCTION agg_open(integer) TO PUBLIC;
CREATE AGGREGATE agg_closed(integer) (SFUNC = `+sfunc+`, STYPE = integer);
CREATE AGGREGATE agg_none(integer) (SFUNC = `+sfunc+`, STYPE = integer);
REVOKE EXECUTE ON FUNCTION agg_none(integer) FROM aggregate_reader;
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE `+db.User+` GRANT EXECUTE ON FUNCTIONS TO aggregate_reader;
`)
			db.apply(t, "public", db.plan(t, "public"))
			require.True(t, executes(t, db, "aggregate_other", "agg_open(integer)"))
			require.False(t, executes(t, db, "aggregate_other", "agg_closed(integer)"))
			require.True(t, executes(t, db, "aggregate_reader", "agg_closed(integer)"))
			require.False(t, executes(t, db, "aggregate_reader", "agg_none(integer)"))
			db.requireNoChanges(t, "public")
		}

		dump, err := db.cli(t, "dump")
		require.NoError(t, err)
		require.Contains(t, dump, "GRANT EXECUTE ON FUNCTION agg_open(integer) TO PUBLIC;")
		require.Contains(t, dump, "REVOKE EXECUTE ON FUNCTION agg_none(integer) FROM aggregate_reader;")
		writeFile(t, "schema.sql", dump)
		db.requireNoChanges(t, "public")
	})
}
