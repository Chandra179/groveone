package order

import (
	"context"
	"fmt"
	"time"
)

// ListOrderIDsDueForPaymentExpiry returns pending-payment orders whose payment
// deadline has passed. afterOrderID provides a stable continuation point across
// worker polls when many sessions remain pending.
func (d *dependencies) ListOrderIDsDueForPaymentExpiry(
	ctx context.Context,
	now time.Time,
	afterOrderID string,
	limit int,
) ([]string, error) {
	if limit <= 0 {
		limit = 100
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	rows, err := d.db.QueryContext(ctx, `SELECT order_id
		FROM orders
		WHERE order_state = $1
		AND payment_deadline IS NOT NULL
		AND (payment_deadline)::text::timestamptz <= ($2)::text::timestamptz
		AND order_id > $3
		ORDER BY order_id
		LIMIT $4`, StatePendingPayment, now.Format(time.RFC3339Nano), afterOrderID, limit)
	if err != nil {
		return nil, fmt.Errorf("list orders due for payment expiry: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var orderIDs []string
	for rows.Next() {
		var orderID string
		if err := rows.Scan(&orderID); err != nil {
			return nil, fmt.Errorf("scan order due for payment expiry: %w", err)
		}
		orderIDs = append(orderIDs, orderID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read orders due for payment expiry: %w", err)
	}
	return orderIDs, nil
}
