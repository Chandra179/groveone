package checkout

import "errors"

var errIdempotencyConflict = errors.New("idempotency key already used with a different cart")
