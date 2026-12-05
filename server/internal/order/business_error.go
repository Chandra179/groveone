package order

import "errors"

var (
	ErrOrderNotFound             = errors.New("order not found")
	ErrInvalidPaymentEvent       = errors.New("invalid payment event")
	ErrInvalidWebhookSignature   = errors.New("invalid webhook signature")
	ErrPaymentSessionUnavailable = errors.New("payment session unavailable")
	ErrOrderStateConflict        = errors.New("order state conflict")
)
