package inventory

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"groveone/server/store"
)

// ListPendingOutboxEvents returns undispatched outbox events ordered by creation time.
func (d *dependencies) ListPendingOutboxEvents(ctx context.Context, eventType string, limit int) ([]OutboxEvent, error) {
	if limit <= 0 {
		limit = 100
	}

	var (
		rows *sql.Rows
		err  error
	)
	if eventType != "" {
		rows, err = d.db.QueryContext(ctx, `SELECT event_id, order_id, event_type, payload, created_at
			FROM inventory_outbox
			WHERE dispatched_at IS NULL AND event_type = $1
			ORDER BY created_at::timestamptz ASC
			LIMIT $2`, eventType, limit)
	} else {
		rows, err = d.db.QueryContext(ctx, `SELECT event_id, order_id, event_type, payload, created_at
			FROM inventory_outbox
			WHERE dispatched_at IS NULL
			ORDER BY created_at::timestamptz ASC
			LIMIT $1`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list outbox events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var events []OutboxEvent
	for rows.Next() {
		var (
			ev         OutboxEvent
			payloadStr string
			createdRaw string
		)
		if scanErr := rows.Scan(&ev.EventID, &ev.OrderID, &ev.EventType, &payloadStr, &createdRaw); scanErr != nil {
			return nil, fmt.Errorf("scan outbox event: %w", scanErr)
		}
		ev.Payload = []byte(payloadStr)
		ev.CreatedAt, err = time.Parse(time.RFC3339Nano, createdRaw)
		if err != nil {
			return nil, fmt.Errorf("parse outbox created_at: %w", err)
		}
		events = append(events, ev)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("iterate outbox events: %w", rowsErr)
	}
	return events, nil
}

// MarkOutboxDispatched marks an outbox event as dispatched idempotently.
func (d *dependencies) MarkOutboxDispatched(ctx context.Context, eventID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return store.RetryPostgresTransaction(ctx, func() error {
		_, err := d.db.ExecContext(ctx, `UPDATE inventory_outbox SET dispatched_at = $1
			WHERE event_id = $2 AND dispatched_at IS NULL`, now, eventID)
		if err != nil {
			return fmt.Errorf("mark outbox dispatched: %w", err)
		}
		return nil
	})
}
