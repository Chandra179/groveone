package inventory

type holdState string

const (
	holdReserved  holdState = "reserved"
	holdCommitted holdState = "committed"
	holdReleased  holdState = "released"
)

const (
	checkoutPending        = "order_creation_pending"
	checkoutPendingPayment = "pending_payment"
	checkoutExpired        = "expired"
)

const (
	eventOrderRequested     = "OrderRequested"
	eventInventoryCommitted = "InventoryCommitted"
	eventInventoryReleased  = "InventoryReleased"
)
