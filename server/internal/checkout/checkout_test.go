package checkout_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"groveone/server/internal/checkout"
	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
	"groveone/server/middleware"
	"groveone/server/router"
	"groveone/server/store"
)

const (
	gatewayToken = "checkout-test-gateway-token"
	checkoutPath = "/v1/cart/checkout"
	cart         = `{"items":[{"sku":"apple","quantity":2},{"sku":"pear","quantity":1}]}`
)

func checkoutDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.NewSQLite(t.Context(), filepath.Join(t.TempDir(), "checkout.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	for _, name := range []string{"sqlite/00002_create_inventory.sql", "sqlite/00003_create_checkout_requests.sql", "sqlite/00004_extend_inventory_checkout_and_outbox.sql", "sqlite/00006_add_stock_invariants.sql", "sqlite/00007_create_flash_sale.sql", "orders/00001_create_orders.sql", "orders/00002_create_payment_reconciliations.sql"} {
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

func newCheckoutRouter(db *sql.DB, stock inventory.Service, token string) http.Handler {
	checkouts := checkout.NewDependencies(&checkout.DependenciesConfig{DB: db, Inventory: stock})
	return router.NewDependencies(&router.DependenciesConfig{
		Logger:           zap.NewNop(),
		RequestBodyLimit: middleware.RequestBodyLimit(1024),
		Example:          func(*gin.Context) {},
		CheckoutAuth:     middleware.CheckoutGateway(token),
		Checkout:         checkouts.HandleStartCheckout,
		CheckoutStatus:   checkouts.HandleCheckoutStatus,
	}).New()
}

func request(handler http.Handler, method, path, shopper, authorization, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Shopper-ID", shopper)
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func post(handler http.Handler, shopper, key, body string) *httptest.ResponseRecorder {
	return request(handler, http.MethodPost, checkoutPath, shopper, "Bearer "+gatewayToken, key, body)
}

type accepted struct {
	OrderID   string `json:"order_id"`
	Status    string `json:"status"`
	StatusURL string `json:"status_url"`
}

func requireAccepted(t *testing.T, response *httptest.ResponseRecorder) accepted {
	t.Helper()
	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
	var result accepted
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.NotEmpty(t, result.OrderID)
	require.Equal(t, "order_creation_pending", result.Status)
	require.Equal(t, "/v1/orders/"+result.OrderID, result.StatusURL)
	require.Equal(t, result.StatusURL, response.Header().Get("Location"))
	return result
}

func requireStockReservedOnce(t *testing.T, db *sql.DB) {
	t.Helper()
	var available, events, checkouts int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'apple'`).Scan(&available))
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM inventory_outbox WHERE event_type = 'OrderRequested'`).Scan(&events))
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM checkout_requests`).Scan(&checkouts))
	require.Equal(t, 1, available)
	require.Equal(t, 1, events)
	require.Equal(t, 1, checkouts)
}

func TestConcurrentCheckoutRetriesReserveOnce(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	handlers := []http.Handler{newCheckoutRouter(db, stock, gatewayToken), newCheckoutRouter(db, stock, gatewayToken)}

	const attempts = 12
	responses := make([]*httptest.ResponseRecorder, attempts)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range responses {
		workers.Go(func() {
			<-start
			responses[i] = post(handlers[i%len(handlers)], "shopper-1", "retry-key", cart)
		})
	}
	close(start)
	workers.Wait()

	first := requireAccepted(t, responses[0])
	for _, response := range responses[1:] {
		require.Equal(t, first, requireAccepted(t, response))
	}
	requireStockReservedOnce(t, db)
}

type lostReservationReply struct {
	inventory.Service
}

func (s lostReservationReply) Reserve(ctx context.Context, input inventory.ReserveRequest) (inventory.Reservation, error) {
	_, err := s.Service.Reserve(ctx, input)
	if err != nil {
		return inventory.Reservation{}, err
	}
	return inventory.Reservation{}, errors.New("reservation response lost after commit")
}

func TestCheckoutRecoversLostReplyAfterInventoryCommit(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	lostReply := newCheckoutRouter(db, lostReservationReply{stock}, gatewayToken)
	require.Equal(t, http.StatusServiceUnavailable, post(lostReply, "shopper-1", "retry-key", cart).Code)
	requireStockReservedOnce(t, db)

	var savedID string
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT order_id FROM checkout_requests`).Scan(&savedID))
	restarted := newCheckoutRouter(db, stock, gatewayToken)
	reordered := `{"items":[{"sku":"pear","quantity":1},{"sku":"apple","quantity":1},{"sku":"apple","quantity":1}]}`
	result := requireAccepted(t, post(restarted, "shopper-1", "retry-key", reordered))
	require.Equal(t, savedID, result.OrderID)
	requireStockReservedOnce(t, db)
}

