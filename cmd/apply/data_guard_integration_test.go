package apply

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestLockAndCheckRows(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var target testutil.SharedPostgres
	t.Cleanup(target.Stop)

	t.Run("project rows and keep writers out until commit", func(t *testing.T) {
		db, _, _, _, _, _ := target.CreateDatabase(t)
		_, err := db.Exec(`
			CREATE SCHEMA "My.Schema";
			CREATE TABLE "My.Schema"."Lookup" (
				"Value" text, k integer, id integer, ignored text, PRIMARY KEY (id, k)
			);
			INSERT INTO "My.Schema"."Lookup" VALUES ('', 1, 10, 'x'), (NULL, 2, 2, 'y'), ('a', 1, 2, 'z');
			CREATE TABLE "My.Schema".other (id integer PRIMARY KEY);
			ALTER TABLE "My.Schema"."Lookup" ADD COLUMN code text GENERATED ALWAYS AS (lower("Value")) STORED;
			UPDATE "My.Schema"."Lookup" SET ignored = 'changed';`)
		require.NoError(t, err)
		// Keys sort by their native types (2 before 10), in key order.
		rows := []*ir.Row{
			{Values: []*string{new("2"), new("1"), new("a")}},
			{Values: []*string{new("2"), new("2"), nil}},
			{Values: []*string{new("10"), new("1"), new("")}},
		}
		guards := []diff.DataChange{
			{Table: "other", Columns: []string{"id"}, KeyCount: 1, Digest: ir.RowDigest(nil, nil)},
			{Table: "Lookup", Columns: []string{"id", "k", "Value"}, KeyCount: 2, Digest: ir.RowDigest(rows, nil), UpdatedColumns: []string{"Value"}},
		}
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		require.NoError(t, err)
		defer tx.Rollback()
		checked, err := lockAndCheckRows(t.Context(), tx, "My.Schema", guards)
		require.NoError(t, err)
		require.Equal(t, []string{"Value", "code"}, checked["Lookup"].UpdatedColumns)
		require.Equal(t, []string{"Value"}, guards[1].UpdatedColumns)

		// Ordinary reads still work, but another session cannot acquire the
		// lock needed by INSERT, UPDATE or DELETE on either guarded table.
		for _, name := range []string{`"My.Schema"."Lookup"`, `"My.Schema".other`} {
			other, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer other.Rollback()
			_, err = other.Exec("SELECT 1 FROM " + name)
			require.NoError(t, err)
			_, err = other.Exec("LOCK TABLE " + name + " IN ROW EXCLUSIVE MODE NOWAIT")
			require.True(t, util.IsLockNotAvailable(err), "unexpected lock result for %s: %v", name, err)
			require.NoError(t, other.Rollback())
		}
		require.NoError(t, tx.Commit())
		_, err = db.Exec(`INSERT INTO "My.Schema".other VALUES (1)`)
		require.NoError(t, err)
	})

	t.Run("text primary key collation changes before the row check", func(t *testing.T) {
		db, _, _, _, _, _ := target.CreateDatabase(t)
		_, err := db.Exec(`CREATE TABLE ref (id text PRIMARY KEY, label text);
			INSERT INTO ref VALUES ('a', 'first'), ('Z', 'last')`)
		require.NoError(t, err)

		// Model a saved plan from a collation that places a before Z.
		// The lock-time query uses C order (Z before a) on every platform.
		rows := []*ir.Row{
			{Values: []*string{new("a"), new("first")}},
			{Values: []*string{new("Z"), new("last")}},
		}
		guards := []diff.DataChange{
			{Table: "ref", Columns: []string{"id", "label"}, KeyCount: 1, Digest: ir.RowDigest(rows, nil)},
		}
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		require.NoError(t, err)
		defer tx.Rollback()
		_, err = tx.Exec(`ALTER TABLE ref ALTER COLUMN id TYPE text COLLATE "C"`)
		require.NoError(t, err)
		_, err = lockAndCheckRows(t.Context(), tx, "public", guards)
		require.NoError(t, err)

		_, err = tx.Exec("UPDATE ref SET label = 'changed' WHERE id = 'a'")
		require.NoError(t, err)
		_, err = lockAndCheckRows(t.Context(), tx, "public", guards)
		require.ErrorContains(t, err, `rows of table "ref" differ`)
	})

	t.Run("writer commits while the check waits for its lock", func(t *testing.T) {
		db, _, _, _, _, _ := target.CreateDatabase(t)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		_, err := db.ExecContext(ctx, "CREATE TABLE ref (id integer PRIMARY KEY)")
		require.NoError(t, err)
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		require.NoError(t, err)
		defer tx.Rollback()
		writer, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer writer.Rollback()
		_, err = writer.Exec("INSERT INTO ref VALUES (1)")
		require.NoError(t, err)
		var pid int
		require.NoError(t, tx.QueryRow("SELECT pg_backend_pid()").Scan(&pid))
		done := make(chan error, 1)
		go func() {
			_, err := lockAndCheckRows(ctx, tx, "public", []diff.DataChange{
				{Table: "ref", Columns: []string{"id"}, KeyCount: 1, Digest: ir.RowDigest(nil, nil)},
			})
			done <- err
		}()
		require.Eventually(t, func() bool {
			var waiting bool
			return writer.QueryRow("SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))", pid).Scan(&waiting) == nil && waiting
		}, 10*time.Second, 10*time.Millisecond)
		require.NoError(t, writer.Commit())
		require.ErrorContains(t, <-done, `rows of table "ref" differ`)
	})

	t.Run("reject a stale snapshot isolation level", func(t *testing.T) {
		db, _, _, _, _, _ := target.CreateDatabase(t)
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		require.NoError(t, err)
		defer tx.Rollback()
		_, err = lockAndCheckRows(t.Context(), tx, "public", []diff.DataChange{
			{Table: "ref", Columns: []string{"id"}, KeyCount: 1, Digest: ir.RowDigest(nil, nil)},
		})
		require.ErrorContains(t, err, "READ COMMITTED")
	})

	for _, tc := range []struct {
		name, ddl, want string
	}{
		{"new child", "CREATE TABLE ref(id integer PRIMARY KEY); CREATE TABLE child() INHERITS (ref)", "has an INHERITS child"},
		{"new partition", "CREATE TABLE parent(id integer) PARTITION BY LIST(id); CREATE TABLE ref PARTITION OF parent FOR VALUES IN (1)", "is a partition"},
		{"changed projection", "CREATE TABLE ref(other integer PRIMARY KEY)", "recheck rows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, _, _, _, _ := target.CreateDatabase(t)
			_, err := db.Exec(tc.ddl)
			require.NoError(t, err)
			tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			require.NoError(t, err)
			defer tx.Rollback()
			_, err = lockAndCheckRows(t.Context(), tx, "public", []diff.DataChange{
				{Table: "ref", Columns: []string{"id"}, KeyCount: 1, Digest: ir.RowDigest(nil, nil)},
			})
			require.ErrorContains(t, err, tc.want)
		})
	}
}
