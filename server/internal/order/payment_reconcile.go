package order

import (
	"context"
	"errors"
	"fmt"
	"time"

	"groveone/server/store"
)

// paymentReconciliationReason decides whether a payment must be refunded
// instead of changing the order decision. A payment after release/expiry, or a
// second distinct payment for an already-paid order, is refunded.
func paymentReconciliationReason(orderState, existingTxID string, ev PaymentWebhookEvent) string {
	if ev.Outcome != OutcomePaid {
		return ""
	}
	switch orderState {
	case StateReleasePendingInventory, StateReleased, StateExpired:
		return reconciliationReasonAfterRelease
	case StatePaidPendingInventory, StateFinalized:
		if existingTxID != "" && existingTxID != ev.PaymentVendorTxID {
			return reconciliationReasonDuplicate
		}
	}
	return ""
}

// ProcessPendingPaymentReconciliations refunds late or duplicate payments. A
// refund failure leaves the case pending for retry; after the attempt limit it
// is marked for review instead of being dropped.
func (d *dependencies) ProcessPendingPaymentReconciliations(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}

	rows, err := d.db.QueryContext(ctx, `SELECT reconciliation_id, order_id, event_id,
		payment_vendor_tx_id, reason, status, attempts, last_error, created_at, updated_at
		FROM payment_reconciliations
		WHERE status = $1
		ORDER BY created_at::timestamptz ASC
		LIMIT $2`, reconciliationStatusPending, limit)
	if err != nil {
		return 0, fmt.Errorf("list pending payment reconciliations: %w", err)
	}

	var reconciliations []PaymentReconciliation
	for rows.Next() {
		var (
			rec        PaymentReconciliation
			createdRaw string
			updatedRaw string
		)
		if scanErr := rows.Scan(&rec.ReconciliationID, &rec.OrderID, &rec.EventID,
			&rec.PaymentVendorTxID, &rec.Reason, &rec.Status, &rec.Attempts, &rec.LastError,
			&createdRaw, &updatedRaw); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan payment reconciliation: %w", scanErr)
		}
		rec.CreatedAt, err = time.Parse(time.RFC3339Nano, createdRaw)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("parse payment reconciliation created_at: %w", err)
		}
		rec.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedRaw)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("parse payment reconciliation updated_at: %w", err)
		}
		reconciliations = append(reconciliations, rec)
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr == nil {
		rowsErr = closeErr
	}
	if rowsErr != nil {
		return 0, fmt.Errorf("read pending payment reconciliations: %w", rowsErr)
	}

	completed := 0
	var failures []error
	for _, rec := range reconciliations {
		nowStr := time.Now().UTC().Format(time.RFC3339Nano)
		refundErr := d.payment.RefundPayment(ctx, rec.OrderID, rec.PaymentVendorTxID)
		attempts := rec.Attempts + 1
		if refundErr != nil {
			status := reconciliationStatusPending
			if attempts >= maxRefundAttempts {
				status = reconciliationStatusReviewRequired
			}
			if err := d.updatePaymentReconciliation(ctx, rec.ReconciliationID, status, attempts,
				refundErr.Error(), nowStr); err != nil {
				return completed, err
			}
			failures = append(failures, fmt.Errorf("refund order %s: %w", rec.OrderID, refundErr))
			continue
		}
		if err := d.updatePaymentReconciliation(ctx, rec.ReconciliationID, reconciliationStatusCompleted,
			attempts, "", nowStr); err != nil {
			return completed, err
		}
		completed++
	}
	return completed, errors.Join(failures...)
}

func (d *dependencies) updatePaymentReconciliation(
	ctx context.Context,
	reconciliationID, status string,
	attempts int,
	lastError, now string,
) error {
	return store.RetryPostgresTransaction(ctx, func() error {
		_, err := d.db.ExecContext(ctx, `UPDATE payment_reconciliations
			SET status = $1, attempts = $2, last_error = $3, updated_at = $4
			WHERE reconciliation_id = $5 AND status = $6`,
			status, attempts, lastError, now, reconciliationID, reconciliationStatusPending)
		if err != nil {
			return fmt.Errorf("update payment reconciliation: %w", err)
		}
		return nil
	})
}
