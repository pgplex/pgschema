package apply

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

const (
	countryTable  = "CREATE TABLE country (id int PRIMARY KEY, name text UNIQUE, note text);"
	countryBefore = countryTable + "INSERT INTO country VALUES (1, 'before', 'keep'), (2, 'gone', NULL);"
	countryAfter  = countryTable + "INSERT INTO country VALUES (1, 'after', NULL);"
)

// savedDataPlan goes through the same JSON as apply --plan. In particular the
// in-memory row diffs are gone when apply checks the foreign key actions.
func savedDataPlan(t *testing.T, current, desired string) (*sql.DB, *ApplyConfig) {
	t.Helper()
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE SCHEMA app;"+current)
	config := configFor(db, "public")
	config.File = writeSchemaFile(t, desired)
	config.ConfigFile = filepath.Join(t.TempDir(), "pgschema.toml")
	require.NoError(t, os.WriteFile(config.ConfigFile, []byte("[data]\ntables = ['country']\nignore_columns = ['note']\n[ignore]\ntables = ['hidden']\n"), 0644))
	fresh, err := planCmd.GeneratePlan(config.planConfig(), sharedEmbeddedPG)
	require.NoError(t, err)
	data, err := fresh.ToJSON()
	require.NoError(t, err)
	config.Plan, err = plan.FromJSON([]byte(data))
	require.NoError(t, err)
	return db.Conn, config
}

func TestApplyData(t *testing.T) {
	for _, tt := range []struct {
		name, mutate, wantError string
		bypassFingerprint       bool
	}{
		{name: "unchanged"},
		{name: "ignored column", mutate: "UPDATE country SET note = 'other' WHERE id = 1"},
		{name: "changed after approval", mutate: "UPDATE country SET name = 'other' WHERE id = 1", bypassFingerprint: true, wantError: "changed since the plan"},
		{name: "row added after approval", mutate: "INSERT INTO country VALUES (3,'other')", bypassFingerprint: true, wantError: "changed since the plan"},
		{name: "cascade from another schema", mutate: "CREATE TABLE app.users (id int REFERENCES country ON DELETE CASCADE); INSERT INTO app.users VALUES (2)", wantError: "app.users"},
		{name: "update of a referenced column", mutate: "CREATE TABLE app.users (name text REFERENCES country(name) ON UPDATE SET NULL); INSERT INTO app.users VALUES ('before')", wantError: "ON UPDATE SET NULL"},
		{
			name: "cascade through a new generated column", bypassFingerprint: true, wantError: "ON UPDATE CASCADE",
			mutate: `ALTER TABLE country ADD COLUMN slug text GENERATED ALWAYS AS (lower(name)) STORED UNIQUE;
                CREATE TABLE app.users (slug text REFERENCES country(slug) ON UPDATE CASCADE);
                INSERT INTO app.users VALUES ('before')`,
		},
		{
			name: "new partition with a cascade on its parent", bypassFingerprint: true, wantError: "partition",
			mutate: `CREATE TABLE app.parent (id int PRIMARY KEY, name text, note text) PARTITION BY RANGE(id);
                ALTER TABLE app.parent ATTACH PARTITION country DEFAULT;
                CREATE TABLE app.users (id int REFERENCES app.parent ON DELETE CASCADE);
                INSERT INTO app.users VALUES (2)`,
		},
		{name: "cascade from an ignored table", mutate: "CREATE TABLE hidden (id int REFERENCES country ON DELETE CASCADE); INSERT INTO hidden VALUES (2)", wantError: "hidden"},
		{name: "new child", mutate: "CREATE TABLE app.child () INHERITS (country)", wantError: "INHERITS"},
		{name: "update action on an unchanged key", mutate: "CREATE TABLE app.users (id int REFERENCES country ON UPDATE CASCADE)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, config := savedDataPlan(t, countryBefore, countryAfter)
			if tt.mutate != "" {
				_, err := db.Exec(tt.mutate)
				require.NoError(t, err)
			}
			if tt.bypassFingerprint {
				// Simulate a concurrent change after the pre-approval check.
				config.Plan.SourceFingerprint = nil
			}
			err := ApplyMigration(config, nil)
			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
				require.ErrorContains(t, err, "changed since the plan")
				var untouched bool
				require.NoError(t, db.QueryRow("SELECT count(*) = 2 FROM country WHERE id IN (1,2) AND name <> 'after'").Scan(&untouched))
				require.True(t, untouched, "no update or delete may run")
				return
			}
			require.NoError(t, err)
			var note string
			require.NoError(t, db.QueryRow("SELECT note FROM country WHERE id = 1 AND name = 'after'").Scan(&note))
			if tt.name == "ignored column" {
				require.Equal(t, "other", note)
			}
			again, err := planCmd.GeneratePlan(config.planConfig(), sharedEmbeddedPG)
			require.NoError(t, err)
			require.False(t, again.HasAnyChanges(), again.HumanColored(false))
		})
	}

	const current = "CREATE TABLE country (id int PRIMARY KEY, amount numeric(10,0), old text, note text); INSERT INTO country VALUES (1, 2, 'x', 'keep');"
	const desired = "CREATE TABLE country (id int PRIMARY KEY, amount numeric(10,2), note text, flag boolean DEFAULT true); INSERT INTO country VALUES (1, 2.15, NULL, false);"
	t.Run("DDL changes the values the check reads", func(t *testing.T) {
		db, config := savedDataPlan(t, current, desired)
		require.NoError(t, ApplyMigration(config, nil))
		var ok bool
		require.NoError(t, db.QueryRow("SELECT amount = 2.15 AND NOT flag AND note = 'keep' FROM country WHERE id = 1").Scan(&ok))
		require.True(t, ok)
	})
	t.Run("drift rolls back preceding DDL", func(t *testing.T) {
		db, config := savedDataPlan(t, current, desired)
		_, err := db.Exec("UPDATE country SET id = 3")
		require.NoError(t, err)
		config.Plan.SourceFingerprint = nil
		require.ErrorContains(t, ApplyMigration(config, nil), "changed since the plan")
		var value string
		require.NoError(t, db.QueryRow("SELECT old FROM country WHERE id = 3").Scan(&value))
		require.Equal(t, "x", value)
	})
	t.Run("online index on another table", func(t *testing.T) {
		const other = "CREATE TABLE other (id int);"
		_, config := savedDataPlan(t, countryBefore+other, countryAfter+other+"CREATE INDEX other_idx ON other(id);")
		require.Contains(t, config.Plan.ToSQL(plan.SQLFormatRaw), "CREATE INDEX CONCURRENTLY")
		groups := config.Plan.Groups
		require.Greater(t, len(groups), 1)
		for i, group := range groups {
			for _, step := range group.Steps {
				if step.Row != nil {
					require.Equal(t, len(groups)-1, i)
				}
			}
		}
		require.NoError(t, ApplyMigration(config, nil))
	})
}

