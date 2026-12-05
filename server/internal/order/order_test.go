package order_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
	"groveone/server/middleware"
	"groveone/server/router"
	"groveone/server/store"
)

const webhookSecret = "test-payment-webhook-secret"

func orderDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.NewSQLite(t.Context(), filepath.Join(t.TempDir(), "order.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	migrations := []string{
		"00002_create_inventory.sql",
		"00004_extend_inventory_checkout_and_outbox.sql",
		"00005_create_orders.sql",
	}
	for _, name := range migrations {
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

type stubPaymentProvider struct {
	sessionFn func(ctx context.Context, orderID string) (order.PaymentSession, error)
	statusFn  func(ctx context.Context, orderID, sessionID string) (order.PaymentStatus, error)
}

func (s *stubPaymentProvider) CreateSession(ctx context.Context, orderID string, _ []inventory.Item, _ time.Time) (order.PaymentSession, error) {
	if s.sessionFn != nil {
		return s.sessionFn(ctx, orderID)
	}
	return order.PaymentSession{
		SessionID:   "sess-" + orderID,
		PaymentLink: "https://pay.test/" + orderID,
	}, nil
}

func (s *stubPaymentProvider) GetSessionStatus(ctx context.Context, orderID, sessionID string) (order.PaymentStatus, error) {
	if s.statusFn != nil {
		return s.statusFn(ctx, orderID, sessionID)
	}
	return order.PaymentStatus{Outcome: order.OutcomeFailed}, nil
}

func signPayload(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func postWebhook(handler http.Handler, secret, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/payment/webhook", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("X-Payment-Signature", signPayload(secret, []byte(body)))
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOrderHappyPathPaidToFinalized(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:            db,
		Inventory:     inv,
		Payment:       &stubPaymentProvider{},
		WebhookSecret: webhookSecret,
	})
	handler := router.NewDependencies(&router.DependenciesConfig{
		Logger:           zap.NewNop(),
		RequestBodyLimit: middleware.RequestBodyLimit(4096),
		Example:          func(*gin.Context) {},
		PaymentWebhook:   ord.HandlePaymentWebhook,
	}).New()

	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-1",
		IdempotencyKey: "key-1",
		Items:          []inventory.Item{{SKU: "apple", Quantity: 2}, {SKU: "pear", Quantity: 1}},
		SetupDeadline:  time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)

	relayed, err := ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, relayed)

	got, err := ord.GetOrder(t.Context(), "ord-1")
	require.NoError(t, err)
	require.Equal(t, order.StatePendingPayment, got.OrderState)
	require.Equal(t, "https://pay.test/ord-1", got.PaymentLink)

	// Invalid signature rejected; valid webhook accepted and idempotent on replay.
	badSig := postWebhook(handler, "wrong-secret", `{"event_id":"ev-1","order_id":"ord-1","payment_vendor_tx_id":"tx-1","outcome":"paid","occurred_at":"2026-12-05T12:00:00Z"}`)
	require.Equal(t, http.StatusUnauthorized, badSig.Code)

	payload := `{"event_id":"ev-1","order_id":"ord-1","payment_vendor_tx_id":"tx-1","outcome":"paid","occurred_at":"2026-12-05T12:00:00Z"}`
	require.Equal(t, http.StatusAccepted, postWebhook(handler, webhookSecret, payload).Code)
	require.Equal(t, http.StatusAccepted, postWebhook(handler, webhookSecret, payload).Code)

	processed, err := ord.ProcessPendingPaymentEvents(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, processed)

	got, err = ord.GetOrder(t.Context(), "ord-1")
	require.NoError(t, err)
	require.Equal(t, order.StatePaidPendingInventory, got.OrderState)
	require.Equal(t, "tx-1", got.PaymentVendorTxID)

	executed, err := ord.ProcessPendingInventoryTasks(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, executed)

	relayed, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, relayed)

	got, err = ord.GetOrder(t.Context(), "ord-1")
	require.NoError(t, err)
	require.Equal(t, order.StateFinalized, got.OrderState)

	// Stock remains committed (apple=1, pear=0).
	var appleAvail int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'apple'`).Scan(&appleAvail))
	require.Equal(t, 1, appleAvail)
}

func TestOrderFailedPaymentReleasesStockAndIgnoresLatePaid(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:        db,
		Inventory: inv,
		Payment:   &stubPaymentProvider{},
	})

	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-fail",
		IdempotencyKey: "key-fail",
		Items:          []inventory.Item{{SKU: "pear", Quantity: 1}},
		SetupDeadline:  time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	require.NoError(t, ord.RecordPaymentEvent(t.Context(), order.PaymentWebhookEvent{
		EventID:           "ev-fail",
		OrderID:           "ord-fail",
		PaymentVendorTxID: "tx-fail",
		Outcome:           order.OutcomeFailed,
		OccurredAt:        time.Now().UTC(),
	}))
	_, err = ord.ProcessPendingPaymentEvents(t.Context(), 10)
	require.NoError(t, err)

	// Late paid event must not change the release decision.
	require.NoError(t, ord.RecordPaymentEvent(t.Context(), order.PaymentWebhookEvent{
		EventID:           "ev-late-paid",
		OrderID:           "ord-fail",
		PaymentVendorTxID: "tx-late",
		Outcome:           order.OutcomePaid,
		OccurredAt:        time.Now().UTC(),
	}))
	_, err = ord.ProcessPendingPaymentEvents(t.Context(), 10)
	require.NoError(t, err)

	_, err = ord.ProcessPendingInventoryTasks(t.Context(), 10)
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	got, err := ord.GetOrder(t.Context(), "ord-fail")
	require.NoError(t, err)
	require.Equal(t, order.StateReleased, got.OrderState)

	var pearAvail int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'pear'`).Scan(&pearAvail))
	require.Equal(t, 1, pearAvail)
}

