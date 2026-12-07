package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Reserve records the checkout, stock holds, and OrderRequested event atomically.
// A matching order ID and SKU totals return the stored checkout.
func (d *dependencies) Reserve(ctx context.Context, input ReserveRequest) (Reservation, error) {
	deadline := input.SetupDeadline.UTC()
	if strings.TrimSpace(input.OrderID) == "" || strings.TrimSpace(input.IdempotencyKey) == "" ||
		deadline.IsZero() || deadline.Year() < 1 || deadline.Year() > 9999 {
		return Reservation{}, ErrInvalidReservation
	}
	items, err := NormalizeItems(input.Items)
	if err != nil {
		return Reservation{}, err
	}
	reservation := Reservation{
		OrderID: input.OrderID, CheckoutState: checkoutPending, Items: items,
		SetupDeadline: deadline,
	}

	var result Reservation
	err = d.runWriteTransactionWithRetry(ctx, func(tx *sql.Tx) error {
		stored, reserveErr := createOrReplayReservation(ctx, tx, reservation, input.IdempotencyKey)
		result = stored
		return reserveErr
	})
	if err != nil {
		return Reservation{}, err
	}
	return result, nil
}

func createOrReplayReservation(ctx context.Context, tx *sql.Tx, reservation Reservation, key string) (Reservation, error) {
	items := reservation.Items
	inserted, err := tx.ExecContext(ctx, `INSERT INTO inventory_checkouts
		(order_id, idempotency_key, setup_deadline, checkout_state) VALUES ($1, $2, $3, $4)
		ON CONFLICT (order_id) DO NOTHING`,
		reservation.OrderID, key, reservation.SetupDeadline.Format(time.RFC3339Nano), reservation.CheckoutState)
	if err != nil {
		return Reservation{}, fmt.Errorf("insert checkout: %w", err)
	}
	created, err := inserted.RowsAffected()
	if err != nil {
		return Reservation{}, fmt.Errorf("read checkout insert result: %w", err)
	}
	if created == 0 {
		existing, err := loadReservation(ctx, tx, reservation.OrderID)
		if err != nil {
			return Reservation{}, err
		}
		if !slices.Equal(existing.Items, items) {
			return Reservation{}, ErrReservationConflict
		}
		return existing, nil
	}
	for _, item := range items {
		var paused int
		err := tx.QueryRowContext(ctx, `SELECT reservations_paused FROM inventory_stock WHERE sku = $1`,
			item.SKU).Scan(&paused)
		if errors.Is(err, sql.ErrNoRows) {
			return Reservation{}, fmt.Errorf("%w for SKU %q", ErrInsufficientStock, item.SKU)
		}
		if err != nil {
			return Reservation{}, fmt.Errorf("read stock pause state for SKU %q: %w", item.SKU, err)
		}
		if paused != 0 {
			return Reservation{}, fmt.Errorf("%w: SKU %q", ErrReservationsPaused, item.SKU)
		}

		result, err := tx.ExecContext(ctx, `UPDATE inventory_stock SET available = available - $1
			WHERE sku = $2 AND available >= $3 AND reservations_paused = 0`, item.Quantity, item.SKU, item.Quantity)
		if err != nil {
			return Reservation{}, fmt.Errorf("reserve SKU %q: %w", item.SKU, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return Reservation{}, fmt.Errorf("read stock update for SKU %q: %w", item.SKU, err)
		}
		if changed == 0 {
			return Reservation{}, fmt.Errorf("%w for SKU %q", ErrInsufficientStock, item.SKU)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO inventory_holds (order_id, sku, quantity, state)
			VALUES ($1, $2, $3, $4)`, reservation.OrderID, item.SKU, item.Quantity, holdReserved)
		if err != nil {
			return Reservation{}, fmt.Errorf("insert hold for SKU %q: %w", item.SKU, err)
		}
	}

	event := orderRequested{
		EventID: uuid.NewString(), OrderID: reservation.OrderID, IdempotencyKey: key,
		Items: items, RequestedAt: time.Now().UTC(),
	}
	if err := insertOutboxEvent(ctx, tx, event.EventID, event.OrderID, eventOrderRequested, event.RequestedAt, event); err != nil {
		return Reservation{}, err
	}
	return reservation, nil
}

// NormalizeItems validates the cart and combines duplicate SKUs in SKU order.
func NormalizeItems(input []Item) ([]Item, error) {
	if len(input) == 0 {
		return nil, ErrInvalidReservation
	}
	totals := make(map[string]int64, len(input))
	for _, item := range input {
		if strings.TrimSpace(item.SKU) == "" || item.Quantity <= 0 || totals[item.SKU] > math.MaxInt64-item.Quantity {
			return nil, fmt.Errorf("%w: SKU %q has invalid quantity or identifier", ErrInvalidReservation, item.SKU)
		}
		totals[item.SKU] += item.Quantity
	}
	items := make([]Item, 0, len(totals))
	for sku, quantity := range totals {
		items = append(items, Item{SKU: sku, Quantity: quantity})
	}
	slices.SortFunc(items, func(a, b Item) int { return strings.Compare(a.SKU, b.SKU) })
	return items, nil
}
