package inventory

import "time"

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

const (
	attemptReserved = "reserved"
	attemptRejected = "rejected"
)

const (
	soldOutReportWindow = 2 * time.Second
	soldOutFlagDuration = 2 * time.Second
	soldOutRefreshLease = time.Second
)