// Pause at the first row statement, after the checks. A new foreign key must
// still wait, even when it references a table that would only be read so far.
func TestApplyDataHoldsLock(t *testing.T) {
	db, config := savedDataPlan(t, countryBefore, countryAfter)
	_, err := db.Exec("CREATE TABLE app.users(id int)")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	blocker, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer blocker.Rollback()
	_, err = blocker.Exec("SELECT pg_advisory_xact_lock(17)")
	require.NoError(t, err)
	first := &config.Plan.Groups[0].Steps[0]
	require.NotNil(t, first.Row)
	first.SQL = "SELECT pg_advisory_xact_lock(17);" + first.SQL
	done := make(chan error, 1)
	go func() { done <- ApplyMigration(config, nil) }()
	require.Eventually(t, func() bool {
		var waiting bool
		return db.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_locks WHERE locktype = 'advisory' AND objid = 17 AND NOT granted)").Scan(&waiting) == nil && waiting
	}, 10*time.Second, 10*time.Millisecond)
	_, err = db.ExecContext(ctx, "SET LOCAL lock_timeout = '200ms'; ALTER TABLE app.users ADD FOREIGN KEY(id) REFERENCES country ON DELETE CASCADE")
	require.True(t, util.IsLockNotAvailable(err), "concurrent ADD FOREIGN KEY: %v", err)
	require.NoError(t, blocker.Rollback())
	require.NoError(t, <-done)
}

