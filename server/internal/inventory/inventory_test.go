package inventory_test

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"groveone/server/internal/inventory"
	"groveone/server/store"
)

func inventoryDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.NewSQLite(t.Context(), filepath.Join(t.TempDir(), "inventory.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	for _, name := range []string{"00002_create_inventory.sql", "00004_extend_inventory_checkout_and_outbox.sql"} {
		migration, readErr := os.ReadFile(filepath.Join("../../store/migrations/sqlite", name))
		require.NoError(t, readErr)
		up, _, found := strings.Cut(string(migration), "-- +goose Down")
		require.True(t, found)
		_, err = db.ExecContext(t.Context(), up)
		require.NoError(t, err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO inventory_stock (sku, available) VALUES ('apple', 3), ('pear', 1)`)
	require.NoError(t, err)
	return db
}

func request(orderID string, items ...inventory.Item) inventory.ReserveRequest {
	return inventory.ReserveRequest{
		OrderID: orderID, IdempotencyKey: "key-" + orderID, Items: items,
		SetupDeadline: time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC),
	}
}

func requireEventCount(t *testing.T, db *sql.DB, orderID, kind string, want int) {
	t.Helper()
	var count int
	err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM inventory_outbox WHERE order_id = ? AND event_type = ?`, orderID, kind).Scan(&count)
	require.NoError(t, err)
	require.Equal(t, want, count)
}

func TestReserveRecordsCheckoutAndEvent(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	items := []inventory.Item{{SKU: "apple", Quantity: 2}, {SKU: "pear", Quantity: 1}}
	input := request("order-1", items...)
	reservation, err := service.Reserve(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, input.OrderID, reservation.OrderID)
	require.Equal(t, input.SetupDeadline, reservation.SetupDeadline)
	require.Equal(t, "order_creation_pending", reservation.CheckoutState)
	require.Equal(t, items, reservation.Items)

	var payload []byte
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT payload FROM inventory_outbox
		WHERE order_id = ? AND event_type = 'OrderRequested'`, input.OrderID).Scan(&payload))
	var event struct {
		RequestedAt    time.Time        `json:"requested_at"`
		EventID        string           `json:"event_id"`
		OrderID        string           `json:"order_id"`
		IdempotencyKey string           `json:"idempotency_key"`
		Items          []inventory.Item `json:"items"`
	}
	require.NoError(t, json.Unmarshal(payload, &event))
	require.NotEmpty(t, event.EventID)
	require.Equal(t, input.OrderID, event.OrderID)
	require.Equal(t, input.IdempotencyKey, event.IdempotencyKey)
	require.Equal(t, items, event.Items)
	require.False(t, event.RequestedAt.IsZero())
	requireEventCount(t, db, input.OrderID, "OrderRequested", 1)

	_, err = service.Reserve(t.Context(), request("order-2", inventory.Item{SKU: "apple", Quantity: 1}))
	require.NoError(t, err)
	_, err = service.Reserve(t.Context(), request("order-3", inventory.Item{SKU: "apple", Quantity: 1}))
	require.ErrorIs(t, err, inventory.ErrInsufficientStock)
}

func TestReserveRollsBackUnavailableCart(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	input := request("order-1", inventory.Item{SKU: "apple", Quantity: 3}, inventory.Item{SKU: "pear", Quantity: 2})
	_, err := service.Reserve(t.Context(), input)
	require.ErrorIs(t, err, inventory.ErrInsufficientStock)
	requireEventCount(t, db, input.OrderID, "OrderRequested", 0)

	// Reusing the order ID and all three apples proves the failed workflow and stock update were rolled back.
	_, err = service.Reserve(t.Context(), request(input.OrderID,
		inventory.Item{SKU: "apple", Quantity: 3}, inventory.Item{SKU: "pear", Quantity: 1}))
	require.NoError(t, err)
}

func TestReserveReplaysStoredReservation(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	input := request("order-1", inventory.Item{SKU: "pear", Quantity: 1}, inventory.Item{SKU: "apple", Quantity: 2})
	first, err := service.Reserve(t.Context(), input)
	require.NoError(t, err)

	// Construct another module to exercise the persisted workflow rather than process-local state.
	restarted := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	retry := request(input.OrderID, inventory.Item{SKU: "apple", Quantity: 1},
		inventory.Item{SKU: "pear", Quantity: 1}, inventory.Item{SKU: "apple", Quantity: 1})
	retry.SetupDeadline = input.SetupDeadline.Add(time.Minute)
	replayed, err := restarted.Reserve(t.Context(), retry)
	require.NoError(t, err)
	require.Equal(t, first, replayed)

	_, err = restarted.Reserve(t.Context(), request(input.OrderID, inventory.Item{SKU: "apple", Quantity: 1}))
	require.ErrorIs(t, err, inventory.ErrReservationConflict)
	requireEventCount(t, db, input.OrderID, "OrderRequested", 1)
	_, err = restarted.Reserve(t.Context(), request("order-2", inventory.Item{SKU: "apple", Quantity: 1}))
	require.NoError(t, err)
}

func TestConcurrentReservationsCannotOversell(t *testing.T) {
	db := inventoryDB(t)
	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()

	// Hold a writer lock on a third connection so the requests can overlap
	// even on SQLite builds that default to a zero busy timeout.
	lock, err := conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback() }()
	_, err = lock.ExecContext(t.Context(), `UPDATE inventory_stock SET available = 1 WHERE sku = 'pear'`)
	require.NoError(t, err)

	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, id := range []string{"order-a", "order-b"} {
		go func() {
			<-start
			_, err := service.Reserve(t.Context(), request(id, inventory.Item{SKU: "pear", Quantity: 1}))
			results <- err
		}()
	}
	close(start)
	require.Eventually(t, func() bool { return db.Stats().OpenConnections >= 3 || len(results) > 0 }, time.Second, time.Millisecond)
	require.NoError(t, lock.Rollback())

	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, inventory.ErrInsufficientStock)
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM inventory_outbox WHERE event_type = 'OrderRequested'`).Scan(&count))
	require.Equal(t, 1, count)
}

