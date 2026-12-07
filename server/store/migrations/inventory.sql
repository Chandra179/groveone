CREATE TABLE examples (
    id         text PRIMARY KEY,
    name       text NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE inventory_stock (
    sku       TEXT NOT NULL PRIMARY KEY,
    available BIGINT NOT NULL CHECK (available >= 0)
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
    quantity BIGINT NOT NULL CHECK (quantity > 0),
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

CREATE TABLE checkout_requests (
    shopper_id      TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    fingerprint     BYTEA NOT NULL,
    order_id        TEXT NOT NULL UNIQUE,
    inventory_route TEXT NOT NULL,
    PRIMARY KEY (shopper_id, idempotency_key)
);

ALTER TABLE inventory_checkouts ADD COLUMN payment_deadline TEXT;
ALTER TABLE inventory_checkouts ADD COLUMN session_ref TEXT;
ALTER TABLE inventory_outbox ADD COLUMN dispatched_at TEXT;

-- stock_total is the recorded stock total (starting stock plus adjustments).
-- available must always equal stock_total minus reserved and committed units.
ALTER TABLE inventory_stock ADD COLUMN stock_total BIGINT NOT NULL DEFAULT 0;
ALTER TABLE inventory_stock ADD COLUMN reservations_paused BIGINT NOT NULL DEFAULT 0;

UPDATE inventory_stock
SET stock_total = available + COALESCE((
    SELECT SUM(hold.quantity)
    FROM inventory_holds AS hold
    WHERE hold.sku = inventory_stock.sku
      AND hold.state IN ('reserved', 'committed')
), 0);

ALTER TABLE checkout_requests ADD COLUMN inventory_id TEXT;
ALTER TABLE checkout_requests ADD COLUMN bucket_id BIGINT;
ALTER TABLE checkout_requests ADD COLUMN attempt_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE checkout_requests ADD COLUMN attempt_state TEXT NOT NULL DEFAULT 'none'
    CHECK (attempt_state IN ('none', 'routing', 'routed', 'reserved', 'rejected', 'unknown'));

ALTER TABLE inventory_checkouts ADD COLUMN inventory_id TEXT;
ALTER TABLE inventory_checkouts ADD COLUMN bucket_id BIGINT;
ALTER TABLE inventory_checkouts ADD COLUMN attempt_version BIGINT NOT NULL DEFAULT 0;

CREATE TABLE inventory_buckets (
    inventory_id TEXT NOT NULL,
    bucket_id    BIGINT NOT NULL,
    shard_id     TEXT NOT NULL,
    available          BIGINT NOT NULL CHECK (available >= 0),
    stock_total        BIGINT NOT NULL CHECK (stock_total >= 0),
    reservations_paused BIGINT NOT NULL DEFAULT 0,
    version            BIGINT NOT NULL DEFAULT 0,
    updated_at         TEXT NOT NULL,
    PRIMARY KEY (inventory_id, bucket_id)
);

-- A flash-sale checkout reserves from exactly one bucket. Keeping bucket holds
-- separate from inventory_holds keeps the normal multi-SKU path unchanged.
CREATE TABLE bucket_holds (
    order_id     TEXT NOT NULL,
    inventory_id TEXT NOT NULL,
    bucket_id    BIGINT NOT NULL,
    quantity     BIGINT NOT NULL CHECK (quantity > 0),
    state        TEXT NOT NULL CHECK (state IN ('reserved', 'committed', 'released')),
    PRIMARY KEY (order_id, inventory_id, bucket_id),
    FOREIGN KEY (inventory_id, bucket_id) REFERENCES inventory_buckets (inventory_id, bucket_id)
);

-- The chosen shard stores the attempt outcome in the same transaction as the
-- reservation so delayed copies of a rejected attempt can never reserve stock.
CREATE TABLE inventory_attempts (
    order_id        TEXT NOT NULL,
    inventory_id    TEXT NOT NULL,
    bucket_id       BIGINT NOT NULL,
    attempt_version BIGINT NOT NULL,
    quantity        BIGINT NOT NULL,
    outcome         TEXT NOT NULL CHECK (outcome IN ('reserved', 'rejected')),
    created_at      TEXT NOT NULL,
    PRIMARY KEY (order_id, bucket_id)
);

CREATE TABLE sold_out_flags (
    inventory_id     TEXT NOT NULL PRIMARY KEY,
    version          BIGINT NOT NULL,
    reported_at      TEXT NOT NULL,
    expires_at       TEXT NOT NULL,
    refreshing_until TEXT
);
