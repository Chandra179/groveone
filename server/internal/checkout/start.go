package checkout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"groveone/server/internal/inventory"
	"groveone/server/store"
)

const (
	primaryRoute = "primary"
	setupWindow  = 5 * time.Minute
)

func (d *dependencies) startOrResumeCheckout(ctx context.Context, shopperID, key string, items []inventory.Item) (inventory.Reservation, error) {
	items, err := inventory.NormalizeItems(items)
	if err != nil {
		return inventory.Reservation{}, err
	}
	cart, err := json.Marshal(items)
	if err != nil {
		return inventory.Reservation{}, fmt.Errorf("encode checkout cart: %w", err)
	}
	fingerprint := sha256.Sum256(cart)

	orderID, route, err := d.loadOrCreateCheckoutRoute(ctx, shopperID, key, fingerprint[:])
	if err != nil {
		return inventory.Reservation{}, err
	}
	if route != primaryRoute {
		return inventory.Reservation{}, fmt.Errorf("checkout inventory route unavailable: %q", route)
	}

	return d.inventory.Reserve(ctx, inventory.ReserveRequest{
		OrderID:        orderID,
		IdempotencyKey: key,
		Items:          items,
		SetupDeadline:  time.Now().UTC().Add(setupWindow),
	})
}

func (d *dependencies) loadOrCreateCheckoutRoute(ctx context.Context, shopperID, key string, fingerprint []byte) (string, string, error) {
	candidate := uuid.NewString()
	var orderID, route string
	var storedFingerprint []byte

	// The conflict branch returns the original route and order ID in the same
	// statement. The write completes before inventory can see the request.
	err := store.RetryPostgresTransaction(ctx, func() error {
		return d.db.QueryRowContext(ctx, `INSERT INTO checkout_requests
			(shopper_id, idempotency_key, fingerprint, order_id, inventory_route) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (shopper_id, idempotency_key) DO UPDATE SET order_id = checkout_requests.order_id
			RETURNING order_id, inventory_route, fingerprint`,
			shopperID, key, fingerprint, candidate, primaryRoute).Scan(&orderID, &route, &storedFingerprint)
	})
	if err != nil {
		return "", "", fmt.Errorf("save checkout route: %w", err)
	}
	if !bytes.Equal(storedFingerprint, fingerprint) {
		return "", "", errIdempotencyConflict
	}
	return orderID, route, nil
}
