package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"

	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
)

const (
	backgroundWorkerPollInterval = time.Second
	backgroundWorkerBatchSize    = 100

	defaultReconcileInterval   = 30 * time.Second
	defaultStuckOrderThreshold = 2 * time.Minute
)

type backgroundWorkers struct {
	logger    *zap.Logger
	inventory inventory.Service
	orders    order.Service

	reconcileInterval   time.Duration
	stuckOrderThreshold time.Duration
	lastReconcile       time.Time

	setupCursor   string
	paymentCursor string
}

func (w *backgroundWorkers) Run(ctx context.Context) {
	ticker := time.NewTicker(backgroundWorkerPollInterval)
	defer ticker.Stop()

	w.runOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.runOnce(ctx)
		}
	}
}

func (w *backgroundWorkers) runOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	w.runStage("inventory_outbox", func() error {
		_, err := w.orders.RelayInventoryOutbox(ctx, backgroundWorkerBatchSize)
		return err
	})

	if ctx.Err() != nil {
		return
	}
	w.runStage("setup_expiry", func() error { return w.expireDueSetups(ctx) })

	if ctx.Err() != nil {
		return
	}
	w.runStage("payment_expiry", func() error { return w.expireDuePayments(ctx) })

	if ctx.Err() != nil {
		return
	}
	w.runStage("payment_events", func() error {
		_, err := w.orders.ProcessPendingPaymentEvents(ctx, backgroundWorkerBatchSize)
		return err
	})

	if ctx.Err() != nil {
		return
	}
	w.runStage("payment_reconciliations", func() error {
		_, err := w.orders.ProcessPendingPaymentReconciliations(ctx, backgroundWorkerBatchSize)
		return err
	})

	if ctx.Err() != nil {
		return
	}
	w.runStage("inventory_tasks", func() error {
		_, err := w.orders.ProcessPendingInventoryTasks(ctx, backgroundWorkerBatchSize)
		return err
	})

	if ctx.Err() != nil {
		return
	}
	w.runStage("inventory_results", func() error {
		_, err := w.orders.RelayInventoryOutbox(ctx, backgroundWorkerBatchSize)
		return err
	})

	if ctx.Err() != nil {
		return
	}
	w.runReconciliation(ctx)
}

func (w *backgroundWorkers) runReconciliation(ctx context.Context) {
	interval := w.reconcileInterval
	if interval <= 0 {
		interval = defaultReconcileInterval
	}
	now := time.Now().UTC()
	if !w.lastReconcile.IsZero() && now.Sub(w.lastReconcile) < interval {
		return
	}
	w.lastReconcile = now

	w.runStage("reconcile_stock", func() error {
		report, err := w.inventory.ReconcileStock(ctx)
		if err != nil {
			return err
		}
		for _, disc := range report.Discrepancies {
			fields := []zap.Field{
				zap.Bool("alert", true),
				zap.String("sku", disc.SKU),
				zap.Int64("available", disc.Available),
				zap.Int64("expected", disc.Expected),
				zap.Int64("reserved", disc.Reserved),
				zap.Int64("committed", disc.Committed),
				zap.Bool("paused", disc.Paused),
			}
			if disc.Overstated {
				w.logger.Error("inventory stock overstated; reservations paused", fields...)
				continue
			}
			w.logger.Warn("inventory stock understated; review required", fields...)
		}
		for _, disc := range report.BucketDiscrepancies {
			fields := []zap.Field{
				zap.Bool("alert", true),
				zap.String("inventory_id", disc.InventoryID),
				zap.Int64("bucket_id", disc.BucketID),
				zap.Int64("available", disc.Available),
				zap.Int64("expected", disc.Expected),
				zap.Int64("reserved", disc.Reserved),
				zap.Int64("committed", disc.Committed),
				zap.Bool("paused", disc.Paused),
			}
			if disc.Overstated {
				w.logger.Error("flash-sale bucket overstated; reservations paused", fields...)
				continue
			}
			w.logger.Warn("flash-sale bucket understated; review required", fields...)
		}
		return nil
	})

	w.runStage("reconcile_stuck_orders", func() error {
		threshold := w.stuckOrderThreshold
		if threshold <= 0 {
			threshold = defaultStuckOrderThreshold
		}
		report, err := w.orders.ReconcileStuckOrders(ctx, now, threshold, backgroundWorkerBatchSize)
		if err != nil {
			return err
		}
		if len(report.Orders) == 0 {
			return nil
		}
		w.logger.Error("stuck orders reconciled",
			zap.Bool("alert", true),
			zap.Int("stuck", len(report.Orders)),
			zap.Int("repaired", report.Repaired),
			zap.Strings("failures", report.Failures),
		)
		return nil
	})
}

func (w *backgroundWorkers) expireDueSetups(ctx context.Context) error {
	reservations, err := w.inventory.ListCheckoutsRequiringSetupExpiry(
		ctx, time.Now().UTC(), w.setupCursor, backgroundWorkerBatchSize,
	)
	if err != nil {
		return err
	}
	if len(reservations) == 0 {
		w.setupCursor = ""
		return nil
	}
	w.setupCursor = reservations[len(reservations)-1].OrderID

	var failures []error
	for _, reservation := range reservations {
		if err := w.orders.ExpireSetup(ctx, reservation.OrderID, time.Now().UTC()); err != nil &&
			!errors.Is(err, inventory.ErrCheckoutStateConflict) {
			failures = append(failures, fmt.Errorf("expire checkout %s: %w", reservation.OrderID, err))
		}
	}
	return errors.Join(failures...)
}

func (w *backgroundWorkers) expireDuePayments(ctx context.Context) error {
	orderIDs, err := w.orders.ListOrderIDsDueForPaymentExpiry(
		ctx, time.Now().UTC(), w.paymentCursor, backgroundWorkerBatchSize,
	)
	if err != nil {
		return err
	}
	if len(orderIDs) == 0 {
		w.paymentCursor = ""
		return nil
	}
	w.paymentCursor = orderIDs[len(orderIDs)-1]

	var failures []error
	for _, orderID := range orderIDs {
		if err := w.orders.ExpireUnpaidOrder(ctx, orderID, time.Now().UTC()); err != nil {
			failures = append(failures, fmt.Errorf("expire payment for order %s: %w", orderID, err))
		}
	}
	return errors.Join(failures...)
}

func (w *backgroundWorkers) runStage(name string, run func() error) {
	if err := run(); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		w.logger.Error("background worker stage failed", zap.String("stage", name), zap.Error(err))
	}
}
