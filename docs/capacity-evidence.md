---
title: Capacity Evidence
description: Measured reservation and checkout throughput on the embedded SQLite implementation, compared with the design targets.
created: 2026-12-06
---
# Capacity evidence

This document records what the current implementation actually does under
benchmark, and separates that measurement from the capacity targets in
[order-inventory-system.md](./order-inventory-system.md). It is evidence, not a
capacity pass: the measured single-process throughput is far below the design
target, so the system cannot yet be claimed to serve 20,000 admitted
checkouts/s.

## Targets being checked

From the design document:

| Requirement | Target |
|---|---|
| Normal checkout admission (peak, one shard) | 20,000 attempts/s |
| Flash-sale physical shard assumption | 5,000 reservation attempts/s per shard |
| Checkout latency | p99 under 500 ms |

## Environment

| Item | Value |
|---|---|
| Date | 2026-12-06 |
| CPU | 13th Gen Intel Core i5-13420H, 12 hardware threads |
| OS | Linux/amd64 |
| Go | go1.27.1 |
| Storage | Embedded SQLite (`modernc.org/sqlite`), default rollback journal and synchronous commit |
| Network | None; HTTP benchmarks call the Gin handler in-process through `httptest` |
| Load | One benchmark process, benchmark loop serial unless noted |

## How to reproduce

```sh
# Both suites, sequentially, as recorded below
go test -run '^$' -bench . -benchmem -benchtime=2s -count=1 ./server/internal/inventory
GIN_MODE=release go test -run '^$' -bench . -benchmem -benchtime=2s -count=1 ./server/internal/checkout

# Equivalent convenience target
make bench
```

`GIN_MODE=release` avoids Gin's debug logging in the HTTP numbers.

## Measured results

| Benchmark | Iterations | ns/op | Throughput | p50 | p99 | Allocs/op |
|---|---:|---:|---:|---:|---:|---:|
| `BenchmarkReserveSingleShard` | 603 | 3,889,330 | 257.1 ops/s | 3.865 ms | 4.836 ms | 90 |
| `BenchmarkReserveFlashSaleBucket` | 601 | 4,025,882 | 248.4 ops/s | 4.002 ms | 4.833 ms | 107 |
| `BenchmarkCheckoutHTTP` | 310 | 7,304,159 | 136.9 ops/s | 7.460 ms | 9.236 ms | 186 |
| `BenchmarkFlashSaleCheckoutHTTP` | 100 | 21,424,870 | 46.67 ops/s | 21.20 ms | 26.44 ms | 364 |

What each benchmark exercises:

- `BenchmarkReserveSingleShard` calls `inventory.Reserve` directly for one SKU:
  one stock update, one checkout insert, one hold insert, one outbox insert,
  and a durable commit.
- `BenchmarkReserveFlashSaleBucket` calls `inventory.ReserveBucket` directly for
  one bucket: bucket update, attempt record, checkout, bucket hold, and outbox
  insert, and a durable commit.
- `BenchmarkCheckoutHTTP` drives `POST /v1/cart/checkout` through the full Gin
  router, gateway middleware, body decoding, and fingerprint/route handling.
- `BenchmarkFlashSaleCheckoutHTTP` drives `POST /v1/flash-sale/checkout`: route
  record write, bucket listing, sold-out check, then the bucket reservation.

## Interpretation

### Latency budget

All four benchmarks are comfortably inside the p99 < 500 ms budget. The slowest
p99 is 26.44 ms (flash-sale HTTP), about 5% of the budget. On this single
process, a shopper who is admitted is not waiting on the reservation path.

### Throughput budget

The reservation path is about **257 reservations/s** on one embedded database
writer. That is roughly 1/3.9 ms, which is the cost of one durable commit in
this configuration.

| Comparison | Measured | Target | Gap |
|---|---:|---:|---:|
| Normal reservation | 257.1/s | 20,000/s peak | ~78x |
| Flash-sale bucket reservation | 248.4/s | 5,000/s per shard assumption | ~20x |
| Normal checkout HTTP | 136.9/s | 20,000/s peak | ~146x |
| Flash-sale checkout HTTP | 46.67/s | up to 20,000 admitted/s | ~429x |

