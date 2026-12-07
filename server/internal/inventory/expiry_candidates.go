package inventory

import (
	"context"
	"fmt"
	"time"
)

// ListCheckoutsRequiringSetupExpiry returns due checkouts and expired checkouts
// whose reserved holds still need provider cleanup. afterOrderID provides a
// stable continuation point so pending sessions do not starve later checkouts.
func (d *dependencies) ListCheckoutsRequiringSetupExpiry(
	ctx context.Context,
	now time.Time,
	afterOrderID string,
	limit int,
) ([]Reservation, error) {
	if limit <= 0 {
		limit = 100
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	rows, err := d.db.QueryContext(ctx, `SELECT checkout.order_id
		FROM inventory_checkouts AS checkout
		WHERE checkout.order_id > $1
		AND (
			(checkout.checkout_state = $2 AND (checkout.setup_deadline)::text::timestamptz <= ($3)::text::timestamptz)
			OR (
				checkout.checkout_state = $4
				AND EXISTS (
					SELECT 1 FROM (
						SELECT order_id, state FROM inventory_holds
						UNION ALL
						SELECT order_id, state FROM bucket_holds
					) AS hold
					WHERE hold.order_id = checkout.order_id AND hold.state = $5
				)
				AND NOT EXISTS (
					SELECT 1 FROM (
						SELECT order_id, state FROM inventory_holds
						UNION ALL
						SELECT order_id, state FROM bucket_holds
					) AS hold
					WHERE hold.order_id = checkout.order_id AND hold.state != $6
				)
			)
		)
		ORDER BY checkout.order_id
		LIMIT $7`, afterOrderID, checkoutPending, now.Format(time.RFC3339Nano), checkoutExpired,
		holdReserved, holdReserved, limit)
	if err != nil {
		return nil, fmt.Errorf("list checkouts requiring setup expiry: %w", err)
	}

	var orderIDs []string
	for rows.Next() {
		var orderID string
		if err := rows.Scan(&orderID); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan checkout requiring setup expiry: %w", err)
		}
		orderIDs = append(orderIDs, orderID)
	}
	rowsErr := rows.Err()
	if closeErr := rows.Close(); rowsErr == nil {
		rowsErr = closeErr
	}
	if rowsErr != nil {
		return nil, fmt.Errorf("read checkouts requiring setup expiry: %w", rowsErr)
	}

	reservations := make([]Reservation, 0, len(orderIDs))
	for _, orderID := range orderIDs {
		reservation, err := loadReservation(ctx, d.db, orderID)
		if err != nil {
			return nil, err
		}
		reservations = append(reservations, reservation)
	}
	return reservations, nil
}
