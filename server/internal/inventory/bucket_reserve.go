package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ReserveBucket reserves one order's quantity from a chosen flash-sale bucket.
// The reservation, attempt outcome, and OrderRequested event are written in one
// transaction. A rejected attempt is also saved so a delayed retry cannot later
// reserve stock from the same bucket.
func (d *dependencies) ReserveBucket(ctx context.Context, input BucketReserveRequest) (Reservation, error) {
	deadline := input.SetupDeadline.UTC()
	if strings.TrimSpace(input.OrderID) == "" || strings.TrimSpace(input.IdempotencyKey) == "" ||
		strings.TrimSpace(input.InventoryID) == "" || input.BucketID <= 0 || input.AttemptVersion <= 0 ||
		input.Quantity <= 0 || deadline.IsZero() || deadline.Year() < 1 || deadline.Year() > 9999 {
		return Reservation{}, ErrInvalidReservation
	}
	items := []Item{{SKU: input.InventoryID, Quantity: input.Quantity}}
	reservation := Reservation{
		OrderID: input.OrderID, CheckoutState: checkoutPending, Items: items, SetupDeadline: deadline,
	}

	var (
		result    Reservation
		rejection error
	)
	err := d.runWriteTransactionWithRetry(ctx, func(tx *sql.Tx) error {
		result, rejection = Reservation{}, nil
		var outcome string
		lookupErr := tx.QueryRowContext(ctx, `SELECT outcome FROM inventory_attempts
			WHERE order_id = $1 AND bucket_id = $2`, input.OrderID, input.BucketID).Scan(&outcome)
		switch {
		case lookupErr == nil:
			if outcome == attemptRejected {
				rejection = fmt.Errorf("%w for inventory %q bucket %d", ErrInsufficientStock, input.InventoryID, input.BucketID)
				return nil
			}
			loaded, loadErr := loadReservation(ctx, tx, input.OrderID)
			result = loaded
			return loadErr
		case !errors.Is(lookupErr, sql.ErrNoRows):
			return fmt.Errorf("load bucket attempt: %w", lookupErr)
		}

		now := time.Now().UTC()
		nowStr := now.Format(time.RFC3339Nano)
		update, err := tx.ExecContext(ctx, `UPDATE inventory_buckets
			SET available = available - $1, version = version + 1, updated_at = $2
			WHERE inventory_id = $3 AND bucket_id = $4 AND available >= $5 AND reservations_paused = 0`,
			input.Quantity, nowStr, input.InventoryID, input.BucketID, input.Quantity)
		if err != nil {
			return fmt.Errorf("reserve inventory %q bucket %d: %w", input.InventoryID, input.BucketID, err)
		}
		changed, err := update.RowsAffected()
		if err != nil {
			return fmt.Errorf("read bucket update for inventory %q bucket %d: %w", input.InventoryID, input.BucketID, err)
		}
		if changed == 0 {
			if err := insertAttempt(ctx, tx, input, attemptRejected, now); err != nil {
				return err
			}
			rejection = fmt.Errorf("%w for inventory %q bucket %d", ErrInsufficientStock, input.InventoryID, input.BucketID)
			return nil
		}

		_, err = tx.ExecContext(ctx, `INSERT INTO inventory_checkouts
			(order_id, idempotency_key, setup_deadline, checkout_state, inventory_id, bucket_id, attempt_version)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			input.OrderID, input.IdempotencyKey, deadline.Format(time.RFC3339Nano), checkoutPending,
			input.InventoryID, input.BucketID, input.AttemptVersion)
		if err != nil {
			return fmt.Errorf("insert bucket checkout: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO bucket_holds
			(order_id, inventory_id, bucket_id, quantity, state) VALUES ($1, $2, $3, $4, $5)`,
			input.OrderID, input.InventoryID, input.BucketID, input.Quantity, holdReserved)
		if err != nil {
			return fmt.Errorf("insert bucket hold: %w", err)
		}
		if err := insertAttempt(ctx, tx, input, "reserved", now); err != nil {
			return err
		}

		event := orderRequested{
			EventID: uuid.NewString(), OrderID: input.OrderID, IdempotencyKey: input.IdempotencyKey,
			Items: items, RequestedAt: now,
		}
		if err := insertOutboxEvent(ctx, tx, event.EventID, event.OrderID, eventOrderRequested, event.RequestedAt, event); err != nil {
			return err
		}
		result = reservation
		return nil
	})
	if err != nil {
		return Reservation{}, err
	}
	if rejection != nil {
		return Reservation{}, rejection
	}
	return result, nil
}

