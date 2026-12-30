package apply

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestApplyCommand_TransactionRollback verifies that a transaction group is
// applied as a whole: when a statement in it fails, the statements before it are
// rolled back. The failing statement, a foreign key to a table that does not
// exist, is added to a valid plan.
func TestApplyCommand_TransactionRollback(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);
		INSERT INTO users (name) VALUES ('Alice'), ('Bob');
	`)

	migrationPlan := planFile(t, db, "public", writeSchemaFile(t, `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			status VARCHAR(50) DEFAULT 'active'
		);

		CREATE TABLE posts (
			id SERIAL PRIMARY KEY,
			title VARCHAR(255) NOT NULL,
			user_id INTEGER REFERENCES users(id)
		);

		CREATE TABLE products (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			user_id INTEGER REFERENCES users(id)
		);
	`))
	requireContainsAll(t, migrationPlan.ToSQL(plan.SQLFormatRaw),
		"ALTER TABLE users ADD COLUMN email",
		"ALTER TABLE users ADD COLUMN status",
		"CREATE TABLE IF NOT EXISTS posts",
		"CREATE TABLE IF NOT EXISTS products",
	)

	require.NotEmpty(t, migrationPlan.Groups)
	lastGroup := &migrationPlan.Groups[len(migrationPlan.Groups)-1]
	lastGroup.Steps = append(lastGroup.Steps, plan.Step{
		SQL:       "ALTER TABLE products ADD CONSTRAINT products_invalid_fk FOREIGN KEY (user_id) REFERENCES nonexistent_users (id);",
		Type:      "table",
		Operation: "alter",
		Path:      "public.products",
	})
	require.ErrorContains(t, applyPlanTo(db, migrationPlan), "nonexistent_users")

	// The database is exactly as it was.
	require.Equal(t, []string{"id", "name"}, db.Columns(t, "public", "users"))
	require.Equal(t, 1, db.Count(t, `
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`))
}

// TestApplyCommand_CreateIndexConcurrently verifies that a plan can mix CREATE
// INDEX CONCURRENTLY, which PostgreSQL refuses inside a transaction block, with
// transactional DDL.
func TestApplyCommand_CreateIndexConcurrently(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);
		INSERT INTO users (name) VALUES ('Alice'), ('Bob'), ('Charlie');
	`)

	migrationPlan := planFile(t, db, "public", writeSchemaFile(t, `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);

		CREATE INDEX idx_users_email ON public.users USING btree (email);
		CREATE INDEX idx_users_created_at ON public.users USING btree (created_at);

		CREATE TABLE products (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			price DECIMAL(10, 2)
		);
	`))
	requireContainsAll(t, migrationPlan.ToSQL(plan.SQLFormatRaw),
		"ALTER TABLE users ADD COLUMN email",
		"ALTER TABLE users ADD COLUMN created_at",
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_email",
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_created_at",
		"CREATE TABLE IF NOT EXISTS products",
	)
	require.NoError(t, applyPlanTo(db, migrationPlan))

	require.Equal(t, []string{"id", "name", "email", "created_at"}, db.Columns(t, "public", "users"))
	require.Equal(t, []string{"id", "name", "price"}, db.Columns(t, "public", "products"))
	require.Equal(t, 2, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE tablename = 'users' AND indexname LIKE 'idx_users_%'"))
	db.Exec(t, "INSERT INTO users (name, email, created_at) VALUES ('Test User', 'test@example.com', NOW())")
}