// A sequence survives rollback and records the number of attempts. Both the
// earlier DDL and the row changes must be rolled back before the next try.
func TestApplyDataRetriesWholeTransaction(t *testing.T) {
	db, config := savedDataPlan(t, countryBefore, countryAfter)
	_, err := db.Exec("CREATE SEQUENCE app.attempts; CREATE TABLE app.blocked (id int)")
	require.NoError(t, err)
	blocker, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer blocker.Rollback()
	_, err = blocker.Exec("SELECT * FROM app.blocked")
	require.NoError(t, err)

	group := &config.Plan.Groups[0]
	group.Steps = append([]plan.Step{{
		SQL:                 "CREATE TABLE app.once_only (id int); SELECT nextval('app.attempts');",
		CanRunInTransaction: true,
	}}, group.Steps...)
	// Force a real lock timeout after the first attempt changed the rows.
	group.Steps = append(group.Steps, plan.Step{SQL: `DO $$ BEGIN
		IF currval('app.attempts') = 1 THEN
			LOCK TABLE app.blocked IN ACCESS EXCLUSIVE MODE;
		END IF;
	END $$;`, CanRunInTransaction: true})
	withLockRetryTuning(t, 2, time.Millisecond)
	config.LockTimeout = "100ms"
	require.NoError(t, ApplyMigration(config, nil))
	var attempts int
	require.NoError(t, db.QueryRow("SELECT last_value FROM app.attempts").Scan(&attempts))
	require.Equal(t, 2, attempts)
}

// The fingerprint and a schema step both read the old value. Apply waits for
// a writer, then must see the commit even if repeatable read is the default.
func TestApplyDataWaitsForWriter(t *testing.T) {
	db, config := savedDataPlan(t, countryBefore, countryAfter)
	_, err := db.Exec("ALTER DATABASE " + config.DB + " SET default_transaction_isolation = 'repeatable read'")
	require.NoError(t, err)
	group := &config.Plan.Groups[0]
	group.Steps = append([]plan.Step{{SQL: "SELECT name FROM country;"}}, group.Steps...)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	writer, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer writer.Rollback()
	_, err = writer.Exec("UPDATE country SET name = 'other' WHERE id = 1")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- ApplyMigration(config, nil) }()
	require.Eventually(t, func() bool {
		var waiting bool
		return db.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_locks WHERE relation = 'country'::regclass AND mode = 'ShareRowExclusiveLock' AND NOT granted)").Scan(&waiting) == nil && waiting
	}, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, writer.Commit())
	require.ErrorContains(t, <-done, "changed since the plan")
}

// The rows of a listed table are part of the fingerprint, so a stale plan
// stops before approval, also when it leaves the changed row alone.
func TestApplyDataFingerprint(t *testing.T) {
	const rows = countryTable + "INSERT INTO country VALUES (1, 'before', NULL), (2, 'same', NULL);"
	const desired = countryTable + "INSERT INTO country VALUES (1, 'after', NULL), (2, 'same', NULL);"
	for _, tt := range []struct{ name, mutate, projectConfig, want string }{
		{name: "row the plan leaves alone", mutate: "UPDATE country SET name = 'other' WHERE id = 2", want: "one of those rows changed after the plan was made"},
		{name: "apply without [data]", projectConfig: "[ignore]\ntables = ['hidden']\n", want: "the configuration that apply loaded lists no table under [data]"},
		{name: "apply ignores another column", projectConfig: "[data]\ntables = ['country']\nignore_columns = ['name']\n", want: "or when [data] is not what it was for the plan"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, config := savedDataPlan(t, rows, desired)
			if tt.mutate != "" {
				_, err := db.Exec(tt.mutate)
				require.NoError(t, err)
			}
			if tt.projectConfig != "" {
				require.NoError(t, os.WriteFile(config.ConfigFile, []byte(tt.projectConfig), 0644))
			}
			err := ApplyMigration(config, nil)
			require.ErrorContains(t, err, "schema fingerprint mismatch")
			require.ErrorContains(t, err, tt.want)
			var name string
			require.NoError(t, db.QueryRow("SELECT name FROM country WHERE id = 1").Scan(&name))
			require.Equal(t, "before", name)
		})
	}
}

// A plan passed in directly is held to its guards as well as a plan file.
func TestApplyDataRefusesPlanWithoutGuards(t *testing.T) {
	db, config := savedDataPlan(t, countryBefore, countryAfter)
	config.Plan.DataGuards = nil
	require.ErrorContains(t, ApplyMigration(config, nil), "missing or incomplete row guard")
	var count int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM country WHERE name <> 'after'").Scan(&count))
	require.Equal(t, 2, count)
}

