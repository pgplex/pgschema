package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestDataMigrationConstraints(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	db, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer db.Close()
	const base = `CREATE TABLE item (id int PRIMARY KEY, qty int);
		INSERT INTO item VALUES (1,-1),(2,-1);`
	for _, tc := range []struct{ name, before, after string }{
		{"check", base, `CREATE TABLE item (id int PRIMARY KEY, qty int CHECK (qty > 0));
			INSERT INTO item VALUES (1,1),(2,2);`},
		{"unique", base, `CREATE TABLE item (id int PRIMARY KEY, qty int UNIQUE);
			COMMENT ON CONSTRAINT item_qty_key ON item IS 'quantity';
			INSERT INTO item VALUES (1,-1);`},
		{"unique index", base, `CREATE TABLE item (id int PRIMARY KEY, qty int);
			CREATE UNIQUE INDEX quantity ON item(qty);
			COMMENT ON INDEX quantity IS 'quantity';
			INSERT INTO item VALUES (1,1),(2,2);`},
		{"make index unique", base + `CREATE INDEX quantity ON item(qty);`,
			`CREATE TABLE item (id int PRIMARY KEY, qty int);
			CREATE UNIQUE INDEX quantity ON item(qty);
			COMMENT ON INDEX quantity IS 'quantity';
			INSERT INTO item VALUES (1,1),(2,2);`},
		{"foreign key", base, `CREATE TABLE parent (id int PRIMARY KEY);
			INSERT INTO parent VALUES (10);
			CREATE TABLE item (id int PRIMARY KEY, qty int REFERENCES parent(id));
			INSERT INTO item VALUES (1,10);`},
		{"new key and referencing table", base, `CREATE TABLE item (id int PRIMARY KEY, qty int UNIQUE);
			CREATE TABLE child (id int PRIMARY KEY, qty int REFERENCES item(qty));
			INSERT INTO item VALUES (1,1),(2,2);
			INSERT INTO child VALUES (1,2);`},
		{"referenced row added", base + `CREATE TABLE parent (id int PRIMARY KEY);`,
			`CREATE TABLE parent (id int PRIMARY KEY);
			INSERT INTO parent VALUES (-1);
			CREATE TABLE item (id int PRIMARY KEY, qty int REFERENCES parent(id));
			INSERT INTO item VALUES (1,-1),(2,-1);`},
		{"replace check", `CREATE TABLE item (id int PRIMARY KEY, qty int CONSTRAINT sign CHECK (qty < 0));
			INSERT INTO item VALUES (1,-1);`, `CREATE TABLE item (id int PRIMARY KEY, qty int CONSTRAINT sign CHECK (qty > 0));
			INSERT INTO item VALUES (1,1);`},
		{"new column with inline key", base, `CREATE TABLE item (id int PRIMARY KEY, qty int, label text NOT NULL UNIQUE NULLS NOT DISTINCT);
			INSERT INTO item VALUES (1,1,'one'),(2,2,'two');`},
		{"new unique key permits swap", `CREATE TABLE item (id int PRIMARY KEY, qty int);
			INSERT INTO item VALUES (1,1),(2,2);`, `CREATE TABLE item (id int PRIMARY KEY, qty int UNIQUE);
			INSERT INTO item VALUES (1,2),(2,1);`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inspect := func() *ir.IR {
				t.Helper()
				i := ir.NewInspector(db, nil)
				i.DataConfig = &ir.DataConfig{Tables: []string{"*"}}
				state, err := i.BuildIR(t.Context(), "public")
				require.NoError(t, err)
				return state
			}
			testutil.ParseSQLToIR(t, sharedTestPostgres, tc.after, "public")
			desired := inspect()
			testutil.ParseSQLToIR(t, sharedTestPostgres, tc.before, "public")
			steps, err := GenerateMigrationForTarget(inspect(), desired, "public", 0)
			require.NoError(t, err)
			sql := buildSQLFromSteps(steps)
			_, err = db.ExecContext(t.Context(), sql)
			require.NoError(t, err, sql)
			next, err := GenerateMigrationForTarget(inspect(), desired, "public", 0)
			require.NoError(t, err)
			require.Empty(t, next, buildSQLFromSteps(next))
		})
	}
}
