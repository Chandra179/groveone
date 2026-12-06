package inventory

import (
	"context"
	"time"
)

type Service interface {
	Reserve(ctx context.Context, input ReserveRequest) (Reservation, error)
	ReserveBucket(ctx context.Context, input BucketReserveRequest) (Reservation, error)
	ProvisionBuckets(ctx context.Context, inventoryID string, shardCount int, unitsPerBucket int64) error
	ListBuckets(ctx context.Context, inventoryID string) ([]Bucket, error)
	SetBucketReservationsPaused(ctx context.Context, inventoryID string, bucketID int64, paused bool) error
	CheckSoldOut(ctx context.Context, inventoryID string, now time.Time) (SoldOutStatus, error)
	GetReservation(ctx context.Context, orderID string) (Reservation, error)
	MarkPendingPayment(ctx context.Context, input MarkPendingPaymentRequest) (Reservation, error)
	ExpireCheckout(ctx context.Context, orderID string, now time.Time) (Reservation, error)
	ListCheckoutsRequiringSetupExpiry(ctx context.Context, now time.Time, afterOrderID string, limit int) ([]Reservation, error)
	Commit(ctx context.Context, orderID string) error
	Release(ctx context.Context, orderID string) error
	ListPendingOutboxEvents(ctx context.Context, eventType string, limit int) ([]OutboxEvent, error)
	MarkOutboxDispatched(ctx context.Context, eventID string) error
	ReconcileStock(ctx context.Context) (StockReconciliation, error)
	SetReservationsPaused(ctx context.Context, sku string, paused bool) error
}

var _ Service = (*dependencies)(nil)
