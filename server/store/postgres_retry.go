package store

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// RetryPostgresTransaction retries only operations PostgreSQL has rolled back.
// Do not wrap calls that perform non-idempotent external side effects.
func RetryPostgresTransaction(ctx context.Context, operation func() error) error {
	retryUntil := time.Now().Add(2 * time.Second)
	delay := 5 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := operation()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (pgErr.Code != "40001" && pgErr.Code != "40P01") || time.Now().After(retryUntil) {
			return err
		}
		timer := time.NewTimer(delay + rand.N(delay))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay = min(delay*2, 50*time.Millisecond)
	}
}
