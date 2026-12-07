package inventory_test

import (
	"context"
	"database/sql"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"groveone/server/internal/inventory"
	"groveone/server/internal/testpg"
	"groveone/server/store"
)

func capacityInventoryDB(tb testing.TB) *sql.DB {
	tb.Helper()
	db := testpg.Open(tb, store.InventoryDB).DB
	return db
}

func reportLatency(b *testing.B, durations []time.Duration) {
	b.Helper()
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	percentile := func(p float64) time.Duration {
		if len(durations) == 0 {
			return 0
		}
		index := int(float64(len(durations)) * p)
		if index >= len(durations) {
			index = len(durations) - 1
		}
		return durations[index]
	}
	b.ReportMetric(float64(percentile(0.50).Microseconds())/1000, "p50-ms")
	b.ReportMetric(float64(percentile(0.99).Microseconds())/1000, "p99-ms")
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "ops/s")
}

func BenchmarkReserveSingleShard(b *testing.B) {
	db := capacityInventoryDB(b)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	_, err := db.ExecContext(context.Background(),
		`INSERT INTO inventory_stock (sku, available, stock_total) VALUES ('bench', $1, $2)`, b.N, b.N)
	require.NoError(b, err)

	ctx := context.Background()
	deadline := time.Now().UTC().Add(24 * time.Hour)
	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := time.Now()
		_, err := service.Reserve(ctx, inventory.ReserveRequest{
			OrderID:        "bench-" + strconv.Itoa(i),
			IdempotencyKey: "key-" + strconv.Itoa(i),
			Items:          []inventory.Item{{SKU: "bench", Quantity: 1}},
			SetupDeadline:  deadline,
		})
		durations = append(durations, time.Since(start))
		if err != nil {
			b.Fatalf("reserve: %v", err)
		}
	}
	b.StopTimer()
	reportLatency(b, durations)
}

func BenchmarkReserveFlashSaleBucket(b *testing.B) {
	db := capacityInventoryDB(b)
	service := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	require.NoError(b, service.ProvisionBuckets(context.Background(), "drop", 1, int64(b.N)+1))

	ctx := context.Background()
	deadline := time.Now().UTC().Add(24 * time.Hour)
	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := time.Now()
		_, err := service.ReserveBucket(ctx, inventory.BucketReserveRequest{
			OrderID:        "bench-" + strconv.Itoa(i),
			IdempotencyKey: "key-" + strconv.Itoa(i),
			InventoryID:    "drop",
			BucketID:       1,
			AttemptVersion: 1,
			Quantity:       1,
			SetupDeadline:  deadline,
		})
		durations = append(durations, time.Since(start))
		if err != nil {
			b.Fatalf("reserve bucket: %v", err)
		}
	}
	b.StopTimer()
	reportLatency(b, durations)
}
