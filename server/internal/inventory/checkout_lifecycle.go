package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MarkPendingPayment extends the hold to the payment deadline, saves the session
// reference, and transitions the checkout from order_creation_pending to pending_payment.
func (d *dependencies) MarkPendingPayment(ctx context.Context, input MarkPendingPaymentRequest) (Reservation, error) {
	deadline := input.PaymentDeadline.UTC()
	if strings.TrimSpace(input.OrderID) == "" || strings.TrimSpace(input.SessionRef) == "" ||
		deadline.IsZero() || deadline.Year() < 1 || deadline.Year() > 9999 {
		return Reservation{}, ErrInvalidReservation
	}

	var result Reservation
	err := d.runWriteTransactionWithRetry(ctx, func(tx *sql.Tx) error {
		var state, sessionRef string
		err := tx.QueryRowContext(ctx, `SELECT checkout_state, COALESCE(session_ref, '')
			FROM inventory_checkouts WHERE order_id = $1`, input.OrderID).Scan(&state, &sessionRef)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrReservationNotFound
		}
		if err != nil {
			return fmt.Errorf("load checkout state: %w", err)
		}

		switch state {
		case checkoutExpired:
			return ErrSetupExpired
		case checkoutPendingPayment:
			if sessionRef != input.SessionRef {
				return ErrCheckoutStateConflict
			}
			loaded, loadErr := loadReservation(ctx, tx, input.OrderID)
			result = loaded
			return loadErr
		case checkoutPending:
			var nonReserved int64
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
				SELECT order_id, state FROM inventory_holds WHERE order_id = $1
				UNION ALL
				SELECT order_id, state FROM bucket_holds WHERE order_id = $2
			) WHERE state != $3`, input.OrderID, input.OrderID, holdReserved).Scan(&nonReserved); err != nil {
				return fmt.Errorf("check reserved holds: %w", err)
			}
			if nonReserved > 0 {
				return ErrCheckoutStateConflict
			}
			res, err := tx.ExecContext(ctx, `UPDATE inventory_checkouts
				SET checkout_state = $1, payment_deadline = $2, session_ref = $3
				WHERE order_id = $4 AND checkout_state = $5`,
				checkoutPendingPayment, deadline.Format(time.RFC3339Nano), input.SessionRef,
				input.OrderID, checkoutPending)
			if err != nil {
				return fmt.Errorf("mark pending payment: %w", err)
			}
			changed, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("read pending payment update: %w", err)
			}
			if changed == 0 {
				return ErrCheckoutStateConflict
			}
			loaded, loadErr := loadReservation(ctx, tx, input.OrderID)
			result = loaded
			return loadErr
		default:
			return ErrCheckoutStateConflict
		}
	})
	if err != nil {
		return Reservation{}, err
	}
	return result, nil
}

// ExpireCheckout transitions an order_creation_pending checkout to expired once its setup deadline has passed.
func (d *dependencies) ExpireCheckout(ctx context.Context, orderID string, now time.Time) (Reservation, error) {
	if strings.TrimSpace(orderID) == "" {
		return Reservation{}, ErrInvalidReservation
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	var result Reservation
	err := d.runWriteTransactionWithRetry(ctx, func(tx *sql.Tx) error {
		var state, deadlineRaw string
		err := tx.QueryRowContext(ctx, `SELECT checkout_state, setup_deadline
			FROM inventory_checkouts WHERE order_id = $1`, orderID).Scan(&state, &deadlineRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrReservationNotFound
		}
		if err != nil {
			return fmt.Errorf("load checkout state: %w", err)
		}

		switch state {
		case checkoutExpired:
			loaded, loadErr := loadReservation(ctx, tx, orderID)
			result = loaded
			return loadErr
		case checkoutPending:
			setupDeadline, parseErr := time.Parse(time.RFC3339Nano, deadlineRaw)
			if parseErr != nil {
				return fmt.Errorf("parse setup deadline: %w", parseErr)
			}
			if now.Before(setupDeadline) {
				return ErrCheckoutStateConflict
			}
			res, err := tx.ExecContext(ctx, `UPDATE inventory_checkouts
				SET checkout_state = $1
				WHERE order_id = $2 AND checkout_state = $3`,
				checkoutExpired, orderID, checkoutPending)
			if err != nil {
				return fmt.Errorf("expire checkout: %w", err)
			}
			changed, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("read expire checkout update: %w", err)
			}
			if changed == 0 {
				return ErrCheckoutStateConflict
			}
			loaded, loadErr := loadReservation(ctx, tx, orderID)
			result = loaded
			return loadErr
		default:
			return ErrCheckoutStateConflict
		}
	})
	if err != nil {
		return Reservation{}, err
	}
	return result, nil
}
