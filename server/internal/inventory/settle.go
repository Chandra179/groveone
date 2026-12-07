package inventory

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type inventoryResult struct {
	OccurredAt time.Time `json:"occurred_at"`
	EventID    string    `json:"event_id"`
	OrderID    string    `json:"order_id"`
	State      holdState `json:"state"`
}

// Commit makes the order's reserved stock permanently unavailable.
func (d *dependencies) Commit(ctx context.Context, orderID string) error {
	return d.settleOrderHolds(ctx, orderID, holdCommitted, eventInventoryCommitted)
}

// Release restores availability after the caller decides to release the order's holds.
func (d *dependencies) Release(ctx context.Context, orderID string) error {
	return d.settleOrderHolds(ctx, orderID, holdReleased, eventInventoryReleased)
}

func (d *dependencies) settleOrderHolds(ctx context.Context, orderID string, state holdState, eventType string) error {
	return d.runWriteTransactionWithRetry(ctx, func(tx *sql.Tx) error {
		var bucketHolds int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM bucket_holds WHERE order_id = $1`,
			orderID).Scan(&bucketHolds); err != nil {
			return fmt.Errorf("count bucket holds: %w", err)
		}
		if bucketHolds > 0 {
			return settleBucketHolds(ctx, tx, orderID, state, eventType)
		}

		result, err := tx.ExecContext(ctx, `UPDATE inventory_holds SET state = $1
			WHERE order_id = $2 AND state = $3`, state, orderID, holdReserved)
		if err != nil {
			return fmt.Errorf("transition holds: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("read hold transition result: %w", err)
		}

		var total, settled int64
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN state = $1 THEN 1 END)
			FROM inventory_holds WHERE order_id = $2`, state, orderID).Scan(&total, &settled)
		if err != nil {
			return fmt.Errorf("read hold states: %w", err)
		}
		switch {
		case total == 0:
			return ErrReservationNotFound
		case changed == 0 && settled == total:
			return nil
		case changed != total:
			return ErrSettlementConflict
		}

		if state == holdReleased {
			result, err := tx.ExecContext(ctx, `UPDATE inventory_stock SET available = available + hold.quantity
				FROM inventory_holds AS hold WHERE hold.order_id = $1 AND hold.sku = inventory_stock.sku`, orderID)
			if err != nil {
				return fmt.Errorf("restore stock: %w", err)
			}
			restored, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("read restored stock count: %w", err)
			}
			if restored != total {
				return fmt.Errorf("restore stock: updated %d of %d SKUs", restored, total)
			}
		}

		event := inventoryResult{
			EventID: uuid.NewString(), OrderID: orderID, State: state, OccurredAt: time.Now().UTC(),
		}
		return insertOutboxEvent(ctx, tx, event.EventID, orderID, eventType, event.OccurredAt, event)
	})
}

func settleBucketHolds(ctx context.Context, tx *sql.Tx, orderID string, state holdState, eventType string) error {
	rows, err := tx.QueryContext(ctx, `SELECT inventory_id, bucket_id, quantity, state
		FROM bucket_holds WHERE order_id = $1 ORDER BY inventory_id, bucket_id`, orderID)
	if err != nil {
		return fmt.Errorf("read bucket holds: %w", err)
	}

	type bucketHold struct {
		inventoryID string
		bucketID    int64
		quantity    int64
	}
	var (
		holds   []bucketHold
		total   int64
		settled int64
	)
	for rows.Next() {
		var (
			hold bucketHold
			raw  string
		)
		if scanErr := rows.Scan(&hold.inventoryID, &hold.bucketID, &hold.quantity, &raw); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan bucket hold: %w", scanErr)
		}
		total++
		if holdState(raw) == state {
			settled++
		}
		holds = append(holds, hold)
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr == nil {
		rowsErr = closeErr
	}
	if rowsErr != nil {
		return fmt.Errorf("read bucket holds: %w", rowsErr)
	}

	switch {
	case total == 0:
		return ErrReservationNotFound
	case settled == total:
		return nil
	case settled != 0:
		return ErrSettlementConflict
	}

	result, err := tx.ExecContext(ctx, `UPDATE bucket_holds SET state = $1
		WHERE order_id = $2 AND state = $3`, state, orderID, holdReserved)
	if err != nil {
		return fmt.Errorf("transition bucket holds: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read bucket hold transition result: %w", err)
	}
	if changed != total {
		return ErrSettlementConflict
	}

	if state == holdReleased {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, hold := range holds {
			if _, err := tx.ExecContext(ctx, `UPDATE inventory_buckets
				SET available = available + $1, version = version + 1, updated_at = $2
				WHERE inventory_id = $3 AND bucket_id = $4`,
				hold.quantity, now, hold.inventoryID, hold.bucketID); err != nil {
				return fmt.Errorf("restore bucket stock: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM sold_out_flags WHERE inventory_id = $1`,
				hold.inventoryID); err != nil {
				return fmt.Errorf("clear sold-out flag after release: %w", err)
			}
		}
	}

	event := inventoryResult{
		EventID: uuid.NewString(), OrderID: orderID, State: state, OccurredAt: time.Now().UTC(),
	}
	return insertOutboxEvent(ctx, tx, event.EventID, orderID, eventType, event.OccurredAt, event)
}
