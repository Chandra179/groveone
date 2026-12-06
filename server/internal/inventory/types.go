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

// Bucket is one independently reservable share of a flash-sale inventory item.
type Bucket struct {
	InventoryID string
	BucketID    int64
	ShardID     string
	Available   int64
	StockTotal  int64
	Paused      bool
	Version     int64
	UpdatedAt   time.Time
}

// BucketReserveRequest reserves one order's quantity from a chosen bucket.
type BucketReserveRequest struct {
	SetupDeadline  time.Time
	OrderID        string
	IdempotencyKey string
	InventoryID    string
	BucketID       int64
	AttemptVersion int64
	Quantity       int64
}

// SoldOutStatus tells a new checkout whether a flash-sale item is sold out or
// whether its stock state is still being refreshed.
type SoldOutStatus struct {
	SoldOut   bool
	Retryable bool
}

type orderRequested struct {
	RequestedAt    time.Time `json:"requested_at"`
	EventID        string    `json:"event_id"`
	OrderID        string    `json:"order_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Items          []Item    `json:"items"`
}
