-- +goose Up
CREATE TABLE inventory_stock (
    sku       TEXT NOT NULL PRIMARY KEY,
    available INTEGER NOT NULL CHECK (typeof(available) = 'integer' AND available >= 0)
);

CREATE TABLE inventory_checkouts (
    order_id        TEXT NOT NULL PRIMARY KEY,
    idempotency_key TEXT NOT NULL,
    setup_deadline  TEXT NOT NULL,
    checkout_state  TEXT NOT NULL CHECK (checkout_state IN ('order_creation_pending', 'pending_payment', 'expired'))
);

CREATE TABLE inventory_holds (
    order_id TEXT NOT NULL REFERENCES inventory_checkouts (order_id),
    sku      TEXT NOT NULL REFERENCES inventory_stock (sku),
    quantity INTEGER NOT NULL CHECK (typeof(quantity) = 'integer' AND quantity > 0),
    state    TEXT NOT NULL CHECK (state IN ('reserved', 'committed', 'released')),
    PRIMARY KEY (order_id, sku)
);

CREATE TABLE inventory_outbox (
    event_id   TEXT NOT NULL PRIMARY KEY,
    order_id   TEXT NOT NULL REFERENCES inventory_checkouts (order_id),
    event_type TEXT NOT NULL,
    payload    TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE (order_id, event_type)
);

-- +goose Down
DROP TABLE inventory_outbox;
DROP TABLE inventory_holds;
DROP TABLE inventory_checkouts;
DROP TABLE inventory_stock;
