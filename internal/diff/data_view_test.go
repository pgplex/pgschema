package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestDataMigrationMaterializedViews(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	db, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer db.Close()
	ctx := t.Context()
	inspect := func() *ir.IR {
		t.Helper()
		inspector := ir.NewInspector(db, nil)
		inspector.DataConfig = &ir.DataConfig{Tables: []string{"item"}}
		schema, err := inspector.BuildIR(ctx, "public")
		require.NoError(t, err)
		return schema
	}
	const table = "CREATE TABLE item (id integer PRIMARY KEY, qty integer);"
	for _, tc := range []struct {
		name, before, views string
	}{
		{
			name: "new table and dependent views",
			views: `
CREATE MATERIALIZED VIEW stock AS SELECT qty FROM item;
CREATE VIEW visible AS SELECT qty FROM stock;
CREATE MATERIALIZED VIEW summary AS SELECT sum(qty) AS total FROM visible;`,
		},
		{
			name: "recreated materialized view",
			before: table + `
INSERT INTO item VALUES (1, 1);
CREATE MATERIALIZED VIEW summary AS SELECT count(*) AS total FROM item;`,
			views: "CREATE MATERIALIZED VIEW summary AS SELECT sum(qty) AS total FROM item;",
		},
		{
			name: "unchanged materialized view rebuilt with its source",
			before: table + `
INSERT INTO item VALUES (1, 1);
CREATE VIEW visible AS SELECT qty, id FROM item;
CREATE MATERIALIZED VIEW summary AS SELECT sum(qty) AS total FROM visible;`,
			views: `
CREATE VIEW visible AS SELECT qty FROM item;
CREATE MATERIALIZED VIEW summary AS SELECT sum(qty) AS total FROM visible;`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.ParseSQLToIR(t, sharedTestPostgres, table+"INSERT INTO item VALUES (1, 7);"+tc.views, "public")
			desired := inspect()
			testutil.ParseSQLToIR(t, sharedTestPostgres, tc.before, "public")
			steps, err := GenerateMigrationForTarget(inspect(), desired, "public", 0)
			require.NoError(t, err)
			sql := buildSQLFromSteps(steps)
			_, err = db.ExecContext(ctx, sql)
			require.NoError(t, err, sql)

			// A schema comparison alone cannot detect stale materialized rows.
			var total int
			require.NoError(t, db.QueryRowContext(ctx, "SELECT coalesce(total, 0) FROM summary").Scan(&total))
			require.Equal(t, 7, total, sql)
			next, err := GenerateMigrationForTarget(inspect(), desired, "public", 0)
			require.NoError(t, err)
			require.Empty(t, next, buildSQLFromSteps(next))
		})
	}
}
