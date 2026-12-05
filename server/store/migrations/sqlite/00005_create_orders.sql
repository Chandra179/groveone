-- +goose Up
CREATE TABLE orders (
    order_id              TEXT NOT NULL PRIMARY KEY,
    idempotency_key       TEXT NOT NULL,
    items_json            TEXT NOT NULL,
    order_state           TEXT NOT NULL CHECK (order_state IN (
        'order_creation_pending',
        'pending_payment',
        'paid_pending_inventory',
        'release_pending_inventory',
        'finalized',
        'released',
        'expired'
    )),
    payment_session_id    TEXT,
    payment_link          TEXT,
    payment_deadline      TEXT,
    payment_vendor_tx_id  TEXT,
    created_at            TEXT NOT NULL,
    updated_at            TEXT NOT NULL
);

CREATE TABLE payment_events (
    event_id              TEXT NOT NULL PRIMARY KEY,
    order_id              TEXT NOT NULL,
    payment_vendor_tx_id  TEXT NOT NULL,
    outcome               TEXT NOT NULL CHECK (outcome IN ('paid', 'failed')),
    occurred_at           TEXT NOT NULL,
    received_at           TEXT NOT NULL,
    processed_at          TEXT
);

CREATE TABLE order_inventory_tasks (
    order_id      TEXT NOT NULL PRIMARY KEY REFERENCES orders (order_id),
    action        TEXT NOT NULL CHECK (action IN ('commit', 'release')),
    status        TEXT NOT NULL CHECK (status IN ('pending', 'completed')),
    created_at    TEXT NOT NULL,
    completed_at  TEXT
);

CREATE TABLE order_applied_events (
    event_id    TEXT NOT NULL PRIMARY KEY,
    order_id    TEXT NOT NULL,
    event_type  TEXT NOT NULL,
    applied_at  TEXT NOT NULL
);

-- +goose Down
DROP TABLE order_applied_events;
DROP TABLE order_inventory_tasks;
DROP TABLE payment_events;
DROP TABLE orders;
