package order

import (
	"context"
	"time"

	"groveone/server/internal/inventory"
)

type Service interface {
	GetOrder(ctx context.Context, orderID string) (Order, error)
	ProcessOrderRequested(ctx context.Context, event OrderRequestedEvent) (Order, error)
	ExpireSetup(ctx context.Context, orderID string, now time.Time) error
	RecordPaymentEvent(ctx context.Context, event PaymentWebhookEvent) error
	ProcessPendingPaymentEvents(ctx context.Context, limit int) (int, error)
	ProcessPendingInventoryTasks(ctx context.Context, limit int) (int, error)
	ApplyInventoryResult(ctx context.Context, event InventoryResultEvent) error
	ExpireUnpaidOrder(ctx context.Context, orderID string, now time.Time) error
	RelayInventoryOutbox(ctx context.Context, limit int) (int, error)
}

type PaymentProvider interface {
	CreateSession(ctx context.Context, orderID string, items []inventory.Item, deadline time.Time) (PaymentSession, error)
	GetSessionStatus(ctx context.Context, orderID string, sessionID string) (PaymentStatus, error)
}

var _ Service = (*dependencies)(nil)
