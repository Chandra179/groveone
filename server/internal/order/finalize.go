package order

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"groveone/server/store"
)

// ProcessPendingPaymentEvents moves pending_payment orders to paid_pending_inventory or
// release_pending_inventory and records durable inventory tasks.
func (d *dependencies) ProcessPendingPaymentEvents(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}

	rows, err := d.db.QueryContext(ctx, `SELECT event_id, order_id, payment_vendor_tx_id, outcome, occurred_at
		FROM payment_events
		WHERE processed_at IS NULL
		ORDER BY received_at::timestamptz ASC
		LIMIT $1`, limit)
	if err != nil {
		return 0, fmt.Errorf("list pending payment events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var events []PaymentWebhookEvent
	for rows.Next() {
		var (
			ev          PaymentWebhookEvent
			occurredRaw string
		)
		if scanErr := rows.Scan(&ev.EventID, &ev.OrderID, &ev.PaymentVendorTxID, &ev.Outcome, &occurredRaw); scanErr != nil {
			return 0, fmt.Errorf("scan payment event: %w", scanErr)
		}
		ev.OccurredAt, err = time.Parse(time.RFC3339Nano, occurredRaw)
		if err != nil {
			return 0, fmt.Errorf("parse payment event occurred_at: %w", err)
		}
		events = append(events, ev)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return 0, fmt.Errorf("iterate payment events: %w", rowsErr)
	}

	processed := 0
	for _, ev := range events {
		if err := d.processPaymentEvent(ctx, ev); err != nil {
			return processed, err
		}
		processed++
	}
	return processed, nil
}

func (d *dependencies) processPaymentEvent(ctx context.Context, ev PaymentWebhookEvent) error {
	nextState := StateReleasePendingInventory
	action := taskActionRelease
	if ev.Outcome == OutcomePaid {
		nextState = StatePaidPendingInventory
		action = taskActionCommit
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	return store.RetryPostgresTransaction(ctx, func() error {
		tx, err := d.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return fmt.Errorf("begin finalize tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var orderState, existingTxID string
		err = tx.QueryRowContext(ctx, `SELECT order_state, COALESCE(payment_vendor_tx_id, '')
			FROM orders WHERE order_id = $1`, ev.OrderID).Scan(&orderState, &existingTxID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("load order for payment event: %w", err)
		}

		if reason := paymentReconciliationReason(orderState, existingTxID, ev); reason != "" {
			// The release/finalize decision is final. A payment that arrives
			// afterwards is refunded without changing that decision.
			if _, err := tx.ExecContext(ctx, `INSERT INTO payment_reconciliations
				(reconciliation_id, order_id, event_id, payment_vendor_tx_id, reason, status, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (event_id) DO NOTHING`,
				uuid.NewString(), ev.OrderID, ev.EventID, ev.PaymentVendorTxID, reason,
				reconciliationStatusPending, nowStr, nowStr); err != nil {
				return fmt.Errorf("record payment reconciliation: %w", err)
			}
		} else {
			// Only the first payment decision records the inventory task. A confirmed
			// payment can also arrive while setup is still pending; that must commit
			// the reserved holds. Late events never change an existing decision.
			fromState := StatePendingPayment
			if orderState == StateOrderCreationPending && ev.Outcome == OutcomePaid {
				fromState = StateOrderCreationPending
			}
			if orderState == fromState {
				res, err := tx.ExecContext(ctx, `UPDATE orders
					SET order_state = $1, payment_vendor_tx_id = $2, updated_at = $3
					WHERE order_id = $4 AND order_state = $5`,
					nextState, ev.PaymentVendorTxID, nowStr, ev.OrderID, fromState)
				if err != nil {
					return fmt.Errorf("update order state for payment: %w", err)
				}
				changed, err := res.RowsAffected()
				if err != nil {
					return fmt.Errorf("read order state update: %w", err)
				}
				if changed > 0 {
					if _, err := tx.ExecContext(ctx, `INSERT INTO order_inventory_tasks
						(order_id, action, status, created_at)
						VALUES ($1, $2, $3, $4)
						ON CONFLICT (order_id) DO NOTHING`,
						ev.OrderID, action, taskStatusPending, nowStr); err != nil {
						return fmt.Errorf("insert inventory task: %w", err)
					}
				}
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE payment_events SET processed_at = $1
			WHERE event_id = $2 AND processed_at IS NULL`, nowStr, ev.EventID); err != nil {
			return fmt.Errorf("mark payment event processed: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit finalize tx: %w", err)
		}
		return nil
	})
}

// ProcessPendingInventoryTasks executes durable commit/release tasks against the Inventory Service.
func (d *dependencies) ProcessPendingInventoryTasks(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}

	rows, err := d.db.QueryContext(ctx, `SELECT order_id, action
		FROM order_inventory_tasks
		WHERE status = $1
		ORDER BY created_at::timestamptz ASC
		LIMIT $2`, taskStatusPending, limit)
	if err != nil {
		return 0, fmt.Errorf("list pending inventory tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type pendingTask struct {
		orderID string
		action  string
	}
	var tasks []pendingTask
	for rows.Next() {
		var t pendingTask
		if scanErr := rows.Scan(&t.orderID, &t.action); scanErr != nil {
			return 0, fmt.Errorf("scan inventory task: %w", scanErr)
		}
		tasks = append(tasks, t)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return 0, fmt.Errorf("iterate inventory tasks: %w", rowsErr)
	}

	executed := 0
	for _, t := range tasks {
		var execErr error
		switch t.action {
		case taskActionCommit:
			execErr = d.inventory.Commit(ctx, t.orderID)
		case taskActionRelease:
			execErr = d.inventory.Release(ctx, t.orderID)
		default:
			execErr = fmt.Errorf("unknown inventory task action %q", t.action)
		}
		if execErr != nil {
			return executed, execErr
		}
		executed++
	}
	return executed, nil
}

// ApplyInventoryResult idempotently finalizes an order after inventory confirms commit or release.
func (d *dependencies) ApplyInventoryResult(ctx context.Context, event InventoryResultEvent) error {
	var expectedFrom, targetState string
	switch event.State {
	case "committed":
		expectedFrom = StatePaidPendingInventory
		targetState = StateFinalized
	case "released":
		expectedFrom = StateReleasePendingInventory
		targetState = StateReleased
	default:
		return fmt.Errorf("%w: unknown inventory result state %q", ErrOrderStateConflict, event.State)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	return store.RetryPostgresTransaction(ctx, func() error {
		tx, err := d.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return fmt.Errorf("begin inventory result tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		res, err := tx.ExecContext(ctx, `INSERT INTO order_applied_events (event_id, order_id, event_type, applied_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (event_id) DO NOTHING`,
			event.EventID, event.OrderID, "Inventory:"+event.State, nowStr)
		if err != nil {
			return fmt.Errorf("record applied inventory event: %w", err)
		}
		inserted, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("read applied inventory event insert: %w", err)
		}
		if inserted == 0 {
			return tx.Commit()
		}

		if _, err := tx.ExecContext(ctx, `UPDATE orders
			SET order_state = $1, updated_at = $2
			WHERE order_id = $3 AND order_state = $4`,
			targetState, nowStr, event.OrderID, expectedFrom); err != nil {
			return fmt.Errorf("finalize order state: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE order_inventory_tasks
			SET status = $1, completed_at = $2
			WHERE order_id = $3 AND status = $4`,
			taskStatusCompleted, nowStr, event.OrderID, taskStatusPending); err != nil {
			return fmt.Errorf("complete inventory task: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit inventory result tx: %w", err)
		}
		return nil
	})
}

// ExpireUnpaidOrder checks with the payment provider at the payment deadline and submits
// confirmed outcomes to the same finalization flow.
func (d *dependencies) ExpireUnpaidOrder(ctx context.Context, orderID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ord, err := d.GetOrder(ctx, orderID)
	if err != nil {
		return err
	}
	if ord.OrderState != StatePendingPayment {
		return nil
	}
	if ord.PaymentDeadline.IsZero() || now.Before(ord.PaymentDeadline) {
		return nil
	}

	status, err := d.payment.GetSessionStatus(ctx, orderID, ord.PaymentSessionID)
	if err != nil {
		// Unknown status: keep hold and retry later.
		return fmt.Errorf("check payment status at deadline: %w", err)
	}
	if status.Outcome != OutcomePaid && status.Outcome != OutcomeFailed {
		// Payment still pending: keep hold and check again.
		return nil
	}

	txID := status.PaymentVendorTxID
	if txID == "" {
		txID = "expired-" + orderID
	}
	occurred := status.OccurredAt
	if occurred.IsZero() {
		occurred = now
	}
	if err := d.RecordPaymentEvent(ctx, PaymentWebhookEvent{
		EventID:           "deadline-" + orderID + "-" + status.Outcome,
		OrderID:           orderID,
		PaymentVendorTxID: txID,
		Outcome:           status.Outcome,
		OccurredAt:        occurred,
	}); err != nil {
		return err
	}
	_, err = d.ProcessPendingPaymentEvents(ctx, 100)
	return err
}

// RelayInventoryOutbox consumes pending OrderRequested and InventoryCommitted/InventoryReleased
// outbox events from Inventory and drives the order pipeline.
func (d *dependencies) RelayInventoryOutbox(ctx context.Context, limit int) (int, error) {
	events, err := d.inventory.ListPendingOutboxEvents(ctx, "", limit)
	if err != nil {
		return 0, err
	}

	relayed := 0
	for _, ev := range events {
		switch ev.EventType {
		case eventOrderRequested:
			var req OrderRequestedEvent
			if err := json.Unmarshal(ev.Payload, &req); err != nil {
				return relayed, fmt.Errorf("decode OrderRequested event %s: %w", ev.EventID, err)
			}
			if _, err := d.ProcessOrderRequested(ctx, req); err != nil {
				return relayed, err
			}
		case eventInventoryCommitted, eventInventoryReleased:
			var res InventoryResultEvent
			if err := json.Unmarshal(ev.Payload, &res); err != nil {
				return relayed, fmt.Errorf("decode %s event %s: %w", ev.EventType, ev.EventID, err)
			}
			if err := d.ApplyInventoryResult(ctx, res); err != nil {
				return relayed, err
			}
		default:
			continue
		}

		if err := d.inventory.MarkOutboxDispatched(ctx, ev.EventID); err != nil {
			return relayed, err
		}
		relayed++
	}
	return relayed, nil
}
