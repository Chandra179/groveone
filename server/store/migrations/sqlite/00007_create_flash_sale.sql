-- +goose Up
ALTER TABLE checkout_requests ADD COLUMN inventory_id TEXT;
ALTER TABLE checkout_requests ADD COLUMN bucket_id INTEGER;
ALTER TABLE checkout_requests ADD COLUMN attempt_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE checkout_requests ADD COLUMN attempt_state TEXT NOT NULL DEFAULT 'none'
    CHECK (attempt_state IN ('none', 'routing', 'routed', 'reserved', 'rejected', 'unknown'));

ALTER TABLE inventory_checkouts ADD COLUMN inventory_id TEXT;
ALTER TABLE inventory_checkouts ADD COLUMN bucket_id INTEGER;
ALTER TABLE inventory_checkouts ADD COLUMN attempt_version INTEGER NOT NULL DEFAULT 0;

CREATE TABLE inventory_buckets (
    inventory_id TEXT NOT NULL,
    bucket_id    INTEGER NOT NULL,
    shard_id     TEXT NOT NULL,
    available          INTEGER NOT NULL CHECK (available >= 0),
    stock_total        INTEGER NOT NULL CHECK (stock_total >= 0),
    reservations_paused INTEGER NOT NULL DEFAULT 0,
    version            INTEGER NOT NULL DEFAULT 0,
    updated_at         TEXT NOT NULL,
    PRIMARY KEY (inventory_id, bucket_id)
);

-- A flash-sale checkout reserves from exactly one bucket. Keeping bucket holds
-- separate from inventory_holds keeps the normal multi-SKU path unchanged.
CREATE TABLE bucket_holds (
    order_id     TEXT NOT NULL,
    inventory_id TEXT NOT NULL,
    bucket_id    INTEGER NOT NULL,
    quantity     INTEGER NOT NULL CHECK (quantity > 0),
    state        TEXT NOT NULL CHECK (state IN ('reserved', 'committed', 'released')),
    PRIMARY KEY (order_id, inventory_id, bucket_id),
    FOREIGN KEY (inventory_id, bucket_id) REFERENCES inventory_buckets (inventory_id, bucket_id)
);

-- The chosen shard stores the attempt outcome in the same transaction as the
-- reservation so delayed copies of a rejected attempt can never reserve stock.
CREATE TABLE inventory_attempts (
    order_id        TEXT NOT NULL,
    inventory_id    TEXT NOT NULL,
    bucket_id       INTEGER NOT NULL,
    attempt_version INTEGER NOT NULL,
    quantity        INTEGER NOT NULL,
    outcome         TEXT NOT NULL CHECK (outcome IN ('reserved', 'rejected')),
    created_at      TEXT NOT NULL,
    PRIMARY KEY (order_id, bucket_id)
);

CREATE TABLE sold_out_flags (
    inventory_id     TEXT NOT NULL PRIMARY KEY,
    version          INTEGER NOT NULL,
    reported_at      TEXT NOT NULL,
    expires_at       TEXT NOT NULL,
    refreshing_until TEXT
);

-- +goose Down
DROP TABLE sold_out_flags;
DROP TABLE inventory_attempts;
DROP TABLE bucket_holds;
DROP TABLE inventory_buckets;
ALTER TABLE inventory_checkouts DROP COLUMN attempt_version;
ALTER TABLE inventory_checkouts DROP COLUMN bucket_id;
ALTER TABLE inventory_checkouts DROP COLUMN inventory_id;
ALTER TABLE checkout_requests DROP COLUMN attempt_state;
ALTER TABLE checkout_requests DROP COLUMN attempt_version;
ALTER TABLE checkout_requests DROP COLUMN bucket_id;
ALTER TABLE checkout_requests DROP COLUMN inventory_id;
