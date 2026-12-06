package checkout_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"groveone/server/internal/inventory"
	"groveone/server/store"
)

func capacityCheckoutDB(tb testing.TB) *sql.DB {
	tb.Helper()
	db, err := store.NewSQLite(context.Background(), filepath.Join(tb.TempDir(), "checkout.db"))
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = db.Close() })

	for _, name := range []string{
		"00002_create_inventory.sql",
		"00003_create_checkout_requests.sql",
		"00004_extend_inventory_checkout_and_outbox.sql",
		"00006_add_stock_invariants.sql",
		"00007_create_flash_sale.sql",
	} {
		migration, readErr := os.ReadFile(filepath.Join("../../store/migrations/sqlite", name))
		require.NoError(tb, readErr)
		up, _, found := strings.Cut(string(migration), "-- +goose Down")
		require.True(tb, found)
		_, err = db.ExecContext(context.Background(), up)
		require.NoError(tb, err)
	}
	return db
}

func reportCheckoutLatency(b *testing.B, durations []time.Duration) {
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

func BenchmarkCheckoutHTTP(b *testing.B) {
	db := capacityCheckoutDB(b)
	_, err := db.ExecContext(context.Background(),
		`INSERT INTO inventory_stock (sku, available, stock_total) VALUES ('apple', ?, ?)`, b.N+1000, b.N+1000)
	require.NoError(b, err)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	handler := newCheckoutRouter(db, stock, gatewayToken)

	ctx := context.Background()
	body := `{"items":[{"sku":"apple","quantity":1}]}`
	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, checkoutPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "bench-"+strconv.Itoa(i))
		req.Header.Set("Authorization", "Bearer "+gatewayToken)
		req.Header.Set("X-Shopper-ID", "shopper-"+strconv.Itoa(i))
		start := time.Now()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		durations = append(durations, time.Since(start))
		if response.Code != http.StatusAccepted {
			b.Fatalf("checkout status %d: %s", response.Code, response.Body.String())
		}
	}
	b.StopTimer()
	reportCheckoutLatency(b, durations)
}

func BenchmarkFlashSaleCheckoutHTTP(b *testing.B) {
	db := capacityCheckoutDB(b)
	stock := inventory.NewDependencies(&inventory.DependenciesConfig{DB: db})
	require.NoError(b, stock.ProvisionBuckets(context.Background(), "drop", 1, int64(b.N)+1000))
	handler := newFlashSaleRouter(db, stock, gatewayToken)

	ctx := context.Background()
	body := `{"items":[{"sku":"drop","quantity":1}]}`
	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, flashSalePath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "bench-"+strconv.Itoa(i))
		req.Header.Set("Authorization", "Bearer "+gatewayToken)
		req.Header.Set("X-Shopper-ID", "shopper-"+strconv.Itoa(i))
		start := time.Now()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		durations = append(durations, time.Since(start))
		if response.Code != http.StatusAccepted {
			b.Fatalf("flash-sale status %d: %s", response.Code, response.Body.String())
		}
	}
	b.StopTimer()
	reportCheckoutLatency(b, durations)
}
