package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CheckSoldOut resolves the sold-out flag for a new flash-sale checkout.
//
// While the flag is valid, new checkouts receive a sold-out result. Once it
// expires, one caller across API instances refreshes the flag from fresh bucket
// reports; everyone else gets a retryable unknown-status result until the
// refresh finishes.
func (d *dependencies) CheckSoldOut(ctx context.Context, inventoryID string, now time.Time) (SoldOutStatus, error) {
	if strings.TrimSpace(inventoryID) == "" {
		return SoldOutStatus{}, ErrInvalidReservation
	}
	now = now.UTC()

	var (
		version       int64
		reportedRaw   string
		expiresRaw    string
		refreshingRaw sql.NullString
	)
	err := d.db.QueryRowContext(ctx, `SELECT version, reported_at, expires_at, refreshing_until
		FROM sold_out_flags WHERE inventory_id = $1`, inventoryID).
		Scan(&version, &reportedRaw, &expiresRaw, &refreshingRaw)
	switch {
	case err == nil:
		expiresAt, parseErr := time.Parse(time.RFC3339Nano, expiresRaw)
		if parseErr != nil {
			return SoldOutStatus{}, fmt.Errorf("parse sold-out flag expiry: %w", parseErr)
		}
		if now.Before(expiresAt) {
			// A newer report that shows stock clears a stale flag immediately.
			var newer int
			if err := d.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_buckets
				WHERE inventory_id = $1 AND (updated_at)::text::timestamptz > ($2)::text::timestamptz AND available > 0`,
				inventoryID, reportedRaw).Scan(&newer); err != nil {
				return SoldOutStatus{}, fmt.Errorf("check newer bucket reports: %w", err)
			}
			if newer > 0 {
				if _, err := d.db.ExecContext(ctx, `DELETE FROM sold_out_flags WHERE inventory_id = $1`,
					inventoryID); err != nil {
					return SoldOutStatus{}, fmt.Errorf("clear sold-out flag: %w", err)
				}
				return SoldOutStatus{}, nil
			}
			return SoldOutStatus{SoldOut: true}, nil
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return SoldOutStatus{}, fmt.Errorf("load sold-out flag: %w", err)
	}

	acquired, err := d.acquireSoldOutRefresh(ctx, inventoryID, now)
	if err != nil {
		return SoldOutStatus{}, err
	}
	if !acquired {
		return SoldOutStatus{Retryable: true}, nil
	}
	return d.refreshSoldOut(ctx, inventoryID, now)
}

func (d *dependencies) acquireSoldOutRefresh(ctx context.Context, inventoryID string, now time.Time) (bool, error) {
	nowStr := now.Format(time.RFC3339Nano)
	leaseStr := now.Add(soldOutRefreshLease).Format(time.RFC3339Nano)
	result, err := d.db.ExecContext(ctx, `INSERT INTO sold_out_flags
		(inventory_id, version, reported_at, expires_at, refreshing_until)
		VALUES ($1, 0, $2, $3, $4)
		ON CONFLICT (inventory_id) DO UPDATE SET refreshing_until = excluded.refreshing_until
		WHERE sold_out_flags.expires_at::timestamptz <= ($5)::text::timestamptz
		  AND (sold_out_flags.refreshing_until IS NULL OR sold_out_flags.refreshing_until::timestamptz <= ($6)::text::timestamptz)`,
		inventoryID, nowStr, nowStr, leaseStr, nowStr, nowStr)
	if err != nil {
		return false, fmt.Errorf("acquire sold-out refresh: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read sold-out refresh result: %w", err)
	}
	return changed > 0, nil
}

func (d *dependencies) refreshSoldOut(ctx context.Context, inventoryID string, now time.Time) (SoldOutStatus, error) {
	buckets, err := d.ListBuckets(ctx, inventoryID)
	if err != nil {
		return SoldOutStatus{}, err
	}
	if len(buckets) == 0 {
		_, _ = d.db.ExecContext(ctx, `DELETE FROM sold_out_flags WHERE inventory_id = $1`, inventoryID)
		return SoldOutStatus{}, ErrStockNotFound
	}

	freshFrom := now.Add(-soldOutReportWindow)
	var totalAvailable, totalVersion int64
	fresh := true
	for _, bucket := range buckets {
		if bucket.UpdatedAt.Before(freshFrom) {
			fresh = false
		}
		totalAvailable += bucket.Available
		totalVersion += bucket.Version
	}

	nowStr := now.Format(time.RFC3339Nano)
	if !fresh {
		// Stock status is unknown. Release the lease after a short backoff so
		// one caller can refresh again instead of every request hitting a shard.
		if _, err := d.db.ExecContext(ctx, `UPDATE sold_out_flags
			SET expires_at = $1, refreshing_until = $2
			WHERE inventory_id = $3`, nowStr,
			now.Add(soldOutRefreshLease).Format(time.RFC3339Nano), inventoryID); err != nil {
			return SoldOutStatus{}, fmt.Errorf("mark sold-out status unknown: %w", err)
		}
		return SoldOutStatus{Retryable: true}, nil
	}

	if totalAvailable == 0 {
		expiresStr := now.Add(soldOutFlagDuration).Format(time.RFC3339Nano)
		if _, err := d.db.ExecContext(ctx, `INSERT INTO sold_out_flags
			(inventory_id, version, reported_at, expires_at, refreshing_until)
			VALUES ($1, $2, $3, $4, NULL)
			ON CONFLICT (inventory_id) DO UPDATE SET
				version = excluded.version,
				reported_at = excluded.reported_at,
				expires_at = excluded.expires_at,
				refreshing_until = NULL`,
			inventoryID, totalVersion, nowStr, expiresStr); err != nil {
			return SoldOutStatus{}, fmt.Errorf("set sold-out flag: %w", err)
		}
		return SoldOutStatus{SoldOut: true}, nil
	}

	if _, err := d.db.ExecContext(ctx, `DELETE FROM sold_out_flags WHERE inventory_id = $1`,
		inventoryID); err != nil {
		return SoldOutStatus{}, fmt.Errorf("clear sold-out flag: %w", err)
	}
	return SoldOutStatus{}, nil
}
