package inventory

import "errors"

var (
	ErrReservationNotFound = errors.New("inventory reservation not found")
	ErrSettlementConflict  = errors.New("inventory reservation already settled with a conflicting outcome")
	ErrReservationConflict = errors.New("reservation already exists with different items")
	ErrInvalidReservation  = errors.New("invalid inventory reservation")
	ErrInsufficientStock     = errors.New("insufficient stock")
	ErrSetupExpired          = errors.New("checkout setup deadline has expired")
	ErrCheckoutStateConflict = errors.New("checkout state conflict")
)
