# Checkout and inventory follow-up

Track the remaining work from the [order and inventory design](docs/order-inventory-system.md) review.

- [ ] **Integrate a real payment provider.** Create sessions idempotently by order ID, verify provider events, and use confirmed outcomes for expiry and refunds. Exercise paid checkout, unpaid expiry, and late-payment refunds in the provider's test environment.
- [ ] **Fix flash-sale admission after idle periods.** Refresh bucket availability so that in-stock buckets can accept new checkouts after their last stock update ages past the two-second freshness window. Add a regression test for the observed `503 stock_status_unknown` with stock still available.
- [ ] **Fix the flash-sale attempt limit.** Try the eighth bucket when the first seven durably reject and the eighth has stock. Add a regression test for the observed `409 insufficient_stock` returned before the eighth attempt.
- [ ] **Keep checkout available when Orders is down at startup.** Start in degraded mode when Inventory is reachable. Verify checkout still persists its reservation and outbox event, then verify the outbox drains when Orders recovers.
- [ ] **Implement physical flash-sale sharding.** Route buckets to independent Inventory shards and use randomized candidate selection weighted by stock and spare capacity. Preserve the saved bucket and attempt version across unknown outcomes and retries.
- [ ] **Validate capacity on Neon.** Measure 2,000 average and 20,000 peak admitted checkout attempts per second and p99 below 500 ms under concurrent checkout, settlement, expiry, and retries. Measure the 5,000 reservation attempts per second per-shard assumption and outbox recovery after an Orders outage. Record results in the [capacity evidence](docs/capacity-evidence.md).

The disposable Neon smoke test verified one checkout through finalization with simulated payment. The existing Go suite passed with the race detector on local PostgreSQL 16.