func TestCommitKeepsStockUnavailable(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	_, err := service.Reserve(t.Context(), request("order-1", inventory.Item{SKU: "pear", Quantity: 1}))
	require.NoError(t, err)
	require.NoError(t, service.Commit(t.Context(), "order-1"))
	require.NoError(t, service.Commit(t.Context(), "order-1"))
	require.ErrorIs(t, service.Release(t.Context(), "order-1"), inventory.ErrSettlementConflict)
	requireEventCount(t, db, "order-1", "InventoryCommitted", 1)
	requireEventCount(t, db, "order-1", "InventoryReleased", 0)

	_, err = service.Reserve(t.Context(), request("order-2", inventory.Item{SKU: "pear", Quantity: 1}))
	require.ErrorIs(t, err, inventory.ErrInsufficientStock)
}

func TestReleaseRestoresEachSKUOnce(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	input := request("order-1", inventory.Item{SKU: "apple", Quantity: 3}, inventory.Item{SKU: "pear", Quantity: 1})
	_, err := service.Reserve(t.Context(), input)
	require.NoError(t, err)
	require.NoError(t, service.Release(t.Context(), input.OrderID))
	require.NoError(t, service.Release(t.Context(), input.OrderID))
	require.ErrorIs(t, service.Commit(t.Context(), input.OrderID), inventory.ErrSettlementConflict)
	require.ErrorIs(t, service.Release(t.Context(), "unknown"), inventory.ErrReservationNotFound)
	requireEventCount(t, db, input.OrderID, "InventoryReleased", 1)
	requireEventCount(t, db, input.OrderID, "InventoryCommitted", 0)

	_, err = service.Reserve(t.Context(), request("order-2", input.Items...))
	require.NoError(t, err)
	for _, item := range input.Items {
		_, err := service.Reserve(t.Context(), request("order-3", inventory.Item{SKU: item.SKU, Quantity: 1}))
		require.ErrorIs(t, err, inventory.ErrInsufficientStock)
	}
}

