package inventory

import (
	"context"
	"time"
)

type Service interface {
	Reserve(ctx context.Context, input ReserveRequest) (Reservation, error)
	GetReservation(ctx context.Context, orderID string) (Reservation, error)
	MarkPendingPayment(ctx context.Context, input MarkPendingPaymentRequest) (Reservation, error)
	ExpireCheckout(ctx context.Context, orderID string, now time.Time) (Reservation, error)
	Commit(ctx context.Context, orderID string) error
	Release(ctx context.Context, orderID string) error
	ListPendingOutboxEvents(ctx context.Context, eventType string, limit int) ([]OutboxEvent, error)
	MarkOutboxDispatched(ctx context.Context, eventID string) error
}

var _ Service = (*dependencies)(nil)