// TestApplyCommand_WithPlanFile runs apply --plan on a saved plan, as a pipeline
// does that plans and applies in separate stages. The plan database settings in
// the environment are for apply --file: here they are not even validated.
func TestApplyCommand_WithPlanFile(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)")

	migrationPlan := planFile(t, db, "public", writeSchemaFile(t, `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);

		CREATE INDEX idx_users_email ON public.users USING btree (email);

		CREATE TABLE products (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			price DECIMAL(10, 2)
		);
	`))
	planJSON, err := migrationPlan.ToJSON()
	require.NoError(t, err)

	// Only the concurrent index build needs to run outside a transaction.
	// Its wait directive has its own group but permits a transaction.
	loaded, err := plan.FromJSON([]byte(planJSON))
	require.NoError(t, err)
	var nonTransactional []string
	for _, group := range loaded.Groups {
		for _, step := range group.Steps {
			if !step.CanRunInTransaction {
				nonTransactional = append(nonTransactional, step.SQL)
			}
		}
	}
	require.Len(t, nonTransactional, 1)
	require.Contains(t, nonTransactional[0], "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_email")

	file := filepath.Join(t.TempDir(), "plan.json")
	require.NoError(t, os.WriteFile(file, []byte(planJSON), 0644))

	t.Setenv("PGSCHEMA_PLAN_HOST", "invalid-host-that-does-not-exist")
	t.Setenv("PGSCHEMA_PLAN_DB", "") // required with a plan host
	testutil.ResetFlags(t, ApplyCmd.Flags())
	ApplyCmd.SetArgs([]string{
		"--host", db.Host, "--port", strconv.Itoa(db.Port), "--db", db.Name, "--user", db.User, "--password", db.Password,
		"--plan", file, "--auto-approve",
	})
	require.NoError(t, ApplyCmd.Execute())

	require.Equal(t, []string{"id", "name", "email", "created_at"}, db.Columns(t, "public", "users"))
	require.Equal(t, []string{"id", "name", "price"}, db.Columns(t, "public", "products"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE tablename = 'users' AND indexname = 'idx_users_email'"))
}

// TestApplyCommand_FingerprintMismatch verifies that apply refuses a plan when
// the schema has changed since the plan was made.
func TestApplyCommand_FingerprintMismatch(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE TABLE users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)")

	migrationPlan := planFile(t, db, "public", writeSchemaFile(t, `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255)
		);
	`))
	require.NotNil(t, migrationPlan.SourceFingerprint)
	require.Contains(t, migrationPlan.ToSQL(plan.SQLFormatRaw), "ALTER TABLE users ADD COLUMN email")

	db.Exec(t, "ALTER TABLE users ADD COLUMN phone VARCHAR(20)")
	require.ErrorContains(t, applyPlanTo(db, migrationPlan), "schema fingerprint mismatch")
	require.Equal(t, []string{"id", "name", "phone"}, db.Columns(t, "public", "users"))
}

// TestApplyCommand_WaitDirective verifies that apply waits for a concurrent
// index build to finish. The table has enough rows for the build to take a while.
func TestApplyCommand_WaitDirective(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	const table = `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			status VARCHAR(50) DEFAULT 'active'
		);
	`
	db.Exec(t, table+`
		INSERT INTO users (name, email, status)
		SELECT
			'User ' || i,
			'user' || i || '@example.com',
			CASE WHEN i % 3 = 0 THEN 'inactive' ELSE 'active' END
		FROM generate_series(1, 50000) i;
	`)

	migrationPlan := planFile(t, db, "public", writeSchemaFile(t, table+"CREATE INDEX idx_users_email_status ON users (email, status);"))
	waits := 0
	for _, group := range migrationPlan.Groups {
		for _, step := range group.Steps {
			if step.Directive != nil && step.Directive.Type == "wait" {
				waits++
			}
		}
	}
	require.Equal(t, 1, waits, "the plan should wait for the index")

	require.NoError(t, applyPlanTo(db, migrationPlan))
	require.Equal(t, 1, db.Count(t, `
		SELECT count(*) FROM pg_class c JOIN pg_index i ON c.oid = i.indexrelid
		WHERE c.relname = 'idx_users_email_status' AND i.indisvalid`))
}

// TestApplyCommand_WithExternalPlanDatabase tests that apply --file works with an
// external plan database.
func TestApplyCommand_WithExternalPlanDatabase(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	planHost, planPort, planDatabase, planUser, planPassword := sharedEmbeddedPG.GetConnectionDetails()

	config := configFor(db, "public")
	config.File = writeSchemaFile(t, `
CREATE TABLE departments (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_departments_name ON departments(name);

CREATE TABLE employees (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    department_id INTEGER REFERENCES departments(id),
    hired_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
`)
	provider, err := planCmd.CreateDesiredStateProvider(&planCmd.PlanConfig{
		Host: db.Host, Port: db.Port, DB: db.Name, User: db.User, Password: db.Password,
		Schema: "public", File: config.File, ApplicationName: "pgschema",
		PlanDBHost: planHost, PlanDBPort: planPort, PlanDBDatabase: planDatabase, PlanDBUser: planUser, PlanDBPassword: planPassword,
	})
	require.NoError(t, err)
	defer provider.Stop()
	require.IsType(t, &postgres.ExternalDatabase{}, provider)

	require.NoError(t, ApplyMigration(config, provider))
	require.Equal(t, []string{"id", "name", "created_at"}, db.Columns(t, "public", "departments"))
	require.Equal(t, []string{"id", "name", "department_id", "hired_at"}, db.Columns(t, "public", "employees"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'idx_departments_name'"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM pg_constraint WHERE conrelid = 'public.employees'::regclass AND contype = 'f'"))
}

