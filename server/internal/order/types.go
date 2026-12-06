package order

import (
	"time"

	"groveone/server/internal/inventory"
)

type Order struct {
	OrderID           string           `json:"order_id"`
	IdempotencyKey    string           `json:"idempotency_key"`
	Items             []inventory.Item `json:"items"`
	OrderState        string           `json:"order_state"`
	PaymentSessionID  string           `json:"payment_session_id,omitempty"`
	PaymentLink       string           `json:"payment_link,omitempty"`
	PaymentDeadline   time.Time        `json:"payment_deadline,omitempty"`
	PaymentVendorTxID string           `json:"payment_vendor_tx_id,omitempty"`
	CreatedAt         time.Time        `json:"created_at"`
	UpdatedAt         time.Time        `json:"updated_at"`
}

type PaymentSession struct {
	SessionID   string
	PaymentLink string
}

type PaymentStatus struct {
	Outcome           string
	PaymentVendorTxID string
	OccurredAt        time.Time
}

type OrderRequestedEvent struct {
	RequestedAt    time.Time        `json:"requested_at"`
	EventID        string           `json:"event_id"`
	OrderID        string           `json:"order_id"`
	IdempotencyKey string           `json:"idempotency_key"`
	Items          []inventory.Item `json:"items"`
}

type InventoryResultEvent struct {
	OccurredAt time.Time `json:"occurred_at"`
	EventID    string    `json:"event_id"`
	OrderID    string    `json:"order_id"`
	State      string    `json:"state"`
}

type PaymentWebhookEvent struct {
	EventID           string    `json:"event_id"`
	OrderID           string    `json:"order_id"`
	PaymentVendorTxID string    `json:"payment_vendor_tx_id"`
	Outcome           string    `json:"outcome"`
	OccurredAt        time.Time `json:"occurred_at"`
}

// PaymentReconciliation is a payment that arrived after the order decision was
// already recorded, or a second distinct payment for one order. The decision is
// never reversed; the payment is refunded instead.
type PaymentReconciliation struct {
	ReconciliationID  string
	OrderID           string
	EventID           string
	PaymentVendorTxID string
	Reason            string
	Status            string
	Attempts          int
	LastError         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}
