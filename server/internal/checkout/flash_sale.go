package checkout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"groveone/server/internal/inventory"
	"groveone/server/store"
)

const flashSaleMaxAttempts = 8

var (
	errFlashSaleSoldOut       = errors.New("flash sale is sold out")
	errFlashSaleStatusUnknown = errors.New("flash sale stock status is unknown")
)

type flashRoute struct {
	OrderID        string
	InventoryID    string
	BucketID       sql.NullInt64
	AttemptVersion int64
	AttemptState   string
}

// startOrResumeFlashSaleCheckout routes a one-SKU order across bucket shards.
// The bucket choice is saved before asking the shard for stock. A saved attempt
// is resolved before the sold-out flag, so a retry never loses a reservation
// that committed behind a lost reply.
func (d *dependencies) startOrResumeFlashSaleCheckout(
	ctx context.Context,
	shopperID, key string,
	items []inventory.Item,
) (inventory.Reservation, error) {
	normalized, err := inventory.NormalizeItems(items)
	if err != nil {
		return inventory.Reservation{}, err
	}
	if len(normalized) != 1 {
		return inventory.Reservation{}, fmt.Errorf("%w: flash sale requires exactly one SKU", inventory.ErrInvalidReservation)
	}
	item := normalized[0]

	cart, err := json.Marshal(normalized)
	if err != nil {
		return inventory.Reservation{}, fmt.Errorf("encode flash-sale cart: %w", err)
	}
	fingerprint := sha256.Sum256(cart)

	route, err := d.loadOrCreateFlashRoute(ctx, shopperID, key, fingerprint[:], item.SKU)
	if err != nil {
		return inventory.Reservation{}, err
	}

	tried := make(map[int64]bool)
	for attempt := 0; attempt < flashSaleMaxAttempts; attempt++ {
		switch route.AttemptState {
		case "reserved":
			return d.inventory.GetReservation(ctx, route.OrderID)
		case "routed":
			if !route.BucketID.Valid {
				route.AttemptState = "none"
				continue
			}
			reservation, reserveErr := d.inventory.ReserveBucket(ctx, inventory.BucketReserveRequest{
				OrderID:        route.OrderID,
				IdempotencyKey: key,
				InventoryID:    item.SKU,
				BucketID:       route.BucketID.Int64,
				AttemptVersion: route.AttemptVersion,
				Quantity:       item.Quantity,
				SetupDeadline:  time.Now().UTC().Add(setupWindow),
			})
			if reserveErr == nil {
				_ = d.setFlashAttemptState(ctx, route.OrderID, route.AttemptVersion, "reserved")
				return reservation, nil
			}
			if !errors.Is(reserveErr, inventory.ErrInsufficientStock) {
				// Unknown outcome: keep the attempt routed so the next retry
				// replays the same bucket and recovers a committed reservation.
				return inventory.Reservation{}, reserveErr
			}
			if err := d.setFlashAttemptState(ctx, route.OrderID, route.AttemptVersion, "rejected"); err != nil {
				return inventory.Reservation{}, err
			}
			tried[route.BucketID.Int64] = true
			route.AttemptState = "rejected"
		case "rejected":
			if route.BucketID.Valid {
				tried[route.BucketID.Int64] = true
			}
		}

		if route.AttemptVersion == 0 && route.AttemptState == "none" {
			status, statusErr := d.inventory.CheckSoldOut(ctx, item.SKU, time.Now().UTC())
			if statusErr != nil {
				return inventory.Reservation{}, statusErr
			}
			if status.SoldOut {
				return inventory.Reservation{}, errFlashSaleSoldOut
			}
			if status.Retryable {
				return inventory.Reservation{}, errFlashSaleStatusUnknown
			}
		}

		bucket, found, pickErr := d.pickFlashBucket(ctx, item.SKU, item.Quantity, tried)
		if pickErr != nil {
			return inventory.Reservation{}, pickErr
		}
		if !found {
			return inventory.Reservation{}, inventory.ErrInsufficientStock
		}

		advanced, saveErr := d.saveFlashAttempt(ctx, route.OrderID, route.AttemptVersion, bucket.BucketID)
		if saveErr != nil {
			return inventory.Reservation{}, saveErr
		}
		if !advanced {
			// Another retry advanced the saved attempt first. Reuse its choice.
			route, err = d.loadFlashRoute(ctx, shopperID, key)
			if err != nil {
				return inventory.Reservation{}, err
			}
			continue
		}
		route.AttemptVersion++
		route.BucketID = sql.NullInt64{Int64: bucket.BucketID, Valid: true}
		route.AttemptState = "routed"
	}
	return inventory.Reservation{}, inventory.ErrInsufficientStock
}

