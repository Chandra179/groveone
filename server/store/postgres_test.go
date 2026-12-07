package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestValidatePostgresDSN(t *testing.T) {
	cases := []struct {
		dsn string
		ok  bool
	}{
		{"postgresql://user@db.example/inventory?sslmode=require", true},
		{"postgresql://user@db.example/inventory?sslmode=verify-full&channel_binding=require", true},
		{"postgresql://user@127.0.0.1/inventory?sslmode=disable", true},
		{"postgresql://user@db.example/inventory?sslmode=disable", false},
		{"postgresql://user@db.example/inventory", false},
		{"postgresql://user@localhost/inventory?sslmode=disable&host=db.example", false},
		{"postgresql://user@db.example/inventory?sslmode=require&sslmode=disable", false},
		{"/data/inventory.db", false},
		{"", false},
	}
	for i, tc := range cases {
		if got := ValidatePostgresDSN(tc.dsn) == nil; got != tc.ok {
			t.Errorf("case %d: accepted = %v, want %v", i, got, tc.ok)
		}
	}
}

func TestRetryPostgresTransaction(t *testing.T) {
	for _, code := range []string{"40001", "40P01", "23505", "08006"} {
		t.Run(code, func(t *testing.T) {
			attempts := 0
			err := RetryPostgresTransaction(t.Context(), func() error {
				attempts++
				if attempts == 1 {
					return fmt.Errorf("wrapped operation: %w", &pgconn.PgError{Code: code})
				}
				return nil
			})
			retryable := code == "40001" || code == "40P01"
			if retryable && (attempts != 2 || err != nil) || !retryable && (attempts != 1 || err == nil) {
				t.Fatalf("attempts=%d err=%v", attempts, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := RetryPostgresTransaction(ctx, func() error {
		t.Fatal("started canceled transaction")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
}