// withLockRetryTuning shrinks the package-level lock retry defaults for the
// duration of a test so integration tests don't have to wait out the real
// production backoff schedule (up to 30 seconds between retries).
func withLockRetryTuning(t *testing.T, maxAttempts int, initialBackoff time.Duration) {
	t.Helper()
	origMaxAttempts := util.LockRetryMaxAttempts
	origInitialBackoff := util.LockRetryInitialBackoff
	util.LockRetryMaxAttempts = maxAttempts
	util.LockRetryInitialBackoff = initialBackoff
	t.Cleanup(func() {
		util.LockRetryMaxAttempts = origMaxAttempts
		util.LockRetryInitialBackoff = origInitialBackoff
	})
}

// lockedItems creates the table items, plans the change to desired, and then
// opens a transaction that runs lock, which has to conflict with that change.
// The transaction ends when the test does, unless release is called before.
func lockedItems(t *testing.T, desired, lock string) (db *testutil.Database, p *plan.Plan, release func() error) {
	t.Helper()
	db = sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE TABLE items (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)")
	p = planFile(t, db, "public", writeSchemaFile(t, desired))

	blocker, err := util.Connect(&util.ConnectionConfig{
		Host: db.Host, Port: db.Port, Database: db.Name, User: db.User, Password: db.Password,
		SSLMode: "prefer", ApplicationName: "pgschema-test-blocker",
	})
	require.NoError(t, err)
	t.Cleanup(func() { blocker.Close() })
	tx, err := blocker.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { tx.Rollback() })
	_, err = tx.Exec(lock)
	require.NoError(t, err)
	return db, p, tx.Commit
}

const itemsWithPrice = `
	CREATE TABLE items (
		id SERIAL PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		price DECIMAL(10, 2)
	);
`

// TestApplyCommand_LockTimeoutRetrySucceeds verifies that a statement blocked
// by a lock held by another session eventually succeeds once the automatic
// lock-timeout retry (exponential backoff, enabled whenever --lock-timeout is
// set) gives it enough attempts to outlast the blocker, per the zero-downtime
// migration pattern of a short --lock-timeout combined with retries (see
// https://github.com/pgplex/pgschema/issues/557).
func TestApplyCommand_LockTimeoutRetrySucceeds(t *testing.T) {
	withLockRetryTuning(t, 10, 100*time.Millisecond)
	// A transactional column name containing "concurrently" must not suppress retries.
	desired := strings.Replace(itemsWithPrice, "price", "price_updated_concurrently", 1)
	db, migrationPlan, release := lockedItems(t, desired, "SELECT * FROM items")
	require.Contains(t, migrationPlan.ToSQL(plan.SQLFormatRaw), "ALTER TABLE items ADD COLUMN price_updated_concurrently")

	// Release the lock partway through the retry budget so the first attempt
	// (and possibly a few retries) fail, but a later retry succeeds.
	go func() {
		time.Sleep(700 * time.Millisecond)
		_ = release()
	}()

	config := configFor(db, "public")
	config.Plan, config.LockTimeout = migrationPlan, "200ms"
	require.NoError(t, ApplyMigration(config, nil), "apply should retry past the lock timeout and eventually succeed")
	assert.Contains(t, db.Columns(t, "public", "items"), "price_updated_concurrently")
}