func TestOutboxFailureRollsBackStockAndHolds(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	input := request("order-1", inventory.Item{SKU: "pear", Quantity: 1})

	_, err := db.ExecContext(t.Context(), `CREATE TRIGGER reject_inventory_events BEFORE INSERT ON inventory_outbox
		BEGIN SELECT RAISE(ABORT, 'outbox write failed'); END`)
	require.NoError(t, err)
	_, err = service.Reserve(t.Context(), input)
	require.ErrorContains(t, err, "outbox write failed")
	require.ErrorIs(t, service.Commit(t.Context(), input.OrderID), inventory.ErrReservationNotFound)

	_, err = db.ExecContext(t.Context(), "DROP TRIGGER reject_inventory_events")
	require.NoError(t, err)
	_, err = service.Reserve(t.Context(), input)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `CREATE TRIGGER reject_inventory_events BEFORE INSERT ON inventory_outbox
		WHEN NEW.event_type = 'InventoryReleased' BEGIN SELECT RAISE(ABORT, 'outbox write failed'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, service.Release(t.Context(), input.OrderID), "outbox write failed")
	_, err = service.Reserve(t.Context(), request("order-2", input.Items...))
	require.ErrorIs(t, err, inventory.ErrInsufficientStock)

	_, err = db.ExecContext(t.Context(), "DROP TRIGGER reject_inventory_events")
	require.NoError(t, err)
	require.NoError(t, service.Release(t.Context(), input.OrderID))
	requireEventCount(t, db, input.OrderID, "InventoryReleased", 1)
}

func TestCompetingSettlementDecisionsProduceOneResult(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	input := request("order-1", inventory.Item{SKU: "pear", Quantity: 1})
	_, err := service.Reserve(t.Context(), input)
	require.NoError(t, err)

	start := make(chan struct{})
	committed, released := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		committed <- service.Commit(t.Context(), input.OrderID)
	}()
	go func() {
		<-start
		released <- service.Release(t.Context(), input.OrderID)
	}()
	close(start)
	commitErr, releaseErr := <-committed, <-released
	_, err = service.Reserve(t.Context(), request("order-2", input.Items...))
	if commitErr == nil {
		require.ErrorIs(t, releaseErr, inventory.ErrSettlementConflict)
		require.ErrorIs(t, err, inventory.ErrInsufficientStock)
		requireEventCount(t, db, input.OrderID, "InventoryCommitted", 1)
		requireEventCount(t, db, input.OrderID, "InventoryReleased", 0)
	} else {
		require.ErrorIs(t, commitErr, inventory.ErrSettlementConflict)
		require.NoError(t, releaseErr)
		require.NoError(t, err)
		requireEventCount(t, db, input.OrderID, "InventoryCommitted", 0)
		requireEventCount(t, db, input.OrderID, "InventoryReleased", 1)
	}
}

func TestCheckoutLifecycleTransitionsAndOutboxRelay(t *testing.T) {
	db := inventoryDB(t)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	req := request("order-life", inventory.Item{SKU: "pear", Quantity: 1})
	_, err := service.Reserve(t.Context(), req)
	require.NoError(t, err)

	events, err := service.ListPendingOutboxEvents(t.Context(), "OrderRequested", 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.NoError(t, service.MarkOutboxDispatched(t.Context(), events[0].EventID))
	events, err = service.ListPendingOutboxEvents(t.Context(), "OrderRequested", 10)
	require.NoError(t, err)
	require.Empty(t, events)

	paymentDeadline := req.SetupDeadline.Add(10 * time.Minute)
	updated, err := service.MarkPendingPayment(t.Context(), inventory.MarkPendingPaymentRequest{
		OrderID:         req.OrderID,
		SessionRef:      "sess-1",
		PaymentDeadline: paymentDeadline,
	})
	require.NoError(t, err)
	require.Equal(t, "pending_payment", updated.CheckoutState)
	require.Equal(t, "sess-1", updated.SessionRef)
	require.Equal(t, paymentDeadline, updated.PaymentDeadline)

	// Idempotent replay with same session ref succeeds; different session ref or expire fails.
	replayed, err := service.MarkPendingPayment(t.Context(), inventory.MarkPendingPaymentRequest{
		OrderID:         req.OrderID,
		SessionRef:      "sess-1",
		PaymentDeadline: paymentDeadline,
	})
	require.NoError(t, err)
	require.Equal(t, updated, replayed)

	_, err = service.ExpireCheckout(t.Context(), req.OrderID, req.SetupDeadline.Add(time.Minute))
	require.ErrorIs(t, err, inventory.ErrCheckoutStateConflict)

	// Separate checkout can expire once past setup deadline.
	req2 := request("order-exp", inventory.Item{SKU: "apple", Quantity: 1})
	_, err = service.Reserve(t.Context(), req2)
	require.NoError(t, err)
	_, err = service.ExpireCheckout(t.Context(), req2.OrderID, req2.SetupDeadline.Add(-time.Second))
	require.ErrorIs(t, err, inventory.ErrCheckoutStateConflict)
	expired, err := service.ExpireCheckout(t.Context(), req2.OrderID, req2.SetupDeadline)
	require.NoError(t, err)
	require.Equal(t, "expired", expired.CheckoutState)
	_, err = service.MarkPendingPayment(t.Context(), inventory.MarkPendingPaymentRequest{
		OrderID:         req2.OrderID,
		SessionRef:      "sess-2",
		PaymentDeadline: paymentDeadline,
	})
	require.ErrorIs(t, err, inventory.ErrSetupExpired)
}
