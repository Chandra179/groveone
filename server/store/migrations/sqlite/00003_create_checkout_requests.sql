-- +goose Up
CREATE TABLE checkout_requests (
    shopper_id      TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    fingerprint     BLOB NOT NULL,
    order_id        TEXT NOT NULL UNIQUE,
    inventory_route TEXT NOT NULL,
    PRIMARY KEY (shopper_id, idempotency_key)
);

-- +goose Down
DROP TABLE checkout_requests;
