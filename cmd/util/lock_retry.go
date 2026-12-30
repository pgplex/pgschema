package util

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// lockNotAvailableSQLState is the PostgreSQL SQLSTATE code raised when a
// statement fails to acquire a lock within lock_timeout.
const lockNotAvailableSQLState = "55P03"

// Lock timeout retries are automatic and not user-configurable: whenever
// --lock-timeout is set, a read or a group of statements that fails with a
// lock timeout is retried with exponential backoff up to LockRetryMaxAttempts
// times. These are declared as vars rather than consts purely so tests can
// shrink them for fast execution; production code never overrides them.
var (
	LockRetryMaxAttempts    = 3
	LockRetryInitialBackoff = 1 * time.Second
)

const lockRetryMaxBackoff = 30 * time.Second

// LockRetry controls retries of work that fails because it could not acquire a
// lock before lock_timeout expired (SQLSTATE 55P03). The zero value does not
// retry.
type LockRetry struct {
	MaxRetries int           // Number of additional attempts after the first failure
	Backoff    time.Duration // Initial wait before the first retry; doubles after each subsequent retry
}

// LockRetryFor returns the retries that go with a lock timeout. Without one
// there are none: a blocked statement then waits instead of failing with a
// retryable error.
func LockRetryFor(lockTimeout string) LockRetry {
	if lockTimeout == "" {
		return LockRetry{}
	}
	// LockRetryMaxAttempts counts the first attempt too
	return LockRetry{MaxRetries: max(LockRetryMaxAttempts-1, 0), Backoff: LockRetryInitialBackoff}
}

// Do runs run again after each lock timeout. run must leave nothing behind
// when it fails: an explicit transaction has to roll back before it returns.
// Each retry is reported on progress, unless that is nil.
func (retry LockRetry) Do(ctx context.Context, progress io.Writer, run func() error) error {
	backoff := retry.Backoff

	for attempt := 0; ; attempt++ {
		err := run()
		if err == nil || !IsLockNotAvailable(err) || attempt >= retry.MaxRetries {
			return err
		}

		if progress != nil {
			fmt.Fprintf(progress, "  Lock not available, retrying in %s (retry %d/%d)...\n", backoff, attempt+1, retry.MaxRetries)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		backoff *= 2
		if backoff > lockRetryMaxBackoff {
			backoff = lockRetryMaxBackoff
		}
	}
}

// IsLockNotAvailable reports whether err is a PostgreSQL error raised because
// a statement could not acquire a lock within lock_timeout.
func IsLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == lockNotAvailableSQLState
}
