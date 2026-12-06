package checkout_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"groveone/server/internal/checkout"
	"groveone/server/internal/inventory"
	"groveone/server/middleware"
	"groveone/server/router"
)

const flashSalePath = "/v1/flash-sale/checkout"

func newFlashSaleRouter(db *sql.DB, stock inventory.Service, token string) http.Handler {
	checkouts := checkout.NewDependencies(&checkout.DependenciesConfig{DB: db, Inventory: stock})
	return router.NewDependencies(&router.DependenciesConfig{
		Logger:           zap.NewNop(),
		RequestBodyLimit: middleware.RequestBodyLimit(1024),
		Example:          func(*gin.Context) {},
		CheckoutAuth:     middleware.CheckoutGateway(token),
		FlashSale:        checkouts.HandleStartFlashSaleCheckout,
		CheckoutStatus:   checkouts.HandleCheckoutStatus,
	}).New()
}

func postFlash(handler http.Handler, shopper, key, body string) *httptest.ResponseRecorder {
	return request(handler, http.MethodPost, flashSalePath, shopper, "Bearer "+gatewayToken, key, body)
}

func TestFlashSaleSpreadsBucketsAndRejectsSoldOut(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	require.NoError(t, stock.ProvisionBuckets(t.Context(), "drop", 2, 1))
	handler := newFlashSaleRouter(db, stock, gatewayToken)

	body := `{"items":[{"sku":"drop","quantity":1}]}`
	require.Equal(t, http.StatusAccepted, postFlash(handler, "shopper-1", "key-1", body).Code)
	require.Equal(t, http.StatusAccepted, postFlash(handler, "shopper-2", "key-2", body).Code)

	soldOut := postFlash(handler, "shopper-3", "key-3", body)
	require.Equal(t, http.StatusConflict, soldOut.Code)
	require.JSONEq(t, `{"error":"sold_out"}`, soldOut.Body.String())

	buckets, err := stock.ListBuckets(t.Context(), "drop")
	require.NoError(t, err)
	require.Len(t, buckets, 2)
	for _, bucket := range buckets {
		require.Zero(t, bucket.Available, "bucket %d", bucket.BucketID)
	}

	var holds, reserved int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM bucket_holds WHERE inventory_id = 'drop' AND state = 'reserved'`).Scan(&holds))
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM checkout_requests WHERE inventory_id = 'drop' AND attempt_state = 'reserved'`).Scan(&reserved))
	require.Equal(t, 2, holds)
	require.Equal(t, 2, reserved)
}

// lostBucketReply commits the reservation but reports a lost reply.
type lostBucketReply struct {
	inventory.Service
	calls int
}

func (s *lostBucketReply) ReserveBucket(ctx context.Context, input inventory.BucketReserveRequest) (inventory.Reservation, error) {
	s.calls++
	reservation, err := s.Service.ReserveBucket(ctx, input)
	if err != nil {
		return inventory.Reservation{}, err
	}
	if s.calls == 1 {
		return inventory.Reservation{}, errors.New("bucket reservation reply lost after commit")
	}
	return reservation, nil
}

func TestFlashSaleRetryRecoversCommittedAttempt(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	require.NoError(t, stock.ProvisionBuckets(t.Context(), "drop", 1, 1))
	flaky := &lostBucketReply{Service: stock}
	handler := newFlashSaleRouter(db, flaky, gatewayToken)

	body := `{"items":[{"sku":"drop","quantity":1}]}`
	require.Equal(t, http.StatusServiceUnavailable, postFlash(handler, "shopper-1", "retry-key", body).Code)

	// The shard committed, so the retry replays the same saved attempt instead
	// of reserving a second unit.
	result := postFlash(handler, "shopper-1", "retry-key", body)
	require.Equal(t, http.StatusAccepted, result.Code, result.Body.String())
	require.Equal(t, 2, flaky.calls)

	buckets, err := stock.ListBuckets(t.Context(), "drop")
	require.NoError(t, err)
	require.Zero(t, buckets[0].Available)
	var holds int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM bucket_holds WHERE inventory_id = 'drop' AND state = 'reserved'`).Scan(&holds))
	require.Equal(t, 1, holds)
}

// firstBucketRejected models a stale routing estimate: the chosen bucket
// durably rejects, so the router advances to another bucket.
type firstBucketRejected struct {
	inventory.Service
	calls int
}

func (s *firstBucketRejected) ReserveBucket(ctx context.Context, input inventory.BucketReserveRequest) (inventory.Reservation, error) {
	s.calls++
	if s.calls == 1 {
		return inventory.Reservation{}, inventory.ErrInsufficientStock
	}
	return s.Service.ReserveBucket(ctx, input)
}

func TestFlashSaleAdvancesAfterConfirmedRejection(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	require.NoError(t, stock.ProvisionBuckets(t.Context(), "drop", 2, 1))
	flaky := &firstBucketRejected{Service: stock}
	handler := newFlashSaleRouter(db, flaky, gatewayToken)

	body := `{"items":[{"sku":"drop","quantity":1}]}`
	result := postFlash(handler, "shopper-1", "key-1", body)
	require.Equal(t, http.StatusAccepted, result.Code, result.Body.String())
	require.Equal(t, 2, flaky.calls)

	var bucketID, attemptVersion int
	var attemptState string
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT bucket_id, attempt_version, attempt_state
		FROM checkout_requests WHERE inventory_id = 'drop'`).Scan(&bucketID, &attemptVersion, &attemptState))
	require.Equal(t, 2, bucketID)
	require.Equal(t, 2, attemptVersion)
	require.Equal(t, "reserved", attemptState)

	buckets, err := stock.ListBuckets(t.Context(), "drop")
	require.NoError(t, err)
	require.Equal(t, int64(1), buckets[0].Available)
	require.Zero(t, buckets[1].Available)
}

func TestFlashSaleRejectsMultiSKURequest(t *testing.T) {
	db := checkoutDB(t)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	require.NoError(t, stock.ProvisionBuckets(t.Context(), "drop", 2, 1))
	handler := newFlashSaleRouter(db, stock, gatewayToken)

	body := `{"items":[{"sku":"drop","quantity":1},{"sku":"apple","quantity":1}]}`
	require.Equal(t, http.StatusBadRequest, postFlash(handler, "shopper-1", "key-1", body).Code)
}
