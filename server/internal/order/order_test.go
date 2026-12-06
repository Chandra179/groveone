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
		"sqlite/00002_create_inventory.sql",
		"sqlite/00003_create_checkout_requests.sql",
		"sqlite/00004_extend_inventory_checkout_and_outbox.sql",
		"sqlite/00006_add_stock_invariants.sql",
		"sqlite/00007_create_flash_sale.sql",
		"orders/00001_create_orders.sql",
		"orders/00002_create_payment_reconciliations.sql",
	}
	for _, name := range migrations {
		migration, readErr := os.ReadFile(filepath.Join("../../store/migrations", name))
		require.NoError(t, readErr)
		up, _, found := strings.Cut(string(migration), "-- +goose Down")
		require.True(t, found)
		_, err = db.ExecContext(t.Context(), up)
		require.NoError(t, err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO inventory_stock (sku, available, stock_total) VALUES ('apple', 3, 3), ('pear', 1, 1)`)
	require.NoError(t, err)
	return db
}

type stubPaymentProvider struct {
	sessionFn func(ctx context.Context, orderID string) (order.PaymentSession, error)
	statusFn  func(ctx context.Context, orderID, sessionID string) (order.PaymentStatus, error)
	refundFn  func(ctx context.Context, orderID, paymentVendorTxID string) error
}

func (s *stubPaymentProvider) RefundPayment(ctx context.Context, orderID, paymentVendorTxID string) error {
	if s.refundFn != nil {
		return s.refundFn(ctx, orderID, paymentVendorTxID)
	}
	return nil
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

	var reconciliationCount int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM payment_reconciliations
		WHERE order_id = 'ord-fail' AND event_id = 'ev-late-paid' AND reason = 'payment_after_release' AND status = 'pending'`).Scan(&reconciliationCount))
	require.Equal(t, 1, reconciliationCount)

	refunded, err := ord.ProcessPendingPaymentReconciliations(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, refunded)
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM payment_reconciliations
		WHERE order_id = 'ord-fail' AND event_id = 'ev-late-paid' AND status = 'completed'`).Scan(&reconciliationCount))
	require.Equal(t, 1, reconciliationCount)

	// The release decision still runs; the refund is a separate track.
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

func TestReconcileStuckOrdersReplaysSavedTask(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:        db,
		Inventory: inv,
		Payment:   &stubPaymentProvider{},
	})

	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-stuck",
		IdempotencyKey: "key-stuck",
		Items:          []inventory.Item{{SKU: "pear", Quantity: 1}},
		SetupDeadline:  time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	require.NoError(t, ord.RecordPaymentEvent(t.Context(), order.PaymentWebhookEvent{
		EventID:           "ev-stuck",
		OrderID:           "ord-stuck",
		PaymentVendorTxID: "tx-stuck",
		Outcome:           order.OutcomePaid,
		OccurredAt:        time.Now().UTC(),
	}))
	_, err = ord.ProcessPendingPaymentEvents(t.Context(), 10)
	require.NoError(t, err)

	got, err := ord.GetOrder(t.Context(), "ord-stuck")
	require.NoError(t, err)
	require.Equal(t, order.StatePaidPendingInventory, got.OrderState)

	report, err := ord.ReconcileStuckOrders(t.Context(), time.Now().UTC().Add(time.Hour), time.Minute, 10)
	require.NoError(t, err)
	require.Len(t, report.Orders, 1)
	require.Equal(t, "commit", report.Orders[0].Action)
	require.Equal(t, 1, report.Repaired)
	require.Empty(t, report.Failures)

	got, err = ord.GetOrder(t.Context(), "ord-stuck")
	require.NoError(t, err)
	require.Equal(t, order.StateFinalized, got.OrderState)

	var pearAvail int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'pear'`).Scan(&pearAvail))
	require.Zero(t, pearAvail)
}

func TestReconcileStuckOrdersReportsMissingTask(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:        db,
		Inventory: inv,
		Payment:   &stubPaymentProvider{},
	})

	now := time.Now().UTC()
	_, err := db.ExecContext(t.Context(), `INSERT INTO orders
		(order_id, idempotency_key, items_json, order_state, created_at, updated_at)
		VALUES ('ord-no-task', 'key-no-task', '[]', ?, ?, ?)`,
		order.StatePaidPendingInventory, now.Format(time.RFC3339Nano), now.Add(-time.Hour).Format(time.RFC3339Nano))
	require.NoError(t, err)

	report, err := ord.ReconcileStuckOrders(t.Context(), now, time.Minute, 10)
	require.NoError(t, err)
	require.Len(t, report.Orders, 1)
	require.Equal(t, "missing", report.Orders[0].TaskStatus)
	require.Zero(t, report.Repaired)
	require.Len(t, report.Failures, 1)
	require.Contains(t, report.Failures[0], "inventory task missing")
}

func TestLatePaymentRefundRetriesUntilProviderSucceeds(t *testing.T) {
	db := orderDB(t)
	inv := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	refundCalls := 0
	provider := &stubPaymentProvider{
		refundFn: func(_ context.Context, _, _ string) error {
			refundCalls++
			if refundCalls == 1 {
				return errors.New("refund provider unavailable")
			}
			return nil
		},
	}
	ord := order.NewDependencies(&order.DependenciesConfig{
		DB:            db,
		Inventory:     inv,
		Payment:       provider,
		WebhookSecret: webhookSecret,
	})

	_, err := inv.Reserve(t.Context(), inventory.ReserveRequest{
		OrderID:        "ord-refund",
		IdempotencyKey: "key-refund",
		Items:          []inventory.Item{{SKU: "pear", Quantity: 1}},
		SetupDeadline:  time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	require.NoError(t, ord.RecordPaymentEvent(t.Context(), order.PaymentWebhookEvent{
		EventID:           "ev-refund-fail",
		OrderID:           "ord-refund",
		PaymentVendorTxID: "tx-refund-fail",
		Outcome:           order.OutcomeFailed,
		OccurredAt:        time.Now().UTC(),
	}))
	_, err = ord.ProcessPendingPaymentEvents(t.Context(), 10)
	require.NoError(t, err)
	_, err = ord.ProcessPendingInventoryTasks(t.Context(), 10)
	require.NoError(t, err)
	_, err = ord.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)

	require.NoError(t, ord.RecordPaymentEvent(t.Context(), order.PaymentWebhookEvent{
		EventID:           "ev-refund-late",
		OrderID:           "ord-refund",
		PaymentVendorTxID: "tx-refund-late",
		Outcome:           order.OutcomePaid,
		OccurredAt:        time.Now().UTC(),
	}))
	_, err = ord.ProcessPendingPaymentEvents(t.Context(), 10)
	require.NoError(t, err)

	completed, err := ord.ProcessPendingPaymentReconciliations(t.Context(), 10)
	require.Error(t, err)
	require.Zero(t, completed)

	var status, lastError string
	var attempts int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT status, attempts, last_error
		FROM payment_reconciliations WHERE event_id = 'ev-refund-late'`).Scan(&status, &attempts, &lastError))
	require.Equal(t, "pending", status)
	require.Equal(t, 1, attempts)
	require.Contains(t, lastError, "refund provider unavailable")

	completed, err = ord.ProcessPendingPaymentReconciliations(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, completed)
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT status, attempts
		FROM payment_reconciliations WHERE event_id = 'ev-refund-late'`).Scan(&status, &attempts))
	require.Equal(t, "completed", status)
	require.Equal(t, 2, attempts)
}
