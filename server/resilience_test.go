package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"groveone/server/internal/checkout"
	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
	"groveone/server/internal/testpg"
	"groveone/server/middleware"
	"groveone/server/router"
	"groveone/server/store"
)

const resilienceGatewayToken = "resilience-test-token"

// TestCheckoutSurvivesOrderDatabaseOutage proves the design goal: checkout only
// needs the Inventory Database and its outbox to accept an order. While the
// Order Database is closed, checkout still returns 202, the hold is durable, and
// order creation catches up once the Order Database returns.
func TestCheckoutSurvivesOrderDatabaseOutage(t *testing.T) {
	inventoryDB := testpg.Open(t, store.InventoryDB).DB
	_, err := inventoryDB.ExecContext(t.Context(),
		`INSERT INTO inventory_stock (sku, available, stock_total) VALUES ('apple', 3, 3)`)
	require.NoError(t, err)

	orderFixture := testpg.Open(t, store.OrdersDB)
	orderDB := orderFixture.DB

	inventoryDeps := inventory.NewDependencies(&inventory.DependenciesConfig{DB: inventoryDB})
	orderDeps := order.NewDependencies(&order.DependenciesConfig{
		DB:        orderDB,
		Inventory: inventoryDeps,
	})
	checkoutDeps := checkout.NewDependencies(&checkout.DependenciesConfig{
		DB:        inventoryDB,
		Inventory: inventoryDeps,
		Orders:    orderDeps,
	})
	handler := router.NewDependencies(&router.DependenciesConfig{
		Logger:           zap.NewNop(),
		RequestBodyLimit: middleware.RequestBodyLimit(1024),
		Example:          func(*gin.Context) {},
		CheckoutAuth:     middleware.CheckoutGateway(resilienceGatewayToken),
		Checkout:         checkoutDeps.HandleStartCheckout,
		CheckoutStatus:   checkoutDeps.HandleCheckoutStatus,
	}).New()

	// Simulate an Order Database outage after the Inventory Database is ready.
	require.NoError(t, orderDB.Close())

	body := `{"items":[{"sku":"apple","quantity":2}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/cart/checkout", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "resilience-key")
	req.Header.Set("Authorization", "Bearer "+resilienceGatewayToken)
	req.Header.Set("X-Shopper-ID", "shopper-1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
	var accepted struct {
		OrderID string `json:"order_id"`
		Status  string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &accepted))
	require.NotEmpty(t, accepted.OrderID)
	require.Equal(t, "order_creation_pending", accepted.Status)

	var available, events int
	require.NoError(t, inventoryDB.QueryRowContext(t.Context(),
		`SELECT available FROM inventory_stock WHERE sku = 'apple'`).Scan(&available))
	require.NoError(t, inventoryDB.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM inventory_outbox WHERE event_type = 'OrderRequested'`).Scan(&events))
	require.Equal(t, 1, available)
	require.Equal(t, 1, events)

	// Status must degrade to Inventory instead of failing with the Order DB down.
	statusReq := httptest.NewRequest(http.MethodGet, "/v1/orders/"+accepted.OrderID, nil)
	statusReq.Header.Set("Authorization", "Bearer "+resilienceGatewayToken)
	statusReq.Header.Set("X-Shopper-ID", "shopper-1")
	statusResponse := httptest.NewRecorder()
	handler.ServeHTTP(statusResponse, statusReq)
	require.Equal(t, http.StatusOK, statusResponse.Code, statusResponse.Body.String())
	require.JSONEq(t, `{"order_id":"`+accepted.OrderID+`","status":"order_creation_pending","items":[{"sku":"apple","quantity":2}]}`,
		statusResponse.Body.String())

	// Restore the Order Database and prove the outbox catches up.
	restoredOrderDB, err := store.NewPostgres(t.Context(), orderFixture.DSN)
	require.NoError(t, err)
	defer func() { _ = restoredOrderDB.Close() }()

	restoredOrders := order.NewDependencies(&order.DependenciesConfig{
		DB:        restoredOrderDB,
		Inventory: inventoryDeps,
	})
	relayed, err := restoredOrders.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, relayed)

	created, err := restoredOrders.GetOrder(t.Context(), accepted.OrderID)
	require.NoError(t, err)
	require.Equal(t, order.StatePendingPayment, created.OrderState)
	require.NotEmpty(t, created.PaymentLink)
}