func TestCheckoutScopesKeysAndStatusToAuthenticatedShopper(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	handler := newCheckoutRouter(db, stock, gatewayToken)
	unauthenticated := request(handler, http.MethodPost, checkoutPath, "shopper-1", "Bearer wrong-token", "key", cart)
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code)

	disabled := newCheckoutRouter(db, stock, "")
	require.Equal(t, http.StatusUnauthorized, post(disabled, "shopper-1", "key", cart).Code)

	first := requireAccepted(t, post(handler, "shopper-1", "key", cart))
	oneApple := `{"items":[{"sku":"apple","quantity":1}]}`
	require.Equal(t, http.StatusUnprocessableEntity, post(handler, "shopper-1", "key", oneApple).Code)
	second := requireAccepted(t, post(handler, "shopper-2", "key", oneApple))
	require.NotEqual(t, first.OrderID, second.OrderID)

	owner := request(handler, http.MethodGet, first.StatusURL, "shopper-1", "Bearer "+gatewayToken, "", "")
	require.Equal(t, http.StatusOK, owner.Code)
	require.JSONEq(t, `{"order_id":"`+first.OrderID+`","status":"order_creation_pending","items":[{"sku":"apple","quantity":2},{"sku":"pear","quantity":1}]}`, owner.Body.String())
	other := request(handler, http.MethodGet, first.StatusURL, "shopper-2", "Bearer "+gatewayToken, "", "")
	require.Equal(t, http.StatusNotFound, other.Code)
}

func TestCheckoutValidatesRequestAndRejectsUnavailableStock(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	handler := newCheckoutRouter(db, stock, gatewayToken)

	require.Equal(t, http.StatusBadRequest, post(handler, "shopper", "", cart).Code)
	require.Equal(t, http.StatusBadRequest, post(handler, "shopper", "key", `{"items":[{"sku":"apple","quantity":0}]}`).Code)
	require.Equal(t, http.StatusBadRequest, post(handler, "shopper", "key", cart+" {}").Code)
	require.Equal(t, http.StatusRequestEntityTooLarge, post(handler, "shopper", "key", cart+strings.Repeat(" ", 1024)).Code)
	require.Equal(t, http.StatusConflict, post(handler, "shopper", "key", `{"items":[{"sku":"apple","quantity":4}]}`).Code)
	var available, events int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT available FROM inventory_stock WHERE sku = 'apple'`).Scan(&available))
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM inventory_outbox`).Scan(&events))
	require.Equal(t, 3, available)
	require.Zero(t, events)
}

func TestCheckoutStatusIncludesOrderStateAndPaymentLink(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	orders := order.NewDependencies(&order.DependenciesConfig{DB: db, Inventory: stock})
	checkouts := checkout.NewDependencies(&checkout.DependenciesConfig{DB: db, Inventory: stock, Orders: orders})
	handler := router.NewDependencies(&router.DependenciesConfig{
		Logger:           zap.NewNop(),
		RequestBodyLimit: middleware.RequestBodyLimit(1024),
		Example:          func(*gin.Context) {},
		CheckoutAuth:     middleware.CheckoutGateway(gatewayToken),
		Checkout:         checkouts.HandleStartCheckout,
		CheckoutStatus:   checkouts.HandleCheckoutStatus,
	}).New()

	res := requireAccepted(t, post(handler, "shopper-1", "key-1", cart))
	relayed, err := orders.RelayInventoryOutbox(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, relayed)

	status := request(handler, http.MethodGet, res.StatusURL, "shopper-1", "Bearer "+gatewayToken, "", "")
	require.Equal(t, http.StatusOK, status.Code)
	require.JSONEq(t, `{"order_id":"`+res.OrderID+`","status":"pending_payment","items":[{"sku":"apple","quantity":2},{"sku":"pear","quantity":1}],"payment_link":"https://pay.example.com/sessions/`+res.OrderID+`"}`, status.Body.String())
}
