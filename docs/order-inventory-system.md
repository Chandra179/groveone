---
title: Order Inventory System
description: How an online store reserves stock at checkout and finalizes orders after asynchronous payment without overselling.
created: 2026-09-05
---
# E-Commerce Order and Inventory Reservation System

## Context and scope

When a shopper checks out, payment is handled by an external provider and may take minutes or never complete. Waiting until payment to reduce stock can oversell. Holding a database lock while waiting for payment can block other shoppers.

This system covers checkout, durable stock reservations, asynchronous order creation, payment notification, and the order lifecycle. Inventory reservations live in the Inventory Database, which is the source of truth for available stock.

## Contents

- [Context and scope](#context-and-scope)
- [Goals and non-goals](#goals-and-non-goals)
- [Architecture overview](#architecture-overview)
- [State transitions](#state-transitions)
- [Checkout and reservation](#checkout-and-reservation)
- [Inventory accounting](#inventory-accounting)
- [Payment and inventory updates](#payment-and-inventory-updates)
- [Reconciliation](#reconciliation)
- [API and event contract](#api-and-event-contract)
- [Capacity and scaling](#capacity-and-scaling)
- [Flash-sale checkout](#flash-sale-checkout)

## Goals and non-goals

### Goals

- Prevent overselling and keep available-stock counts consistent with active reservations and paid orders.
- Accept checkout while the Order Database is temporarily unavailable, once the reservation and its outbox event are durable.
- Support 2,000 admitted checkout attempts per second on average and 20,000 at peak.
- Keep 99% of checkout requests below 500 ms.

### Non-goals

- Product search, pricing, and cart browsing.
- Payment authorization, capture, and fraud checks, which are handled by the payment provider.
- Fulfillment, shipping, and invoicing.
- Cross-shard atomic reservation transactions; if inventory is partitioned across shards, multi-shard checkout needs a separate saga design.

## Architecture overview

![Order and inventory architecture: checkout reserves stock and writes an outbox event; durable workers create the order and session; verified payment drives inventory commit or release, and the order finalizes after inventory confirms](./assets/svg/order-inventory-architecture.diagram.svg)

## State transitions

Committed and released holds are final.

| Part                  | States                                                                                            |
| --------------------- | ------------------------------------------------------------------------------------------------- |
| Checkout creation     | `order_creation_pending`, `pending_payment`, `expired`                                            |
| Order                 | `pending_payment`, `paid_pending_inventory`, `release_pending_inventory`, `finalized`, `released` |
| Payment               | `pending`, `paid`, `failed` (session ended unpaid)                                                |
| Inventory reservation | `reserved`, `committed`, `released`                                                               |

## Checkout and reservation

![Checkout flow: confirmed reservation returns 202, insufficient stock returns 409, and an unknown commit outcome returns 503. After reservation, the worker either completes setup before sharing the payment link or expires checkout and verifies that the hold can be released.](./assets/svg/order-inventory-checkout.diagram.svg)

1. **Handle retries.** Both paths use the shared Checkout Store. Before choosing a route, atomically load or create a durable record keyed by `(shopper_id, idempotency_key)`. The record holds the request fingerprint and order ID. Save the route before asking for stock. Only one request can set the initial route. A retry with a matching fingerprint reuses the saved route.
2. **Reserve stock and queue work.** Use the order ID to reserve stock only once on the saved shard. In one transaction, reserve all items, create their holds, and save the setup deadline, `order_creation_pending` workflow, and `OrderRequested` outbox event. Roll back the transaction if any item is unavailable.
3. **Acknowledge checkout.** Return `202 Accepted` after confirming the reservation transaction committed.
4. **Create the order and payment session.** Use the order ID so retries reuse the same order and session. Start session creation only while stock is reserved and before the setup deadline. The shopper may have to wait for the payment link while setup runs. Setup and expiry compete to move checkout out of `order_creation_pending`.
   - **Setup wins.** In one Inventory Database transaction, extend the hold to the payment deadline, save the session reference, and set checkout to `pending_payment`. Then set the order to `pending_payment` before sharing the link. If the worker crashes between those writes, finish from the saved checkout state without overwriting a later order state.
   - **Expiry wins.** Save `expired` and queue cleanup in the same transaction. Cleanup blocks new sessions and uses the order ID to resolve any session still being created. Release the hold only if the provider confirms the session ended unpaid or cleanup confirms that no session exists and none can still be created. If the result is unknown, keep the hold and retry. If the session was paid, keep the hold and reconcile the payment.

## Inventory accounting

The Inventory Database stores `available`, the number of units shoppers can reserve now. A hold makes reserved units unavailable to other shoppers while payment is pending. Save hold changes and stock updates in one transaction.

| Operation | Guard | Available-stock change | Reservation change |
|---|---|---|---|
| Reserve `q` units | `available >= q` | `available = available - q` | Create `reserved` hold |
| Commit | Hold is `reserved` | No count change | `reserved -> committed` |
| Release | Hold is `reserved` | `available = available + q` | `reserved -> released` |

Once a hold leaves `reserved`, retries and competing tasks cannot change the stock count for that hold again.

## Payment and inventory updates

![Payment and inventory finalization: verified events set a paid or release-pending order state and durable task; unknown status keeps the hold reserved, and the order becomes final only after inventory commits or releases every hold](./assets/svg/order-inventory-finalization.diagram.svg)

1. **Save the payment event:** The webhook verifies the provider's signature and stores the event in a durable queue before returning success. Duplicate event IDs are safe to replay.
2. **Record the outcome and task:** In one Order Database transaction, the Finalize Worker moves a `pending_payment` order to `paid_pending_inventory` for confirmed payment or `release_pending_inventory` when the provider confirms the session ended unpaid. Only the first transition succeeds and records the result and matching durable inventory task.
3. **Apply the inventory transition:** The Inventory Worker applies the same decision to every hold on the order, conditionally moving each hold from `reserved` to `committed` or `released`. Commit leaves `available` unchanged. Release restores the quantity once. The worker writes an inventory-result outbox event in the same Inventory Database transaction as the reservation update.
4. **Finalize the order:** The inventory-result relay publishes the outcome. The Order Service consumes it idempotently and marks the order `finalized` after all holds are committed, or `released` after all holds are released.
5. **Retry safely:** Workers retry tasks until completion. A crash after an inventory update but before acknowledging the task is safe because the reservation state transition and count update are atomic and conditional.

At the payment deadline, the expiry worker checks with the provider and submits the result to the same finalization flow. Release the hold only if the provider confirms the session ended unpaid. If payment is still possible or the result is unknown, keep the hold and check again. If payment is confirmed after the release decision was recorded, refund or reconcile it without changing that decision, even if inventory has yet to release the hold. Store the verified outcome and provider transaction ID, never card or bank credentials.

## Reconciliation

- **Expected availability.** Use one consistent snapshot per SKU or bucket. Start with the recorded stock total (starting stock plus net adjustments), then subtract units in `reserved` and `committed` holds. Stock is overstated if `available` is higher than the result.
- **Stuck orders.** An order is stuck when it stays in `paid_pending_inventory` or `release_pending_inventory` past a configured threshold.
- **Automatic repair.** Replay only the saved inventory task. Its usual guard prevents the same change from applying twice.

![Reconciliation flowchart. If available stock is overstated, pause new reservations for the affected SKU or bucket and alert on-call. For a stuck order, retry its saved inventory task. Send unresolved cases for review.](./assets/svg/order-inventory-reconciliation.diagram.svg)

## API and event contract

| Endpoint | Method | Semantics |
|---|---|---|
| `/v1/cart/checkout` | `POST` | Starts or resumes checkout. Each idempotency key belongs to the authenticated shopper. A matching retry returns the existing checkout once the reservation is confirmed. |
| `/v1/payment/webhook` | `POST` | Verifies and durably queues the payment event before returning success. |
| `/v1/orders/{order_id}` | `GET` | Only the owning shopper can fetch the order or payment link. Returns the stored checkout or order state and items, including `expired` if setup expired. Includes the payment link once the session is ready and the order state has been saved. |

**Checkout responses**

- `202` after the reservation and outbox commit. A new checkout returns `order_id`, `order_creation_pending`, and a status URL.
- `409` when stock is insufficient or the sold-out flag is valid.
- `422` when the same key is used with a changed request.
- `503` when the routing record is unavailable, the sold-out flag is being refreshed, or the reservation outcome is unknown. Retry a `503` or timeout with the same key.

The single-shard checkout endpoint accepts an `Idempotency-Key` header and a JSON body such as `{"items":[{"sku":"apple","quantity":2}]}`. Cart order and repeated lines for the same SKU do not change the fingerprint. The response includes `order_id`, `status`, and `status_url`. The current setup deadline is five minutes from the reservation attempt that first succeeds.

For the checkout and status endpoints, the deployment gateway authenticates the shopper and replaces incoming `Authorization` and `X-Shopper-ID` headers before forwarding the request. It sends `Authorization: Bearer <gateway token>` and the authenticated shopper ID in `X-Shopper-ID` over a protected upstream connection. Configure the same gateway token in the server's `CHECKOUT_GATEWAY_TOKEN` environment variable. Without a configured token, the endpoints return `401`.

An `OrderRequested` outbox event contains:

| Field | Purpose |
|---|---|
| `event_id` | Deduplicates relay and queue delivery. |
| `order_id` | Stable ID used by the order consumer and payment provider idempotency key. |
| `idempotency_key` | Connects client retries to the same checkout. |
| `items` | SKU and quantity pairs covered by the reservation. |
| `requested_at` | Supports tracing and checkout-creation timeout checks. |

A payment event contains:

| Field | Purpose |
|---|---|
| `event_id` | Identifies and traces the provider event. |
| `order_id` | Connects the payment result to the order. |
| `payment_vendor_tx_id` | Links to the provider's transaction record. |
| `outcome` | `paid` for confirmed payment or `failed` when the provider confirms the session ended unpaid. |
| `occurred_at` | Helps compare the payment time with the payment deadline. |

## Capacity and scaling

For normal checkout, 20,000 admitted attempts/s is a peak benchmark target for carts whose items fit on one inventory shard. The load estimates assume every attempt reserves three distinct items and stays open for the full 10-minute payment window. Recalculate with measured traffic and payment times.

| Estimate                      | Math                                                                               | Result                                                              |
| ----------------------------- | ---------------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| Checkouts waiting for payment | 20,000 checkouts/s × 600 s                                                         | 12 million checkouts                                                |
| Active reservation rows       | 12 million checkouts × 3 items                                                     | 36 million rows                                                     |
| Raw reservation data          | 36 million rows × 200 bytes/row                                                    | About 7.2 GB, before indexes, database overhead, logs, and replicas |
| Checkout write rate           | 20,000/s × (3 stock updates + 3 reservation inserts + 1 workflow + 1 outbox event) | About 160,000 logical row writes/s                                  |
| Settlement hold-state writes  | 20,000 checkouts/s × 3 reservation state changes                                   | About 60,000 logical row writes/s for holds alone                    |
| Order-event bandwidth         | 20,000 `OrderRequested` events/s × 1 KB/event                                      | About 20 MB/s, or 72 GB/hour                                        |

- The inventory write estimates assume one stock update per item and concurrent peak checkouts and settlements. Actual load depends on repeated SKUs, retries, payment timing, and index/WAL amplification.
- Size the outbox and queue for the longest expected outage: at 1 KB/event, a one-hour peak backlog is about 72 GB before overhead. 
- Include Checkout Store traffic, settlement outbox writes, and stock releases in the peak benchmark. Check whether 99% of checkout requests finish in under 500 ms.

## Flash-sale checkout

Flash-sale checkout supports one SKU per order.

### Workload characteristics and capacity estimate

Flash sale admission is included in the existing system peak of 20,000 admitted checkout attempts/s.

| Requirement               | Normal checkout                            | Flash sale                          |
| ------------------------- | ------------------------------------------ | ----------------------------------- |
| Peak incoming requests/s  | 20,000                                     | 100,000 upstream                    |
| Peak admitted checkouts/s | 20,000                                     | Up to 20,000                        |
| Traffic distribution      | Multiple inventory IDs                     | One hot inventory ID                |
| Items per checkout        | Three distinct items (capacity assumption) | One SKU, potentially multiple units |
| Initial available stock   | Varies                                     | 10,000 units                        |
| Payment window            | 10 minutes                                 | 10 minutes                          |
| Checkout latency          | p99 < 500 ms                               | p99 < 500 ms for admitted requests  |
| Overselling tolerance     | Zero                                       | Zero                                |

This section starts after shoppers are let through to checkout. The rules for queuing shoppers, blocking bots, and deciding who goes first are handled before that point.

Assume one physical inventory shard can handle 5,000 reservation attempts/s. This sizing assumption must be verified by benchmarking.

| Estimate | Math | Result |
|---|---|---|
| Minimum shard count before retries | 20,000 / 5,000 | 4 shards |
| Baseline shard count at 50% target utilization, before retries | 20,000 / (5,000 × 0.5) | 8 shards |
| Initial stock per bucket | 10,000 / 8 | 1,250 units |
| Average admitted attempts per bucket | 20,000 / 8 | 2,500/s |
| Initial stock exhaustion at one unit per successful checkout | 10,000 / 20,000 | 0.5 seconds (idealized) |

The 20,000/s target is an attempt rate, not a sustained successful reservation rate. The shard estimate assumes one reservation attempt per admitted checkout and an even spread across independently provisioned shards. Each bucket retry adds a shard attempt. Without releases or replenishment, at most 10,000 one-unit reservations can succeed. After depletion, requests should be filtered upstream or rejected without creating orders. Benchmarks must include retries, settlement, releases, routing records, replication, and uneven load.

### Bucket sharding and request routing

Split 10,000 units of one popular item across eight shards, with one bucket of 1,250 units on each shard. Each unit belongs to exactly one bucket, identified by `(inventory_id, bucket_id)`.

Buckets spread reservation writes across shards. Each checkout must fit in one bucket. If two buckets have two units each, a request for three units fails.

**Sold-out flag.** Set the flag for two seconds only if the latest versioned report from every bucket is at most two seconds old and shows zero stock. Clear it when a newer report shows stock. A stale flag can briefly reject a checkout even when stock is available.

Resolve saved attempts before checking the flag. New checkouts get `409 sold_out` while the flag is valid. When it expires, allow one rate-limited refresh per SKU across API instances. Return a retryable `503` to new checkouts while stock status is unknown. The Inventory Database still decides whether a reservation succeeds.

![The router saves its bucket choice before asking the inventory database to reserve stock. A confirmed rejection allows a different bucket. A timeout sends the retry back to the original attempt.](./assets/svg/order-inventory-flash-sale-routing.diagram.svg)

1. **Pick a candidate.** The router uses cached estimates to skip buckets that appear to have too little stock or sit on busy shards. It picks randomly among the remaining buckets, favoring those with more stock and spare capacity. The cache can be stale. If no bucket looks eligible, the router checks the database within the retry budget or returns a retryable response.
2. **Save the choice.** Before asking for stock, the router saves the selected bucket and attempt version in the shared Checkout Store’s routing record. Concurrent retries reuse this record. A conditional update lets only one retry advance to the next bucket after the original shard durably rejects the attempt.
3. **Ask the database to reserve stock.** The chosen shard checks whether its bucket has enough units and saves the attempt outcome. The database's answer determines whether the reservation succeeded.

**Retry and recovery.** The next step depends on what the original shard can confirm.

| Result                | What the router does                                                                                                                                                                                     |
| --------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Confirmed rejection   | Try another bucket within the retry and time limits. First, the original shard must record that the attempt ended without a reservation and prevent delayed copies of that attempt from reserving stock. |
| Timeout or lost reply | Check or replay the same attempt on the same bucket. The reservation may already have succeeded. If the router crashed after the shard committed, recover the existing order ID from that attempt.       |

The chosen bucket saves the reservation, the attempt result, and the order event in one transaction. Payment and expiry use the same bucket.
