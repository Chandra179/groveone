package inventory

import "time"

type Item struct {
	SKU      string `json:"sku"`
	Quantity int64  `json:"quantity"`
}

type ReserveRequest struct {
	SetupDeadline  time.Time
	OrderID        string
	IdempotencyKey string
	Items          []Item
}

type Reservation struct {
	SetupDeadline   time.Time
	PaymentDeadline time.Time
	OrderID         string
	CheckoutState   string
	SessionRef      string
	Items           []Item
}

type MarkPendingPaymentRequest struct {
	OrderID         string
	SessionRef      string
	PaymentDeadline time.Time
}

type OutboxEvent struct {
	EventID   string
	OrderID   string
	EventType string
	Payload   []byte
	CreatedAt time.Time
}

type orderRequested struct {
	RequestedAt    time.Time `json:"requested_at"`
	EventID        string    `json:"event_id"`
	OrderID        string    `json:"order_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Items          []Item    `json:"items"`
}
