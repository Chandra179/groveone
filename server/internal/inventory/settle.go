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
		result, err := tx.ExecContext(ctx, `UPDATE inventory_holds SET state = ?
			WHERE order_id = ? AND state = ?`, state, orderID, holdReserved)
		if err != nil {
			return fmt.Errorf("transition holds: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("read hold transition result: %w", err)
		}

		var total, settled int64
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN state = ? THEN 1 END)
			FROM inventory_holds WHERE order_id = ?`, state, orderID).Scan(&total, &settled)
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
				FROM inventory_holds AS hold WHERE hold.order_id = ? AND hold.sku = inventory_stock.sku`, orderID)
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
