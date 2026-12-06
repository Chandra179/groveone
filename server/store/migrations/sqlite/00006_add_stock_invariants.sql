-- +goose Up
-- stock_total is the recorded stock total (starting stock plus adjustments).
-- available must always equal stock_total minus reserved and committed units.
ALTER TABLE inventory_stock ADD COLUMN stock_total INTEGER NOT NULL DEFAULT 0;
ALTER TABLE inventory_stock ADD COLUMN reservations_paused INTEGER NOT NULL DEFAULT 0;

UPDATE inventory_stock
SET stock_total = available + COALESCE((
    SELECT SUM(hold.quantity)
    FROM inventory_holds AS hold
    WHERE hold.sku = inventory_stock.sku
      AND hold.state IN ('reserved', 'committed')
), 0);

-- +goose Down
ALTER TABLE inventory_stock DROP COLUMN reservations_paused;
ALTER TABLE inventory_stock DROP COLUMN stock_total;