func (d *dependencies) loadOrCreateFlashRoute(
	ctx context.Context,
	shopperID, key string,
	fingerprint []byte,
	inventoryID string,
) (flashRoute, error) {
	candidate := uuid.NewString()
	var (
		route           flashRoute
		storedFinger    []byte
		storedInventory sql.NullString
	)

	err := store.RetryPostgresTransaction(ctx, func() error {
		return d.db.QueryRowContext(ctx, `INSERT INTO checkout_requests
			(shopper_id, idempotency_key, fingerprint, order_id, inventory_route,
			 inventory_id, bucket_id, attempt_version, attempt_state)
			VALUES ($1, $2, $3, $4, $5, $6, NULL, 0, 'none')
			ON CONFLICT (shopper_id, idempotency_key) DO UPDATE SET order_id = checkout_requests.order_id
			RETURNING order_id, fingerprint, inventory_id, bucket_id, attempt_version, attempt_state`,
			shopperID, key, fingerprint, candidate, primaryRoute, inventoryID).
			Scan(&route.OrderID, &storedFinger, &storedInventory, &route.BucketID,
				&route.AttemptVersion, &route.AttemptState)
	})
	if err != nil {
		return flashRoute{}, fmt.Errorf("save flash-sale route: %w", err)
	}
	if !bytes.Equal(storedFinger, fingerprint) {
		return flashRoute{}, errIdempotencyConflict
	}
	if !storedInventory.Valid || storedInventory.String != inventoryID {
		return flashRoute{}, errIdempotencyConflict
	}
	route.InventoryID = inventoryID
	return route, nil
}

func (d *dependencies) loadFlashRoute(ctx context.Context, shopperID, key string) (flashRoute, error) {
	var (
		route           flashRoute
		storedInventory sql.NullString
	)
	err := d.db.QueryRowContext(ctx, `SELECT order_id, inventory_id, bucket_id, attempt_version, attempt_state
		FROM checkout_requests WHERE shopper_id = $1 AND idempotency_key = $2`,
		shopperID, key).Scan(&route.OrderID, &storedInventory, &route.BucketID,
		&route.AttemptVersion, &route.AttemptState)
	if errors.Is(err, sql.ErrNoRows) {
		return flashRoute{}, errIdempotencyConflict
	}
	if err != nil {
		return flashRoute{}, fmt.Errorf("load flash-sale route: %w", err)
	}
	if !storedInventory.Valid {
		return flashRoute{}, errIdempotencyConflict
	}
	route.InventoryID = storedInventory.String
	return route, nil
}

func (d *dependencies) saveFlashAttempt(ctx context.Context, orderID string, fromVersion, bucketID int64) (bool, error) {
	result, err := d.db.ExecContext(ctx, `UPDATE checkout_requests
		SET bucket_id = $1, attempt_version = $2, attempt_state = 'routed'
		WHERE order_id = $3 AND attempt_version = $4 AND attempt_state IN ('none', 'rejected')`,
		bucketID, fromVersion+1, orderID, fromVersion)
	if err != nil {
		return false, fmt.Errorf("save flash-sale attempt: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read flash-sale attempt update: %w", err)
	}
	return changed > 0, nil
}

func (d *dependencies) setFlashAttemptState(ctx context.Context, orderID string, version int64, state string) error {
	_, err := d.db.ExecContext(ctx, `UPDATE checkout_requests
		SET attempt_state = $1 WHERE order_id = $2 AND attempt_version = $3`,
		state, orderID, version)
	if err != nil {
		return fmt.Errorf("set flash-sale attempt state: %w", err)
	}
	return nil
}

func (d *dependencies) pickFlashBucket(
	ctx context.Context,
	inventoryID string,
	quantity int64,
	tried map[int64]bool,
) (inventory.Bucket, bool, error) {
	buckets, err := d.inventory.ListBuckets(ctx, inventoryID)
	if err != nil {
		return inventory.Bucket{}, false, err
	}
	if len(buckets) == 0 {
		return inventory.Bucket{}, false, inventory.ErrStockNotFound
	}

	var (
		chosen inventory.Bucket
		found  bool
	)
	for _, bucket := range buckets {
		if tried[bucket.BucketID] || bucket.Paused || bucket.StockTotal < quantity {
			continue
		}
		if !found || bucket.Available > chosen.Available ||
			(bucket.Available == chosen.Available && bucket.BucketID < chosen.BucketID) {
			chosen = bucket
			found = true
		}
	}
	return chosen, found, nil
}