func insertAttempt(ctx context.Context, tx *sql.Tx, input BucketReserveRequest, outcome string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO inventory_attempts
		(order_id, inventory_id, bucket_id, attempt_version, quantity, outcome, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (order_id, bucket_id) DO NOTHING`,
		input.OrderID, input.InventoryID, input.BucketID, input.AttemptVersion, input.Quantity,
		outcome, now.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("record bucket attempt: %w", err)
	}
	return nil
}

// ProvisionBuckets creates or resets the buckets for one flash-sale inventory
// item. Each bucket belongs to one shard and can only satisfy orders that fit
// entirely inside it.
func (d *dependencies) ProvisionBuckets(ctx context.Context, inventoryID string, shardCount int, unitsPerBucket int64) error {
	if strings.TrimSpace(inventoryID) == "" || shardCount <= 0 || unitsPerBucket < 0 {
		return ErrInvalidReservation
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return d.runWriteTransactionWithRetry(ctx, func(tx *sql.Tx) error {
		for i := 0; i < shardCount; i++ {
			_, err := tx.ExecContext(ctx, `INSERT INTO inventory_buckets
				(inventory_id, bucket_id, shard_id, available, stock_total, reservations_paused, version, updated_at)
				VALUES ($1, $2, $3, $4, $5, 0, 1, $6)
				ON CONFLICT (inventory_id, bucket_id) DO UPDATE SET
					stock_total = excluded.stock_total,
					available = excluded.available,
					reservations_paused = 0,
					version = inventory_buckets.version + 1,
					updated_at = excluded.updated_at`,
				inventoryID, int64(i+1), fmt.Sprintf("shard-%d", i+1), unitsPerBucket, unitsPerBucket, now)
			if err != nil {
				return fmt.Errorf("provision inventory %q bucket %d: %w", inventoryID, i+1, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sold_out_flags WHERE inventory_id = $1`, inventoryID); err != nil {
			return fmt.Errorf("clear sold-out flag for inventory %q: %w", inventoryID, err)
		}
		return nil
	})
}

// ListBuckets returns the current bucket reports for one flash-sale item.
func (d *dependencies) ListBuckets(ctx context.Context, inventoryID string) ([]Bucket, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT inventory_id, bucket_id, shard_id, available, stock_total,
		reservations_paused, version, updated_at
		FROM inventory_buckets WHERE inventory_id = $1 ORDER BY bucket_id`, inventoryID)
	if err != nil {
		return nil, fmt.Errorf("list inventory buckets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var buckets []Bucket
	for rows.Next() {
		var (
			bucket  Bucket
			paused  int
			updated string
		)
		if scanErr := rows.Scan(&bucket.InventoryID, &bucket.BucketID, &bucket.ShardID,
			&bucket.Available, &bucket.StockTotal, &paused, &bucket.Version, &updated); scanErr != nil {
			return nil, fmt.Errorf("scan inventory bucket: %w", scanErr)
		}
		bucket.Paused = paused != 0
		bucket.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return nil, fmt.Errorf("parse inventory bucket updated_at: %w", err)
		}
		buckets = append(buckets, bucket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read inventory buckets: %w", err)
	}
	return buckets, nil
}

// SetBucketReservationsPaused prevents or resumes new reservations for one
// flash-sale bucket without affecting its sibling buckets.
func (d *dependencies) SetBucketReservationsPaused(
	ctx context.Context,
	inventoryID string,
	bucketID int64,
	paused bool,
) error {
	value := 0
	if paused {
		value = 1
	}
	result, err := d.db.ExecContext(ctx, `UPDATE inventory_buckets SET reservations_paused = $1
		WHERE inventory_id = $2 AND bucket_id = $3`, value, inventoryID, bucketID)
	if err != nil {
		return fmt.Errorf("set reservations paused for inventory %q bucket %d: %w", inventoryID, bucketID, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read bucket pause update for inventory %q bucket %d: %w", inventoryID, bucketID, err)
	}
	if changed == 0 {
		return ErrBucketNotFound
	}
	return nil
}
