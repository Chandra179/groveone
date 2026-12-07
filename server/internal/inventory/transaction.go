package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"groveone/server/store"
)

func (d *dependencies) runWriteTransactionWithRetry(ctx context.Context, apply func(*sql.Tx) error) error {
	return store.RetryPostgresTransaction(ctx, func() error { return d.runWriteTransaction(ctx, apply) })
}

func (d *dependencies) runWriteTransaction(ctx context.Context, apply func(*sql.Tx) error) error {
	tx, err := d.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin inventory transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := apply(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit inventory transaction: %w", err)
	}
	return nil
}

func insertOutboxEvent(ctx context.Context, tx *sql.Tx, id, orderID, kind string, createdAt time.Time, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode %s event: %w", kind, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO inventory_outbox (event_id, order_id, event_type, payload, created_at)
		VALUES ($1, $2, $3, $4, $5)`, id, orderID, kind, string(payload), createdAt.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("insert %s event: %w", kind, err)
	}
	return nil
}
