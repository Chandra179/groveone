package order

import "time"

const (
	StateOrderCreationPending    = "order_creation_pending"
	StatePendingPayment          = "pending_payment"
	StatePaidPendingInventory    = "paid_pending_inventory"
	StateReleasePendingInventory = "release_pending_inventory"
	StateFinalized               = "finalized"
	StateReleased                = "released"
	StateExpired                 = "expired"
)

const (
	OutcomePending = "pending"
	OutcomePaid    = "paid"
	OutcomeFailed  = "failed"
)

const (
	taskActionCommit  = "commit"
	taskActionRelease = "release"

	taskStatusPending   = "pending"
	taskStatusCompleted = "completed"
)

const (
	eventOrderRequested     = "OrderRequested"
	eventInventoryCommitted = "InventoryCommitted"
	eventInventoryReleased  = "InventoryReleased"
)

const defaultPaymentWindow = 10 * time.Minute

const (
	reconciliationReasonAfterRelease = "payment_after_release"
	reconciliationReasonDuplicate    = "duplicate_payment"

	reconciliationStatusPending        = "pending"
	reconciliationStatusCompleted      = "completed"
	reconciliationStatusFailed         = "failed"
	reconciliationStatusReviewRequired = "review_required"

	maxRefundAttempts = 5
)
