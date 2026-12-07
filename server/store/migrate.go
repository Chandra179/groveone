package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
)

//go:embed migrations/inventory.sql
var inventorySchema string

//go:embed migrations/orders.sql
var ordersSchema string

type Database string

const (
	InventoryDB Database = "inventory"
	OrdersDB    Database = "orders"
)

// Migrate applies the next schema versions atomically. Use a direct URL and
// a role with DDL permissions. Application start never applies migrations.
func Migrate(ctx context.Context, db *sql.DB, target Database) error {
	var steps []string
	switch target {
	case InventoryDB:
		steps = []string{inventorySchema}
	case OrdersDB:
		steps = []string{ordersSchema}
	default:
		return fmt.Errorf("unknown schema %q", target)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize migrations in the same database; separate endpoints do not
	// share locks. Reading the version after taking the lock handles retries.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(24730138327981)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS groveone_schema_versions (
        component TEXT PRIMARY KEY, version INTEGER NOT NULL CHECK (version >= 0)
    )`); err != nil {
		return err
	}
	var current int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT version FROM groveone_schema_versions WHERE component = $1), 0)`, string(target)).Scan(&current); err != nil {
		return err
	}
	if current > len(steps) {
		return fmt.Errorf("%s schema version %d is newer than this build", target, current)
	}
	for version := current; version < len(steps); version++ {
		if _, err := tx.ExecContext(ctx, steps[version]); err != nil {
			return fmt.Errorf("apply %s schema v%d: %w", target, version+1, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO groveone_schema_versions (component, version)
            VALUES ($1, $2) ON CONFLICT (component) DO UPDATE SET version = EXCLUDED.version`, string(target), version+1); err != nil {
			return err
		}
	}
	return tx.Commit()
}
