package util

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestLockRetry(t *testing.T) {
	attempts, backoff := LockRetryMaxAttempts, LockRetryInitialBackoff
	LockRetryMaxAttempts, LockRetryInitialBackoff = 3, time.Millisecond
	t.Cleanup(func() { LockRetryMaxAttempts, LockRetryInitialBackoff = attempts, backoff })

	lockTimeout := fmt.Errorf("table details: %w", &pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"})
	run := func(retry LockRetry, failures int, failure error) (int, string, error) {
		calls := 0
		var progress strings.Builder
		err := retry.Do(context.Background(), &progress, func() error {
			calls++
			if calls <= failures {
				return failure
			}
			return nil
		})
		return calls, progress.String(), err
	}

	// No lock timeout, no retry: the statement would wait instead of failing.
	require.Equal(t, LockRetry{}, LockRetryFor(""))
	calls, _, err := run(LockRetryFor(""), 1, lockTimeout)
	require.Equal(t, 1, calls)
	require.ErrorIs(t, err, lockTimeout)

	calls, progress, err := run(LockRetryFor("5s"), 2, lockTimeout)
	require.NoError(t, err)
	require.Equal(t, 3, calls)
	require.Equal(t, "  Lock not available, retrying in 1ms (retry 1/2)...\n  Lock not available, retrying in 2ms (retry 2/2)...\n", progress)

	calls, _, err = run(LockRetryFor("5s"), 5, lockTimeout)
	require.Equal(t, 3, calls)
	require.True(t, IsLockNotAvailable(err))

	// Any other error is returned at once.
	other := errors.New("permission denied")
	calls, progress, err = run(LockRetryFor("5s"), 1, other)
	require.Equal(t, 1, calls)
	require.Empty(t, progress)
	require.ErrorIs(t, err, other)

	// A nil writer keeps the retries quiet.
	require.NoError(t, LockRetryFor("5s").Do(context.Background(), nil, func() error { return nil }))
}
