package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

func indexValidity(t *testing.T, db *targetDB, schema, index string) bool {
	t.Helper()
	var valid bool
	err := db.Conn.QueryRow(`SELECT i.indisvalid FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2`, schema, index).Scan(&valid)
	require.NoError(t, err)
	return valid
}

func planGroups(p *plan.Plan) [][]string {
	var groups [][]string
	for _, g := range p.Groups {
		var steps []string
		for _, s := range g.Steps {
			steps = append(steps, s.SQL)
		}
		groups = append(groups, steps)
	}
	return groups
}

// TestReplanRepairsInvalidIndex covers issue #598: a cancelled CREATE INDEX
// CONCURRENTLY leaves the index behind with indisvalid = false. Planning the
// unchanged schema again must rebuild that index instead of reporting no
// changes, and applying the plan must make it valid.
func TestReplanRepairsInvalidIndex(t *testing.T) {
	db := newTargetDB(t)
	const schema = "app598"
	db.Exec(t, "CREATE SCHEMA "+schema)
	writeFile(t, "schema.sql", `
CREATE TABLE item(id integer PRIMARY KEY, value integer NOT NULL);
CREATE INDEX item_value ON item(value);
-- A unique index that a foreign key depends on: it cannot be dropped and
-- created again, only rebuilt in place.
CREATE UNIQUE INDEX item_code_uq ON item(value);
CREATE TABLE item_ref(code integer REFERENCES item(value));
CREATE MATERIALIZED VIEW item_summary AS SELECT value, count(*) AS n FROM item GROUP BY value;
CREATE INDEX item_summary_value ON item_summary(value);
`)
	db.apply(t, schema, db.plan(t, schema))
	db.requireNoChanges(t, schema)

	// Simulate the interrupted concurrent builds.
	db.Exec(t, `UPDATE pg_index SET indisvalid = false
		WHERE indexrelid IN ('app598.item_value'::regclass, 'app598.item_code_uq'::regclass, 'app598.item_summary_value'::regclass)`)

	p := db.plan(t, schema)
	sql := sqlOf(p)
	indexes := []string{"item_value", "item_code_uq", "item_summary_value"}
	for _, index := range indexes {
		require.Contains(t, sql, "REINDEX INDEX CONCURRENTLY "+index+";", "plan:\n%s", sql)
	}
	// REINDEX CONCURRENTLY cannot run inside a transaction, so each one is
	// alone in its execution group.
	for _, group := range planGroups(p) {
		for _, stmt := range group {
			if strings.HasPrefix(stmt, "REINDEX") {
				require.Len(t, group, 1, "REINDEX shares a group: %v", group)
			}
		}
	}

	db.apply(t, schema, reload(t, p))
	for _, index := range indexes {
		require.True(t, indexValidity(t, db, schema, index), "%s is still invalid", index)
	}
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_constraint
		WHERE conname = 'item_ref_code_fkey' AND conindid = 'app598.item_code_uq'::regclass`))
	db.requireNoChanges(t, schema)
}

// TestReplanKeepsInvalidPartitionedIndex checks that an invalid partitioned
// index is not rebuilt: a parent index created with ON ONLY stays invalid
// until its partition indexes are attached, and REINDEX does not change that.
func TestReplanKeepsInvalidPartitionedIndex(t *testing.T) {
	db := newTargetDB(t)
	const schema = "app598p"
	db.Exec(t, "CREATE SCHEMA "+schema)
	writeFile(t, "schema.sql", `
CREATE TABLE pt(id integer, value integer) PARTITION BY RANGE (id);
CREATE TABLE pt1 PARTITION OF pt FOR VALUES FROM (0) TO (100);
CREATE INDEX pt_value ON ONLY pt(value);
`)
	db.apply(t, schema, db.plan(t, schema))
	require.False(t, indexValidity(t, db, schema, "pt_value"))
	db.requireNoChanges(t, schema)
}
