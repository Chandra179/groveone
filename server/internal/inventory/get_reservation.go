package inventory

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func (d *dependencies) GetReservation(ctx context.Context, orderID string) (Reservation, error) {
	return loadReservation(ctx, d.db, orderID)
}

type reservationQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func loadReservation(ctx context.Context, db reservationQuerier, orderID string) (Reservation, error) {
	rows, err := db.QueryContext(ctx, `SELECT checkout.checkout_state, checkout.setup_deadline,
		COALESCE(checkout.payment_deadline, ''), COALESCE(checkout.session_ref, ''), hold.sku, hold.quantity
		FROM inventory_checkouts AS checkout
		JOIN (
			SELECT order_id, sku, quantity FROM inventory_holds
			UNION ALL
			SELECT order_id, inventory_id AS sku, quantity FROM bucket_holds
		) AS hold ON hold.order_id = checkout.order_id
		WHERE checkout.order_id = $1 ORDER BY hold.sku`, orderID)
	if err != nil {
		return Reservation{}, fmt.Errorf("load inventory reservation: %w", err)
	}
	defer func() { _ = rows.Close() }()

	reservation := Reservation{OrderID: orderID}
	var setupDeadline, paymentDeadline string
	for rows.Next() {
		var item Item
		if scanErr := rows.Scan(&reservation.CheckoutState, &setupDeadline, &paymentDeadline, &reservation.SessionRef, &item.SKU, &item.Quantity); scanErr != nil {
			return Reservation{}, fmt.Errorf("read inventory reservation: %w", scanErr)
		}
		reservation.Items = append(reservation.Items, item)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return Reservation{}, fmt.Errorf("read inventory reservation: %w", rowsErr)
	}
	if len(reservation.Items) == 0 {
		return Reservation{}, ErrReservationNotFound
	}
	reservation.SetupDeadline, err = time.Parse(time.RFC3339Nano, setupDeadline)
	if err != nil {
		return Reservation{}, fmt.Errorf("read checkout deadline: %w", err)
	}
	if paymentDeadline != "" {
		reservation.PaymentDeadline, err = time.Parse(time.RFC3339Nano, paymentDeadline)
		if err != nil {
			return Reservation{}, fmt.Errorf("read payment deadline: %w", err)
		}
	}
	return reservation, nil
}