// Explicit keys leave a sequence where it was, so the plan moves it past
// them. It never moves one back that is further already.
func TestApplyDataAdvancesSequences(t *testing.T) {
	for _, tt := range []struct {
		name, setup, column string // setup runs in both databases
		rows, mutate        string // mutate runs in the target only
		want                int    // the next id drawn
	}{
		{name: "identity", column: "GENERATED ALWAYS AS IDENTITY", rows: "(1), (4)", want: 5},
		{name: "one row", column: "GENERATED BY DEFAULT AS IDENTITY", rows: "(1)", want: 2},
		{name: "already further", column: "GENERATED ALWAYS AS IDENTITY", rows: "(1), (4)", mutate: "SELECT setval('country_id_seq', 50)", want: 51},
		{name: "restarted further", column: "GENERATED ALWAYS AS IDENTITY", rows: "(1), (4)", mutate: "ALTER TABLE country ALTER COLUMN id RESTART WITH 50", want: 50},
		{name: "restarted behind", column: "GENERATED ALWAYS AS IDENTITY", rows: "(1), (4)", mutate: "ALTER TABLE country ALTER COLUMN id RESTART WITH 2", want: 5},
		{name: "wide steps", column: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY 10)", rows: "(1), (4)", want: 14},
		{name: "near the bound", column: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY 5 MAXVALUE 10)", rows: "(1), (5)", mutate: "SELECT setval('country_id_seq', 4)", want: 10},
		{name: "used near the bound", column: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY 5 MAXVALUE 14)", rows: "(9)", mutate: "SELECT setval('country_id_seq', 8)", want: 14},
		{name: "descending restarted further", column: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY -1)", rows: "(-1), (-4)", mutate: "ALTER TABLE country ALTER COLUMN id RESTART WITH -50", want: -50},
		{name: "restarted below the start", column: "GENERATED ALWAYS AS IDENTITY (START WITH 100)", rows: "(1), (4)", mutate: "ALTER TABLE country ALTER COLUMN id RESTART WITH 4", want: 5},
		{name: "restarted at the bound", column: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY 5 MAXVALUE 10)", rows: "(8)", mutate: "ALTER TABLE country ALTER COLUMN id RESTART WITH 10", want: 10},
		{name: "beyond the type of the sequence", setup: "CREATE SEQUENCE ids AS smallint;", column: "DEFAULT nextval('ids')", rows: "(7), (40000)", want: 8},
		{name: "below the start", column: "GENERATED ALWAYS AS IDENTITY (START WITH 100)", rows: "(1), (4)", want: 100},
		{name: "descending", column: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY -1)", rows: "(-1), (-4)", want: -5},
		{name: "out of bounds", column: "GENERATED ALWAYS AS IDENTITY (MAXVALUE 10)", rows: "(3), (99)", want: 4},
		{name: "own sequence", setup: `CREATE SEQUENCE "Id's" START WITH 2;`, column: `DEFAULT nextval('"Id''s"')`, rows: "(1), (7)", want: 8},
		{name: "bigint sequence on integer", setup: "CREATE SEQUENCE ids AS bigint;", column: "DEFAULT nextval('ids')", rows: "(7)", want: 8},
	} {
		t.Run(tt.name, func(t *testing.T) {
			table := tt.setup + "CREATE TABLE country (id int " + tt.column + " PRIMARY KEY, note text);"
			insert := "INSERT INTO country (id) OVERRIDING SYSTEM VALUE VALUES " + tt.rows + ";"
			db, config := savedDataPlan(t, table+tt.mutate, table+insert)
			require.NoError(t, ApplyMigration(config, nil))
			var id int
			require.NoError(t, db.QueryRow("INSERT INTO country (note) VALUES ('app') RETURNING id").Scan(&id))
			require.Equal(t, tt.want, id)
		})
	}

	t.Run("new table with serial", func(t *testing.T) {
		db, config := savedDataPlan(t, "", "CREATE TABLE country (id serial PRIMARY KEY, note text); INSERT INTO country VALUES (1, NULL), (2, NULL);")
		require.NoError(t, ApplyMigration(config, nil))
		var id int
		require.NoError(t, db.QueryRow("INSERT INTO country DEFAULT VALUES RETURNING id").Scan(&id))
		require.Equal(t, 3, id)
	})
}
