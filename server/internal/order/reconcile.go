package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// StuckOrder is an order that has remained in an inventory-pending state past
// the configured threshold.
type StuckOrder struct {
	OrderID    string
	OrderState string
	Action     string
	TaskStatus string
	UpdatedAt  time.Time
}

// StuckOrderReport reports the stuck orders found and whether replaying their
// saved inventory task repaired them.
type StuckOrderReport struct {
	Orders   []StuckOrder
	Repaired int
	Failures []string
}

// ReconcileStuckOrders finds orders stuck in paid_pending_inventory or
// release_pending_inventory and replays only their saved inventory task. The
// inventory guards make replaying the same commit or release idempotent.
func (d *dependencies) ReconcileStuckOrders(
	ctx context.Context,
	now time.Time,
	threshold time.Duration,
	limit int,
) (StuckOrderReport, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if threshold < 0 {
		threshold = 0
	}
	if limit <= 0 {
		limit = 100
	}
	cutoff := now.Add(-threshold).UTC().Format(time.RFC3339Nano)

	rows, err := d.db.QueryContext(ctx, `SELECT order_id, order_state, updated_at
		FROM orders
		WHERE order_state IN ($1, $2)
		AND (updated_at)::text::timestamptz <= ($3)::text::timestamptz
		ORDER BY updated_at::timestamptz ASC
		LIMIT $4`, StatePaidPendingInventory, StateReleasePendingInventory, cutoff, limit)
	if err != nil {
		return StuckOrderReport{}, fmt.Errorf("list stuck orders: %w", err)
	}

	var report StuckOrderReport
	for rows.Next() {
		var (
			stuck      StuckOrder
			updatedRaw string
		)
		if scanErr := rows.Scan(&stuck.OrderID, &stuck.OrderState, &updatedRaw); scanErr != nil {
			_ = rows.Close()
			return StuckOrderReport{}, fmt.Errorf("scan stuck order: %w", scanErr)
		}
		stuck.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedRaw)
		if err != nil {
			_ = rows.Close()
			return StuckOrderReport{}, fmt.Errorf("parse stuck order updated_at: %w", err)
		}
		report.Orders = append(report.Orders, stuck)
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr == nil {
		rowsErr = closeErr
	}
	if rowsErr != nil {
		return StuckOrderReport{}, fmt.Errorf("read stuck orders: %w", rowsErr)
	}

	for i := range report.Orders {
		stuck := &report.Orders[i]
		var action, status string
		loadErr := d.db.QueryRowContext(ctx, `SELECT action, status FROM order_inventory_tasks
			WHERE order_id = $1`, stuck.OrderID).Scan(&action, &status)
		switch {
		case errors.Is(loadErr, sql.ErrNoRows):
			stuck.TaskStatus = "missing"
			report.Failures = append(report.Failures, stuck.OrderID+": inventory task missing")
			continue
		case loadErr != nil:
			return report, fmt.Errorf("load stuck order task %s: %w", stuck.OrderID, loadErr)
		}
		stuck.Action = action
		stuck.TaskStatus = status
		if status != taskStatusPending {
			continue
		}

		switch action {
		case taskActionCommit:
			loadErr = d.inventory.Commit(ctx, stuck.OrderID)
		case taskActionRelease:
			loadErr = d.inventory.Release(ctx, stuck.OrderID)
		default:
			loadErr = fmt.Errorf("unknown inventory task action %q", action)
		}
		if loadErr != nil {
			report.Failures = append(report.Failures, stuck.OrderID+": "+loadErr.Error())
			continue
		}
	}

	// Publishing the inventory results is what actually moves the order out of
	// the pending state, so relay even when the task was already completed.
	if len(report.Orders) > 0 {
		if _, err := d.RelayInventoryOutbox(ctx, limit); err != nil {
			report.Failures = append(report.Failures, "relay inventory results: "+err.Error())
			return report, nil
		}
	}

	for i := range report.Orders {
		var state string
		if err := d.db.QueryRowContext(ctx, `SELECT order_state FROM orders WHERE order_id = $1`,
			report.Orders[i].OrderID).Scan(&state); err != nil {
			report.Failures = append(report.Failures, report.Orders[i].OrderID+": "+err.Error())
			continue
		}
		if state != report.Orders[i].OrderState {
			report.Repaired++
		}
	}
	return report, nil
}
