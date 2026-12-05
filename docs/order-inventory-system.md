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
- [API and event contract](#api-and-event-contract)
- [Capacity and scaling](#capacity-and-scaling)
- [Tradeoffs](#tradeoffs)
- [Flash sale workload and hot partition mitigation](#flash-sale-workload-and-hot-partition-mitigation)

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

The core domain:

- **Inventory owns availability:** The Inventory Database decides whether stock can be reserved.
- **Reserve before payment:** Checkout reduces available stock once and records a hold. Retrying the same checkout must not reserve it again.
- **Payment determines the hold:** Confirmed payment commits the hold without reducing availability again. A session that ended unpaid releases the hold and restores availability once. Unknown payment status keeps the hold.
- **Finalize after inventory:** An order becomes `finalized` only after its hold is committed, or `released` after its hold is released.

## State transitions

Keep order, payment, reservation, and checkout-creation states distinct. A reservation can end as either `committed` or `released`. Once it reaches either state, that state is final.

| Part                  | States                                                                                            |
| --------------------- | ------------------------------------------------------------------------------------------------- |
| Checkout creation     | `order_creation_pending`, `pending_payment`, `expired`                                            |
| Order                 | `pending_payment`, `paid_pending_inventory`, `release_pending_inventory`, `finalized`, `released` |
| Payment               | `pending`, `paid`, `failed` (session ended unpaid)                                                |
| Inventory reservation | `reserved`, `committed`, `released`                                                               |

A payment result and the inventory outcome can differ temporarily. If payment is confirmed while the Inventory Database is unavailable, the order remains `paid_pending_inventory` and the durable task is retried. It is not `finalized` until the reservation is committed. The same rule applies to release: the order is not `released` until inventory confirms the hold was released.

## Checkout and reservation

![Checkout flow: confirmed reservation returns 202, insufficient stock returns 409, and an unknown commit outcome returns 503. After reservation, the worker either completes setup before sharing the payment link or expires checkout and verifies that the hold can be released.](./assets/svg/order-inventory-checkout.diagram.svg)

1. **Handle retries:** Store the checkout idempotency key and order ID in the Inventory Database. A retry returns the same workflow without reserving stock again.
2. **Reserve stock and queue work:** In one database transaction, reserve every item, create the stock holds, set a deadline for creating the order and payment session, save the `order_creation_pending` workflow, and add an `OrderRequested` event to the outbox. If any item is unavailable, roll back everything.
3. **Acknowledge checkout:** Once checkout confirms the transaction committed, return `202 Accepted` with the order ID, pending status, and status URL.
4. **Create the order and payment session:** Use the order ID for idempotency. Start session creation only while stock is reserved and the setup deadline is open. Setup and expiry compete to move checkout out of `order_creation_pending`.
   - **Setup wins:** Extend the hold to the payment deadline and save the session reference with checkout state `pending_payment` in one Inventory Database transaction. Then set the order to `pending_payment` before sharing the payment link. If the worker crashes between writes, retry from the saved checkout state and finish updating the order without overwriting a later state.
   - **Expiry wins:** Save `expired` and queue cleanup in the same transaction. Cleanup stops new session creation and resolves any in-flight attempt using the order ID. Release the hold only after confirming that no session exists and none can still be created, or that the session ended unpaid. If the result is unknown, keep the hold and retry. If it is paid, keep the hold and reconcile the payment.

## Inventory accounting

The Inventory Database stores `available` as the count of units that can be reserved now. Reserving, committing, and releasing update the count as follows, in the same transaction as the reservation-state change:

| Operation | Guard | Available-stock change | Reservation change |
|---|---|---|---|
| Reserve `q` units | `available >= q` | `available = available - q` | Create `reserved` hold |
| Commit | Hold is `reserved` | No count change | `reserved -> committed` |
| Release | Hold is `reserved` | `available = available + q` | `reserved -> released` |

A commit does not decrement stock again because the units left `available` at reservation time. A release increments stock only when the conditional transition from `reserved` to `released` succeeds. Repeated or racing commit/release tasks cannot apply the count change twice. Multi-item reservation is all-or-nothing within the Inventory Database transaction; cross-shard reservation requires a separate saga if items cannot share that transaction.

## Payment and inventory updates

![Payment and inventory finalization: verified events set a paid or release-pending order state and durable task; unknown status keeps the hold reserved, and the order becomes final only after inventory commits or releases every hold](./assets/svg/order-inventory-finalization.diagram.svg)

1. **Save the payment event:** The webhook verifies the provider's signature and stores the event in a durable queue before returning success. Duplicate event IDs are safe to replay.
2. **Record the outcome and task:** In one Order Database transaction, the Finalize Worker moves a `pending_payment` order to `paid_pending_inventory` for confirmed payment or `release_pending_inventory` when the provider confirms the session ended unpaid. Only the first transition succeeds and records the result and matching durable inventory task.
3. **Apply the inventory transition:** The Inventory Worker applies the same decision to every hold on the order, conditionally moving each hold from `reserved` to `committed` or `released`. Commit leaves `available` unchanged. Release restores the quantity once. The worker writes an inventory-result outbox event in the same Inventory Database transaction as the reservation update.
4. **Finalize the order:** The inventory-result relay publishes the outcome. The Order Service consumes it idempotently and marks the order `finalized` after all holds are committed, or `released` after all holds are released.
5. **Retry safely:** Workers retry tasks until completion. A crash after an inventory update but before acknowledging the task is safe because the reservation state transition and count update are atomic and conditional.

At the payment deadline, the expiry worker checks with the provider and submits the result to the same finalization flow. Release the hold only if the provider confirms the session ended unpaid. If payment is still possible or the result is unknown, keep the hold and check again. If payment is confirmed after the release decision was recorded, refund or reconcile it without changing that decision, even if inventory has yet to release the hold. Store the verified outcome and provider transaction ID, never card or bank credentials.

## API and event contract

| Endpoint | Method | Semantics |
|---|---|---|
| `/v1/cart/checkout` | `POST` | Returns `202` with `order_id`, `order_creation_pending`, and a status URL after confirming the reservation and outbox commit. Returns `409` for insufficient stock or `503` if the reservation outcome cannot be confirmed. Retry a `503` or timeout with the same idempotency key. |
| `/v1/payment/webhook` | `POST` | Verifies and durably queues the payment event before returning success. |
| `/v1/orders/{order_id}` | `GET` | Returns the stored checkout or order state and items, including `expired` if setup expired. Includes the payment link once the session is ready and the order state has been saved. |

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

For sizing, assume all 20,000 admitted checkout attempts per second reserve stock and stay open for the full 10-minute payment window, with three distinct items per checkout. Recalculate with measured traffic and payment times.

| Estimate                      | Math                                                                               | Result                                                              |
| ----------------------------- | ---------------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| Checkouts waiting for payment | 20,000 checkouts/s × 600 s                                                         | 12 million checkouts                                                |
| Active reservation rows       | 12 million checkouts × 3 items                                                     | 36 million rows                                                     |
| Raw reservation data          | 36 million rows × 200 bytes/row                                                    | About 7.2 GB, before indexes, database overhead, logs, and replicas |
| Checkout write rate           | 20,000/s × (3 stock updates + 3 reservation inserts + 1 workflow + 1 outbox event) | About 160,000 logical row writes/s                                  |
| Settlement hold-state writes  | 20,000 checkouts/s × 3 reservation state changes                                   | About 60,000 logical row writes/s for holds alone                    |
| Order-event bandwidth         | 20,000 `OrderRequested` events/s × 1 KB/event                                      | About 20 MB/s, or 72 GB/hour                                        |

- The write estimate assumes one stock update per item and that new checkouts and settlements both run at peak; actual load depends on repeated SKUs, retries, payment timing, and index/WAL amplification. 
- Size the outbox and queue for the longest expected outage: at 1 KB/event, a one-hour peak backlog is about 72 GB before overhead. 
- Settlement also writes inventory-result outbox rows and updates stock when holds are released. Benchmark at peak while checking the checkout latency target of under 500 ms for 99% of requests.

## Tradeoffs

- **Reserve before payment.** A stock hold prevents overselling while the shopper pays, but it also makes those units unavailable to other shoppers until payment succeeds or the hold is released.
- **Create orders asynchronously.** Checkout can accept a request while the Order Database is down once the reservation and outbox event are saved. The shopper may have to wait for the payment link, and workers must handle retries safely.
- **Split stock for popular items.** Buckets spread reservation writes across shards, but they add routing and recovery work. A checkout must fit in one bucket. If two buckets each have two units left, a request for three units still cannot be filled.

## Flash sale workload and hot partition mitigation

This section covers checkout requests from reservation through payment and inventory finalization. Bucket-sharded inventory initially supports single-SKU checkouts; cross-shard multi-item reservations remain out of scope.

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

![The router saves its bucket choice before asking the inventory database to reserve stock. A confirmed rejection allows a different bucket. A timeout sends the retry back to the original attempt.](./assets/svg/order-inventory-flash-sale-routing.diagram.svg)

1. **Pick a candidate.** The router uses cached estimates to skip buckets that appear to have too little stock or sit on busy shards. It picks randomly among the remaining buckets, favoring those with more stock and spare capacity. The cache can be stale. If no bucket looks eligible, the router checks the database within the retry budget or returns a retryable response.
2. **Save the choice.** Before asking for stock, the router saves the selected bucket and attempt version in a durable record keyed by the checkout idempotency key. The record also keeps the order ID, a fingerprint of the request, and its state. Concurrent retries reuse this record. Conditional updates let only one retry advance to the next attempt.
3. **Ask the database to reserve stock.** The chosen shard checks whether its bucket has enough units and saves the attempt outcome. The database's answer determines whether the reservation succeeded.

**Retry and recovery.** The next step depends on what the original shard can confirm.

| Result                | What the router does                                                                                                                                                                                     |
| --------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Confirmed rejection   | Try another bucket within the retry and time limits. First, the original shard must record that the attempt ended without a reservation and prevent delayed copies of that attempt from reserving stock. |
| Timeout or lost reply | Check or replay the same attempt on the same bucket. The reservation may already have succeeded. If the router crashed after the shard committed, recover the existing order ID from that attempt.       |

The chosen bucket saves the stock reservation, the attempt result, and the event that starts order processing in one transaction. Checkout returns `202 Accepted` after that transaction succeeds. If the request times out, check the same bucket because the reservation may already have succeeded. Payment and expiry also use that bucket.
