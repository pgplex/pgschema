package cmd

import (
	"testing"
	"time"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/stretchr/testify/require"
)

// lockedOrders creates a table and a saved plan that adds a column to it, then
// takes the lock a concurrent ALTER TABLE holds. Reading the table's details
// waits for that lock. It is released after held, so that a command that
// ignores its lock timeout ends the test instead of hanging it.
func lockedOrders(t *testing.T, db *targetDB, held time.Duration) {
	t.Helper()
	db.Exec(t, "CREATE TABLE lock_orders (id serial PRIMARY KEY, note text)")
	t.Cleanup(func() { _, _ = db.Conn.Exec("DROP TABLE IF EXISTS lock_orders") })
	writeFile(t, "schema.sql", "CREATE TABLE lock_orders (id serial PRIMARY KEY, note text, extra integer);\n")
	_, err := db.cli(t, "plan", "--schema", "public", "--file", "schema.sql", "--output-json", "plan.json")
	require.NoError(t, err)

	tx, err := db.Conn.Begin()
	require.NoError(t, err)
	_, err = tx.Exec("LOCK TABLE lock_orders IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)
	timer := time.AfterFunc(held, func() { _ = tx.Rollback() })
	t.Cleanup(func() {
		timer.Stop()
		_ = tx.Rollback()
	})
}

func tuneLockRetry(t *testing.T, attempts int, backoff time.Duration) {
	t.Helper()
	originalAttempts, originalBackoff := util.LockRetryMaxAttempts, util.LockRetryInitialBackoff
	util.LockRetryMaxAttempts, util.LockRetryInitialBackoff = attempts, backoff
	t.Cleanup(func() { util.LockRetryMaxAttempts, util.LockRetryInitialBackoff = originalAttempts, originalBackoff })
}

// Every command reads the target before anything else, and that read waits
// for another session's exclusive lock. --lock-timeout bounds the wait, also
// for the reads apply does before it executes the plan.
func TestLockTimeout_Reads(t *testing.T) {
	db := newTargetDB(t)
	tuneLockRetry(t, 2, 10*time.Millisecond)
	lockedOrders(t, db, 20*time.Second)
	for _, command := range [][]string{
		{"plan", "--file", "schema.sql"},
		{"dump"},
		{"apply", "--file", "schema.sql", "--auto-approve"},
		{"apply", "--plan", "plan.json", "--auto-approve"},
	} {
		start := time.Now()
		_, err := db.cli(t, command[0], append(command[1:], "--schema", "public", "--lock-timeout", "300ms")...)
		require.ErrorContains(t, err, "lock timeout", "%v", command)
		require.Less(t, time.Since(start), 10*time.Second, "%v", command)
	}
}

// A blocked read is retried like a blocked group of statements, so a short
// timeout outlasts a lock that is released soon after.
func TestLockTimeout_ReadRetries(t *testing.T) {
	db := newTargetDB(t)
	tuneLockRetry(t, 20, 100*time.Millisecond)
	lockedOrders(t, db, 700*time.Millisecond)
	out, err := db.cli(t, "plan", "--schema", "public", "--file", "schema.sql", "--lock-timeout", "200ms")
	require.NoError(t, err)
	require.Contains(t, out, "ALTER TABLE lock_orders ADD COLUMN extra integer;")
}

// PostgreSQL validates the value, before any other statement runs.
func TestLockTimeout_InvalidValue(t *testing.T) {
	db := newTargetDB(t)
	writeFile(t, "schema.sql", "")
	for _, command := range [][]string{{"plan", "--file", "schema.sql"}, {"dump"}, {"apply", "--file", "schema.sql", "--auto-approve"}} {
		_, err := db.cli(t, command[0], append(command[1:], "--schema", "public", "--lock-timeout", "soon")...)
		require.ErrorContains(t, err, `invalid value for parameter "lock_timeout"`, "%v", command)
	}
}
