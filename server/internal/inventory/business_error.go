package inventory

import "errors"

var (
	ErrReservationNotFound   = errors.New("inventory reservation not found")
	ErrSettlementConflict    = errors.New("inventory reservation already settled with a conflicting outcome")
	ErrReservationConflict   = errors.New("reservation already exists with different items")
	ErrInvalidReservation    = errors.New("invalid inventory reservation")
	ErrInsufficientStock     = errors.New("insufficient stock")
	ErrReservationsPaused    = errors.New("reservations are paused for this stock")
	ErrStockNotFound         = errors.New("inventory stock not found")
	ErrBucketNotFound        = errors.New("inventory bucket not found")
	ErrSetupExpired          = errors.New("checkout setup deadline has expired")
	ErrCheckoutStateConflict = errors.New("checkout state conflict")
)