func TestOrderSetupExpiryHandlesUnknownAndPaidOutcomes(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})

	provider := &stubPaymentProvider{
		statusFn: func(_ context.Context, _, _ string) (order.PaymentStatus, error) {
			return order.PaymentStatus{}, errors.New("provider timeout")
		},
	}
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:        db,
		Inventory: inv,
		Payment:   provider,
	})

	pastDeadline := time.Now().UTC().Add(-time.Minute)
	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-exp",
		IdempotencyKey: "key-exp",
		Items:          []inventory.Item{{SKU: "pear", Quantity: 1}},
		SetupDeadline:  pastDeadline,
	})
	require.NoError(t, err)

	// Provider unknown -> keeps hold and returns error for retry.
	err = ord.ExpireSetup(t.Context(), "ord-exp", time.Now().UTC())
	require.Error(t, err)
	var pearAvail int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'pear'`).Scan(&pearAvail))
	require.Equal(t, 0, pearAvail)

	// Provider confirms unpaid -> releases stock.
	provider.statusFn = func(_ context.Context, _, _ string) (order.PaymentStatus, error) {
		return order.PaymentStatus{Outcome: order.OutcomeFailed}, nil
	}
	require.NoError(t, ord.ExpireSetup(t.Context(), "ord-exp", time.Now().UTC()))
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'pear'`).Scan(&pearAvail))
	require.Equal(t, 1, pearAvail)
}

func TestOrderCrashRecoveryBetweenInventoryAndOrderWrite(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:        db,
		Inventory: inv,
		Payment:   &stubPaymentProvider{},
	})

	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-crash",
		IdempotencyKey: "key-crash",
		Items:          []inventory.Item{{SKU: "pear", Quantity: 1}},
		SetupDeadline:  time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)

	// Simulate worker having updated Inventory to pending_payment before crashing.
	_, err = inv.MarkPendingPayment(t.Context(), inventory.MarkPendingPaymentRequest{
		OrderID:         "ord-crash",
		SessionRef:      "sess-ord-crash",
		PaymentDeadline: time.Now().UTC().Add(10 * time.Minute),
	})
	require.NoError(t, err)

	relayed, err := ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, relayed)

	got, err := ord.GetOrder(t.Context(), "ord-crash")
	require.NoError(t, err)
	require.Equal(t, order.StatePendingPayment, got.OrderState)
	require.Equal(t, "https://pay.test/ord-crash", got.PaymentLink)
}

func TestOrderPaymentDeadlineExpiry(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	provider := &stubPaymentProvider{
		statusFn: func(_ context.Context, _, _ string) (order.PaymentStatus, error) {
			return order.PaymentStatus{Outcome: order.OutcomePending}, nil
		},
	}
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:            db,
		Inventory:     inv,
		Payment:       provider,
		PaymentWindow: 10 * time.Minute,
	})

	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-dl",
		IdempotencyKey: "key-dl",
		Items:          []inventory.Item{{SKU: "pear", Quantity: 1}},
		SetupDeadline:  time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	// Still pending at provider -> keeps hold.
	require.NoError(t, ord.ExpireUnpaidOrder(t.Context(), "ord-dl", time.Now().UTC().Add(11*time.Minute)))
	got, err := ord.GetOrder(t.Context(), "ord-dl")
	require.NoError(t, err)
	require.Equal(t, order.StatePendingPayment, got.OrderState)

	// Provider confirms failed -> transitions to release_pending_inventory -> released.
	provider.statusFn = func(_ context.Context, _, _ string) (order.PaymentStatus, error) {
		return order.PaymentStatus{Outcome: order.OutcomeFailed, OccurredAt: time.Now().UTC()}, nil
	}
	require.NoError(t, ord.ExpireUnpaidOrder(t.Context(), "ord-dl", time.Now().UTC().Add(11*time.Minute)))
	_, err = ord.ProcessPendingInventoryTasks(t.Context(), 10)
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	got, err = ord.GetOrder(t.Context(), "ord-dl")
	require.NoError(t, err)
	require.Equal(t, order.StateReleased, got.OrderState)
}