// TestApplyCommand_LockTimeoutRetryExhausted verifies that once the automatic
// retries are exhausted without acquiring the lock, ApplyMigration surfaces
// the lock timeout error and does not apply any change.
func TestApplyCommand_LockTimeoutRetryExhausted(t *testing.T) {
	withLockRetryTuning(t, 2, 50*time.Millisecond)
	db, migrationPlan, _ := lockedItems(t, itemsWithPrice, "SELECT * FROM items")

	config := configFor(db, "public")
	config.Plan, config.LockTimeout = migrationPlan, "150ms"
	require.ErrorContains(t, ApplyMigration(config, nil), "lock timeout")
	assert.NotContains(t, db.Columns(t, "public", "items"), "price")
}

// TestApplyCommand_LockTimeoutRetryNotAppliedToConcurrentIndex verifies that
// lock-timeout retries are NOT applied to statements executed individually
// outside a transaction, such as CREATE INDEX CONCURRENTLY. Those statements
// run with "IF NOT EXISTS", so blindly retrying after a partial failure could
// silently skip rebuilding a leftover invalid index instead of surfacing the
// failure. The apply should fail after a single lock-timeout attempt rather
// than retrying.
func TestApplyCommand_LockTimeoutRetryNotAppliedToConcurrentIndex(t *testing.T) {
	// A large backoff: if this statement were mistakenly retried, the test
	// would blow past the elapsed-time assertion below instead of passing
	// vacuously.
	withLockRetryTuning(t, 5, 5*time.Second)
	db, migrationPlan, _ := lockedItems(t, `
		CREATE TABLE items (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);

		CREATE INDEX idx_items_name ON public.items USING btree (name);
	`, "LOCK TABLE items IN SHARE UPDATE EXCLUSIVE MODE")
	require.Contains(t, migrationPlan.ToSQL(plan.SQLFormatRaw), "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_items_name")

	config := configFor(db, "public")
	config.Plan, config.LockTimeout = migrationPlan, "150ms"
	start := time.Now()
	err := ApplyMigration(config, nil)
	elapsed := time.Since(start)
	require.ErrorContains(t, err, "lock timeout")
	assert.Less(t, elapsed, 1*time.Second, "apply should fail after a single lock-timeout attempt, not after waiting out any retry-interval")
}

// TestApplyCommand_LostSessionFails verifies that apply stops when its database
// session is lost partway through. Reconnecting would drop the search_path set
// at the start, so later unqualified DDL would land in public instead of the
// target schema (https://github.com/pgplex/pgschema/issues/768).
func TestApplyCommand_LostSessionFails(t *testing.T) {
	const appName = "pgschema-test-lost-session"

	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE SCHEMA lost_session")

	// The wait completes only once the marker exists, and the marker is created
	// only after apply's session is terminated, so apply always has to use the
	// lost session again before it can reach the second group.
	migrationPlan := &plan.Plan{Groups: []plan.ExecutionGroup{
		{Steps: []plan.Step{{
			SQL:       "SELECT to_regclass('public.lost_session_marker') IS NOT NULL AS done",
			Directive: &plan.Directive{Type: "wait", Message: "waiting for marker"},
		}}},
		{Steps: []plan.Step{{
			SQL:       "CREATE TABLE lost_session_items (id integer)",
			Type:      "table",
			Operation: "create",
			Path:      "lost_session.lost_session_items",
		}}},
	}}

	applyErr := make(chan error, 1)
	go func() {
		config := configFor(db, "lost_session")
		config.Plan, config.ApplicationName = migrationPlan, appName
		applyErr <- ApplyMigration(config, nil)
	}()

	// Terminate the session once it has run the wait query.
	require.Eventually(t, func() bool {
		var terminated int
		err := db.Conn.QueryRow(`
			SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
			WHERE application_name = $1 AND state = 'idle' AND query LIKE '%lost_session_marker%'
		`, appName).Scan(&terminated)
		return err == nil && terminated == 1
	}, 10*time.Second, 20*time.Millisecond, "should terminate apply's session")

	db.Exec(t, "CREATE TABLE public.lost_session_marker ()")

	select {
	case err := <-applyErr:
		assert.Error(t, err, "apply should fail when its session is lost")
	case <-time.After(30 * time.Second):
		t.Fatal("apply did not return after its session was lost")
	}

	assert.Zero(t, db.Count(t, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = 'lost_session_items'"),
		"table must not be created in public")
}
