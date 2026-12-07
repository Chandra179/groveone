package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"groveone/server/store"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	targets := []struct {
		db  store.Database
		env string
		dsn string
	}{
		{db: store.InventoryDB, env: "POSTGRES_MIGRATION_DSN"},
		{db: store.OrdersDB, env: "ORDER_POSTGRES_MIGRATION_DSN"},
	}
	for i := range targets {
		target := &targets[i]
		target.dsn = os.Getenv(target.env)
		if err := store.ValidatePostgresDSN(target.dsn); err != nil {
			return fmt.Errorf("%s: %w", target.env, err)
		}
		u, _ := url.Parse(target.dsn)
		if strings.HasSuffix(strings.Split(u.Hostname(), ".")[0], "-pooler") {
			return fmt.Errorf("%s must use a direct connection", target.env)
		}
	}
	for _, target := range targets {
		db, err := store.NewPostgres(ctx, target.dsn)
		if err != nil {
			return fmt.Errorf("open %s database: %w", target.db, err)
		}
		err = store.Migrate(ctx, db, target.db)
		_ = db.Close()
		if err != nil {
			return fmt.Errorf("migrate %s database: %w", target.db, err)
		}
		fmt.Printf("%s schema is up to date\n", target.db)
	}
	return nil
}
