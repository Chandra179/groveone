package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"groveone/server/internal/inventory"
	"groveone/server/store"
)

// ProcessOrderRequested creates the order record and payment session for an OrderRequested event.
func (d *dependencies) ProcessOrderRequested(ctx context.Context, event OrderRequestedEvent) (Order, error) {
	items, err := inventory.NormalizeItems(event.Items)
	if err != nil {
		return Order{}, err
	}
	itemsJSON, err := json.Marshal(items)
	if err != nil {
		return Order{}, fmt.Errorf("encode order items: %w", err)
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)

	var current Order
	err = store.RetryPostgresTransaction(ctx, func() error {
		_, execErr := d.db.ExecContext(ctx, `INSERT INTO orders
			(order_id, idempotency_key, items_json, order_state, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (order_id) DO NOTHING`,
			event.OrderID, event.IdempotencyKey, string(itemsJSON), StateOrderCreationPending, nowStr, nowStr)
		if execErr != nil {
			return fmt.Errorf("insert order: %w", execErr)
		}
		var loadErr error
		current, loadErr = loadOrder(ctx, d.db, event.OrderID)
		return loadErr
	})
	if err != nil {
		return Order{}, err
	}
	if current.OrderState != StateOrderCreationPending {
		return current, nil
	}

	reservation, err := d.inventory.GetReservation(ctx, event.OrderID)
	if err != nil {
		return Order{}, err
	}

	switch reservation.CheckoutState {
	case StateExpired:
		return d.markOrderExpired(ctx, event.OrderID)
	case StatePendingPayment:
		// Worker crashed after Inventory transitioned to pending_payment; recover session link idempotently.
		session, sessionErr := d.payment.CreateSession(ctx, event.OrderID, items, reservation.PaymentDeadline)
		if sessionErr != nil {
			return Order{}, fmt.Errorf("%w: %v", ErrPaymentSessionUnavailable, sessionErr)
		}
		return d.markOrderPendingPayment(ctx, event.OrderID, session, reservation.PaymentDeadline)
	}

	if !now.Before(reservation.SetupDeadline) {
		if expErr := d.ExpireSetup(ctx, event.OrderID, now); expErr != nil && !errors.Is(expErr, inventory.ErrCheckoutStateConflict) {
			return Order{}, expErr
		}
		return d.GetOrder(ctx, event.OrderID)
	}

	paymentDeadline := now.Add(d.paymentWindow)
	session, err := d.payment.CreateSession(ctx, event.OrderID, items, paymentDeadline)
	if err != nil {
		return Order{}, fmt.Errorf("%w: %v", ErrPaymentSessionUnavailable, err)
	}

	updatedRes, err := d.inventory.MarkPendingPayment(ctx, inventory.MarkPendingPaymentRequest{
		OrderID:         event.OrderID,
		SessionRef:      session.SessionID,
		PaymentDeadline: paymentDeadline,
	})
	if errors.Is(err, inventory.ErrSetupExpired) {
		if expErr := d.ExpireSetup(ctx, event.OrderID, time.Now().UTC()); expErr != nil && !errors.Is(expErr, inventory.ErrCheckoutStateConflict) {
			return Order{}, expErr
		}
		return d.GetOrder(ctx, event.OrderID)
	}
	if err != nil {
		return Order{}, err
	}

	return d.markOrderPendingPayment(ctx, event.OrderID, session, updatedRes.PaymentDeadline)
}

func (d *dependencies) markOrderPendingPayment(ctx context.Context, orderID string, session PaymentSession, deadline time.Time) (Order, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	var updated Order
	err := store.RetryPostgresTransaction(ctx, func() error {
		_, execErr := d.db.ExecContext(ctx, `UPDATE orders
			SET order_state = $1, payment_session_id = $2, payment_link = $3, payment_deadline = $4, updated_at = $5
			WHERE order_id = $6 AND order_state = $7`,
			StatePendingPayment, session.SessionID, session.PaymentLink,
			deadline.UTC().Format(time.RFC3339Nano), nowStr,
			orderID, StateOrderCreationPending)
		if execErr != nil {
			return fmt.Errorf("update order pending_payment: %w", execErr)
		}
		var loadErr error
		updated, loadErr = loadOrder(ctx, d.db, orderID)
		return loadErr
	})
	return updated, err
}

func (d *dependencies) markOrderExpired(ctx context.Context, orderID string) (Order, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	var updated Order
	err := store.RetryPostgresTransaction(ctx, func() error {
		_, execErr := d.db.ExecContext(ctx, `UPDATE orders
			SET order_state = $1, updated_at = $2
			WHERE order_id = $3 AND order_state = $4`,
			StateExpired, nowStr, orderID, StateOrderCreationPending)
		if execErr != nil {
			return fmt.Errorf("update order expired: %w", execErr)
		}
		var loadErr error
		updated, loadErr = loadOrder(ctx, d.db, orderID)
		return loadErr
	})
	return updated, err
}

// ExpireSetup handles setup-deadline expiry, releasing stock only when confirmed unpaid or no session exists.
func (d *dependencies) ExpireSetup(ctx context.Context, orderID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := d.inventory.ExpireCheckout(ctx, orderID, now)
	if err != nil {
		return err
	}

	status, err := d.payment.GetSessionStatus(ctx, orderID, res.SessionRef)
	if err != nil {
		// Unknown outcome: keep the hold and let caller retry.
		return fmt.Errorf("check payment session during setup expiry: %w", err)
	}

	switch status.Outcome {
	case OutcomePaid:
		// Session was paid despite setup expiry: keep hold and reconcile payment.
		occurred := status.OccurredAt
		if occurred.IsZero() {
			occurred = now
		}
		return d.RecordPaymentEvent(ctx, PaymentWebhookEvent{
			EventID:           "setup-reconcile-" + orderID,
			OrderID:           orderID,
			PaymentVendorTxID: status.PaymentVendorTxID,
			Outcome:           OutcomePaid,
			OccurredAt:        occurred,
		})
	case OutcomePending:
		// Payment may still complete, so retain the hold and check again later.
		return nil
	case OutcomeFailed:
		// The provider confirmed the session ended unpaid; release the hold.
		if relErr := d.inventory.Release(ctx, orderID); relErr != nil {
			return relErr
		}
		_, err = d.markOrderExpired(ctx, orderID)
		if errors.Is(err, ErrOrderNotFound) {
			return nil
		}
		return err
	case "":
		return errors.New("payment provider returned an unknown status during setup expiry")
	default:
		return fmt.Errorf("unexpected payment status outcome %q during setup expiry", status.Outcome)
	}
}