If every bucket shard performed like this run, the design would need far more
than the estimated 4–8 shards: roughly 78 independent single-writer database
shards for the normal path and 429 flash-sale API instances just to reach
20,000 admitted checkouts/s, before retries. That is a sizing observation from
a microbenchmark, not a proposed deployment.

### Why the HTTP numbers are lower

The in-process HTTP path adds JSON decode/encode, middleware, idempotency
fingerprinting, route records, and (for flash sale) bucket listing and sold-out
logic. Flash-sale HTTP is about 5.3x the cost of the direct bucket reservation
because a single request performs several extra durable writes and reads around
the reservation itself.

### What this evidence does support

- The reservation and settlement paths put a durable commit on each admitted
  checkout, as designed; the measured cost is dominated by that commit.
- Reservation correctness (single-writer durability, idempotent retries,
  outbox rollback, bucket-attempt keys, settlement guards) is exercised by the
  test suite listed below.
- The p99 latency target is plausible on this hardware for admitted requests.

### What this evidence does not support

- The 20,000/s peak admission target.
- The 5,000/s per-shard flash-sale assumption.
- Any claim that concurrency, sharding, replication, retries at load, or network
  time have been validated. The benchmarks are single-process and serial.

## Caveats

- The benchmark loop is serial, so it measures per-operation cost, not
  contention. Concurrent load can be lower.
- Running the two suites at the same time distorts results. An overlapping run
  produced 175 ops/s for `BenchmarkReserveSingleShard` versus 257 ops/s when
  run sequentially; use the sequential numbers.
- SQLite uses the default rollback journal and synchronous commit. Switching to
  WAL and `synchronous=NORMAL`, or moving to a client/server database, changes
  the durability/throughput trade-off and must be measured again.
- `httptest` avoids network, TLS, the external gateway, and the real payment
  provider.
- `-benchtime=2s` yields only 100 flash-sale HTTP iterations, so that number has
  a wider confidence interval than the others.
- Percentiles are computed by the benchmarks from per-operation wall-clock
  timings; they include benchmark loop and recorder overhead.

## Next measurements

1. Re-run with WAL and tuned SQLite pragmas, then with a client/server database,
   and record the same table.
2. Add a concurrent load test that mixes checkout, settlement, expiry, and
   retries, including contention and outbox backlog.
3. Benchmark behind the real HTTP listener and gateway, not `httptest`.
4. Measure per-bucket shard throughput with multiple independent database
   instances to validate or replace the 5,000/s assumption.
5. Record the maximum safe outbox backlog and the recovery time after an Order
   Database outage.

## Test evidence

Functional coverage for the changes in this sequence:

| Requirement | Test |
|---|---|
| Checkout survives an Order Database outage and catches up | `TestCheckoutSurvivesOrderDatabaseOutage` |
| Readiness degrades instead of failing when only the Order DB is down | `TestReadinessHandler` |
| Stock reconciliation pauses overstated SKUs | `TestReconcileStockPausesOverstatedStock` |
| Bucket reconciliation pauses overstated buckets | `TestReconcileStockPausesOverstatedBucket` |
| Stuck orders replay their saved inventory task | `TestReconcileStuckOrdersReplaysSavedTask` |
| Late payments are refunded after a release decision | `TestOrderFailedPaymentReleasesStockAndIgnoresLatePaid` |
| Refund failures retry before review | `TestLatePaymentRefundRetriesUntilProviderSucceeds` |
| A rejected bucket attempt does not block another bucket for the same order | `TestReserveBucketRejectionDoesNotBlockAnotherBucket` |
| Delayed rejected attempts cannot reserve after replenishment | `TestReserveBucketPersistsRejectionAndBlocksDelayedRetry` |
| Flash-sale routing rejects sold out and spreads across buckets | `TestFlashSaleSpreadsBucketsAndRejectsSoldOut` |
| Lost bucket replies recover the committed attempt | `TestFlashSaleRetryRecoversCommittedAttempt` |
| Confirmed rejection advances to another bucket | `TestFlashSaleAdvancesAfterConfirmedRejection` |
