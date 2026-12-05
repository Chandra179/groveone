-- +goose Up
ALTER TABLE inventory_checkouts ADD COLUMN payment_deadline TEXT;
ALTER TABLE inventory_checkouts ADD COLUMN session_ref TEXT;
ALTER TABLE inventory_outbox ADD COLUMN dispatched_at TEXT;

-- +goose Down
ALTER TABLE inventory_outbox DROP COLUMN dispatched_at;
ALTER TABLE inventory_checkouts DROP COLUMN session_ref;
ALTER TABLE inventory_checkouts DROP COLUMN payment_deadline;
