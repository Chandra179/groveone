// Package testpg gives each database test a fresh isolated PostgreSQL schema.
package testpg

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"groveone/server/store"
)

type Fixture struct {
	DB  *sql.DB
	DSN string
}

func Open(tb testing.TB, components ...store.Database) Fixture {
	tb.Helper()
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		tb.Skip("set TEST_POSTGRES_DSN to an application-independent PostgreSQL test database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := store.NewPostgres(ctx, dsn)
	if err != nil {
		tb.Fatalf("open test PostgreSQL: %v", err)
	}
	// Construct the identifier ourselves. Never use a name from the DSN.
	schema := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		_ = admin.Close()
		tb.Fatalf("create isolated test schema: %v", err)
	}
	tb.Cleanup(func() {
		defer func() { _ = admin.Close() }()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			tb.Errorf("drop isolated test schema: %v", err)
		}
	})
	u, _ := url.Parse(dsn)
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	dsn = u.String()
	db, err := store.NewPostgres(ctx, dsn)
	if err != nil {
		tb.Fatalf("open isolated test schema: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	for _, component := range components {
		if err := store.Migrate(ctx, db, component); err != nil {
			tb.Fatalf("migrate %s test schema: %v", component, err)
		}
	}
	return Fixture{DB: db, DSN: dsn}
}
