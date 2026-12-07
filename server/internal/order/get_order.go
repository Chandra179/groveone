package order

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type orderQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// GetOrder loads an order by ID from the Order Database.
func (d *dependencies) GetOrder(ctx context.Context, orderID string) (Order, error) {
	return loadOrder(ctx, d.db, orderID)
}

func loadOrder(ctx context.Context, db orderQuerier, orderID string) (Order, error) {
	var (
		order           Order
		itemsJSON       string
		paymentDeadline string
		createdAtRaw    string
		updatedAtRaw    string
	)
	err := db.QueryRowContext(ctx, `SELECT order_id, idempotency_key, items_json, order_state,
		COALESCE(payment_session_id, ''), COALESCE(payment_link, ''), COALESCE(payment_deadline, ''),
		COALESCE(payment_vendor_tx_id, ''), created_at, updated_at
		FROM orders WHERE order_id = $1`, orderID).Scan(
		&order.OrderID, &order.IdempotencyKey, &itemsJSON, &order.OrderState,
		&order.PaymentSessionID, &order.PaymentLink, &paymentDeadline,
		&order.PaymentVendorTxID, &createdAtRaw, &updatedAtRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("load order: %w", err)
	}
	if err := json.Unmarshal([]byte(itemsJSON), &order.Items); err != nil {
		return Order{}, fmt.Errorf("decode order items: %w", err)
	}
	if paymentDeadline != "" {
		order.PaymentDeadline, err = time.Parse(time.RFC3339Nano, paymentDeadline)
		if err != nil {
			return Order{}, fmt.Errorf("parse order payment deadline: %w", err)
		}
	}
	order.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAtRaw)
	if err != nil {
		return Order{}, fmt.Errorf("parse order created_at: %w", err)
	}
	order.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAtRaw)
	if err != nil {
		return Order{}, fmt.Errorf("parse order updated_at: %w", err)
	}
	return order, nil
}
