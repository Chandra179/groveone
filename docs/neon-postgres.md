# Groveone on Neon PostgreSQL

Inventory (reservations, checkout routes, holds and outbox) and Orders
(orders, payment events and settlement) now require PostgreSQL. There is
no embedded SQL backend or fallback. Badger is unchanged. The two
services still use independent connections and keep their datasets
separate; two databases on one Neon compute share an outage domain.

## Fresh deployment

1. In a Neon **Free** project create databases named `groveone_inventory`
   and `groveone_orders`. Use a disposable project or branch for a pilot.
2. Set these values through deployment secrets or your local shell; do
   not paste real passwords into the repository or chat:

   | Variable | Value |
   | --- | --- |
   | `POSTGRES_DSN` | Inventory runtime URL, pooled or direct |
   | `ORDER_POSTGRES_DSN` | Orders runtime URL, pooled or direct |
   | `POSTGRES_MIGRATION_DSN` | Inventory direct URL with schema permissions |
   | `ORDER_POSTGRES_MIGRATION_DSN` | Orders direct URL with schema permissions |

   Use Neon TLS connection settings (`sslmode=require` or preferably
   `verify-full`). Also set `BADGER_DIR`, `CHECKOUT_GATEWAY_TOKEN` and
   `PAYMENT_WEBHOOK_SECRET` for the deployment. The container has
   `/app/groveone-migrate` as an alternative to building from source.
3. Run `make migrate-up`, then `make run`. The migration command is
   versioned and repeatable; each database's schema changes commit in a
   single transaction. The application does not do schema writes at startup.
   Check `/ready` and verify checkout through the outbox and order creation
   before sending real traffic. A fresh environment has no purchasable stock
   until provisioned.

If you already have data, **do not** route writes to empty databases.
This change installs the PostgreSQL schema, not a data importer. Back up
both original database files, stop writers and workers, and plan and verify
a one-time transfer before cutover. Copy both stores at a consistent
quiescent point so pending outbox and settlement work can be replayed with
the same identifiers. Check row totals, stock and holds, order and payment
states, pending events, and idempotent replay on staging first. Retain the
old files offline until the new deployment is verified; they are not a
runtime fallback. Do not switch back to stale files after accepting writes
on the new database.

## Verify locally (no Neon credentials needed)

Use a dedicated PostgreSQL 17 test database with a role that can create
schemas. Never point the tests at production. The integration fixtures
create and clean up a separate random schema per test.

```sh
export TEST_POSTGRES_DSN='postgresql://postgres:local_password@127.0.0.1:5432/groveone_test?sslmode=disable'
make test
make bench
```

Without `TEST_POSTGRES_DSN` the database-dependent tests skip; CI sets it
and runs the full checks. Concurrent reservations keep their conditional
stock writes and atomic outbox writes; multi-statement state transitions
run at serializable isolation and retry PostgreSQL serialization failures
or deadlocks, not arbitrary connection errors. A passing test suite is not
a throughput or crash-durability benchmark.

Neon Free suspends the compute after five minutes without database
activity. Groveone's worker loop polls once per second; stop the app and
workers between pilot runs, then check Neon compute activity. Leaving the
app up can consume the entire free quota even without customer traffic.
See [Neon plans](https://neon.com/docs/introduction/plans).
