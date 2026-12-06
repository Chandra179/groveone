-- +goose Up
CREATE TABLE payment_reconciliations (
    reconciliation_id    TEXT NOT NULL PRIMARY KEY,
    order_id             TEXT NOT NULL,
    event_id             TEXT NOT NULL UNIQUE,
    payment_vendor_tx_id TEXT NOT NULL,
    reason               TEXT NOT NULL CHECK (reason IN ('payment_after_release', 'duplicate_payment')),
    status               TEXT NOT NULL CHECK (status IN ('pending', 'completed', 'failed', 'review_required')),
    attempts             INTEGER NOT NULL DEFAULT 0,
    last_error           TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL
);

CREATE INDEX payment_reconciliations_pending ON payment_reconciliations (status, created_at);

-- +goose Down
DROP TABLE payment_reconciliations;
