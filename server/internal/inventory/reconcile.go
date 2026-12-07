package inventory

import (
	"context"
	"fmt"
)

// StockDiscrepancy describes a SKU whose available count disagrees with the
// recorded stock total minus its reserved and committed holds.
type StockDiscrepancy struct {
	SKU        string
	Available  int64
	Expected   int64
	Reserved   int64
	Committed  int64
	StockTotal int64
	Overstated bool
	Paused     bool
}

// BucketRef identifies one flash-sale bucket.
type BucketRef struct {
	InventoryID string
	BucketID    int64
}

// BucketDiscrepancy describes a flash-sale bucket whose available count
// disagrees with its recorded stock total minus its reserved and committed
// holds.
type BucketDiscrepancy struct {
	BucketRef
	Available  int64
	Expected   int64
	Reserved   int64
	Committed  int64
	StockTotal int64
	Overstated bool
	Paused     bool
}

// StockReconciliation is the result of one stock consistency check.
type StockReconciliation struct {
	Discrepancies       []StockDiscrepancy
	BucketDiscrepancies []BucketDiscrepancy
	Paused              []string
	PausedBuckets       []BucketRef
}

// ReconcileStock compares each SKU and each flash-sale bucket with its expected
// availability. An overstated unit (available higher than expected) can
// oversell, so new reservations for it are paused until an operator resumes
// them.
func (d *dependencies) ReconcileStock(ctx context.Context) (StockReconciliation, error) {
	result := StockReconciliation{}

	stockDiscrepancies, err := d.stockDiscrepancies(ctx)
	if err != nil {
		return result, err
	}
	result.Discrepancies = stockDiscrepancies

	bucketDiscrepancies, err := d.bucketDiscrepancies(ctx)
	if err != nil {
		return result, err
	}
	result.BucketDiscrepancies = bucketDiscrepancies

	for i := range result.Discrepancies {
		disc := &result.Discrepancies[i]
		if !disc.Overstated || disc.Paused {
			continue
		}
		if err := d.SetReservationsPaused(ctx, disc.SKU, true); err != nil {
			return result, err
		}
		disc.Paused = true
		result.Paused = append(result.Paused, disc.SKU)
	}

	for i := range result.BucketDiscrepancies {
		disc := &result.BucketDiscrepancies[i]
		if !disc.Overstated || disc.Paused {
			continue
		}
		if err := d.SetBucketReservationsPaused(ctx, disc.InventoryID, disc.BucketID, true); err != nil {
			return result, err
		}
		disc.Paused = true
		result.PausedBuckets = append(result.PausedBuckets, disc.BucketRef)
	}
	return result, nil
}

func (d *dependencies) stockDiscrepancies(ctx context.Context) ([]StockDiscrepancy, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT stock.sku, stock.available, stock.stock_total, stock.reservations_paused,
		COALESCE(SUM(CASE WHEN hold.state = $1 THEN hold.quantity ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN hold.state = $2 THEN hold.quantity ELSE 0 END), 0)
		FROM inventory_stock AS stock
		LEFT JOIN inventory_holds AS hold ON hold.sku = stock.sku
		GROUP BY stock.sku
		ORDER BY stock.sku`, holdReserved, holdCommitted)
	if err != nil {
		return nil, fmt.Errorf("read inventory stock snapshot: %w", err)
	}

	var discrepancies []StockDiscrepancy
	for rows.Next() {
		var (
			disc   StockDiscrepancy
			paused int
		)
		if scanErr := rows.Scan(&disc.SKU, &disc.Available, &disc.StockTotal, &paused,
			&disc.Reserved, &disc.Committed); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan inventory stock snapshot: %w", scanErr)
		}
		disc.Paused = paused != 0
		disc.Expected = disc.StockTotal - disc.Reserved - disc.Committed
		if disc.Available == disc.Expected {
			continue
		}
		disc.Overstated = disc.Available > disc.Expected
		discrepancies = append(discrepancies, disc)
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr == nil {
		rowsErr = closeErr
	}
	if rowsErr != nil {
		return nil, fmt.Errorf("read inventory stock snapshot: %w", rowsErr)
	}
	return discrepancies, nil
}

func (d *dependencies) bucketDiscrepancies(ctx context.Context) ([]BucketDiscrepancy, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT bucket.inventory_id, bucket.bucket_id, bucket.available,
		bucket.stock_total, bucket.reservations_paused,
		COALESCE(SUM(CASE WHEN hold.state = $1 THEN hold.quantity ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN hold.state = $2 THEN hold.quantity ELSE 0 END), 0)
		FROM inventory_buckets AS bucket
		LEFT JOIN bucket_holds AS hold
			ON hold.inventory_id = bucket.inventory_id AND hold.bucket_id = bucket.bucket_id
		GROUP BY bucket.inventory_id, bucket.bucket_id
		ORDER BY bucket.inventory_id, bucket.bucket_id`, holdReserved, holdCommitted)
	if err != nil {
		return nil, fmt.Errorf("read inventory bucket snapshot: %w", err)
	}

	var discrepancies []BucketDiscrepancy
	for rows.Next() {
		var (
			disc   BucketDiscrepancy
			paused int
		)
		if scanErr := rows.Scan(&disc.InventoryID, &disc.BucketID, &disc.Available,
			&disc.StockTotal, &paused, &disc.Reserved, &disc.Committed); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan inventory bucket snapshot: %w", scanErr)
		}
		disc.Paused = paused != 0
		disc.Expected = disc.StockTotal - disc.Reserved - disc.Committed
		if disc.Available == disc.Expected {
			continue
		}
		disc.Overstated = disc.Available > disc.Expected
		discrepancies = append(discrepancies, disc)
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr == nil {
		rowsErr = closeErr
	}
	if rowsErr != nil {
		return nil, fmt.Errorf("read inventory bucket snapshot: %w", rowsErr)
	}
	return discrepancies, nil
}

// SetReservationsPaused prevents or resumes new reservations for one SKU.
func (d *dependencies) SetReservationsPaused(ctx context.Context, sku string, paused bool) error {
	value := 0
	if paused {
		value = 1
	}
	result, err := d.db.ExecContext(ctx, `UPDATE inventory_stock SET reservations_paused = $1 WHERE sku = $2`,
		value, sku)
	if err != nil {
		return fmt.Errorf("set reservations paused for SKU %q: %w", sku, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read reservations paused update for SKU %q: %w", sku, err)
	}
	if changed == 0 {
		return ErrStockNotFound
	}
	return nil
}
