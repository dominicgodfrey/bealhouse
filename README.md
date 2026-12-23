# Beal House

The direct booking engine, marketing site and owner's admin console for a seven-room inn in Littleton, New Hampshire, shipped as a single Go binary with the React frontend embedded in it.

<!-- TODO(Dom): screenshot of the home page with the date search -->
<!-- TODO(Dom): short GIF of search -> room -> confirm -> pay -> confirmed (record it with STRIPE_FAKE=true so no real card appears) -->
<!-- TODO(Dom): screenshot of the admin console's Today view or calendar on a phone, with sample data only -->

## Why

The inn is my family's business. It had only a placeholder website, so I built the whole web property from scratch: guests search dates and book a room directly, the site carries the restaurant menu, events and the inn's story, and the owners run everything from their phones without touching a database.

The interesting constraint is that the inventory is tiny. Seven rooms means a double booking, a lost payment or a held room that never comes back is a real cost to a real business, so most of the engineering here is about correctness under concurrency and failure rather than scale.

## Highlights

- **Double booking is impossible at the database level.** Confirmed stays, checkout holds and owner date blocks all live in one `room_occupancy` table guarded by a Postgres `EXCLUDE USING gist (room_id WITH =, during WITH &&)` constraint. Claims take a per-room advisory lock first, which removed a real deadlock that a concurrency test firing simultaneous bookings at the last free room surfaced about once in 25 runs. That suite runs 100 times nightly in CI.
- **Payments that survive retries, races and crashes.** Stripe webhooks are signature-verified and idempotent on `(stripe_id, status)`, so a declined attempt and a later success on the same PaymentIntent are both kept. The ledger only grows (refunds are rows, never subtractions). If a payment lands after a room's hold has lapsed, the stay re-claims the room through the same constraint, and if it was resold in the meantime the guest is refunded in full automatically.
- **A test double that cannot reach production.** `STRIPE_FAKE=true` swaps in a processor that mints `_fake`-prefixed ids and signs its own webhooks, so the whole journey (hold, pay, webhook, confirmed stay, confirmation email) runs on a laptop with no Stripe account. Everything downstream of it is the production code path. It refuses to start unless it is explicitly enabled, no Stripe variable is set, and the environment is `dev`.
- **Durable background work without a queue server.** Expiring holds, the "you will be charged tomorrow" email, the off-session balance charge and push notifications run from one Postgres jobs table polled with `FOR UPDATE SKIP LOCKED`. Claimed jobs are leased rather than deleted, so a crash mid-job means the work comes back on its own, and every handler is written to tolerate running twice.
- **Phishing-resistant admin sign-in.** The console uses passkeys (WebAuthn) with no password anywhere. Nothing stored server-side is a credential, and sessions are hashed rows.
- **Pages crawlers can actually read.** The Go server writes each route's title, description, canonical URL, Open Graph tags and schema.org JSON-LD into the HTML before serving it, from the same queries the page's own API calls use, and prerenders the page body for crawlers that never run JavaScript. It also generates `sitemap.xml`, `robots.txt` and `llms.txt` from live data.

## Architecture

```mermaid
flowchart LR
    G["Guest browser"] --> C["Caddy<br/>TLS"]
    O["Owner's phone<br/>(passkey)"] --> C
    C --> B["bealhouse binary<br/>chi router, JSON API,<br/>embedded React SPA,<br/>job runner"]
    B --> P[("PostgreSQL<br/>bookings, occupancy,<br/>ledger, jobs")]
    B --> M["Media on disk<br/>content-addressed"]
    B <-->|PaymentIntents, webhooks| S["Stripe"]
    B -->|queued email| R["Resend"]
    B -->|web push| W["Owner's browsers"]
```

One binary carries the API, the built SPA (`embed.FS`), the SQL migrations and the background job runner, so shipping a release is copying one file to the server and running `bealhouse migrate up` there. Queries are hand-written SQL compiled to type-safe Go by sqlc; CI fails if the generated code is stale. Money is integer cents everywhere, and dates on both sides are civil `YYYY-MM-DD` values in the inn's time zone, never JavaScript `Date` objects, so a guest's browser time zone cannot shift a check-in day.

| Area | Where |
|---|---|
| Search, sellable date spans for the picker | `internal/availability` |
| A booking and its hold, in one transaction | `internal/booking` |
| The exclusion constraint and its error translation | `internal/occupancy` |
| Seasonal rates materialized to a nightly calendar | `internal/rates` |
| Deposits, balance, tax and refunds | `internal/pricing`, `internal/payments` |
| Stripe, the fake processor, webhooks | `internal/gateway` |
| Durable jobs | `internal/jobs` |
| Passkey sign-in and sessions | `internal/admin` |
| Everything the owner does once signed in | `internal/console` |
| Transactional email, PDF confirmations, web push | `internal/email`, `internal/pdf`, `internal/push` |
| Photo upload, resizing and serving | `internal/media` |
| Router, middleware, rate limiting, head and prerender | `internal/httpx` |
| Frontend routes (guest site and `/admin`) | `web/src/routes` |
| Deploy, nightly backup, weekly restore drill | `deploy/` |

[ARCHITECTURE.md](ARCHITECTURE.md) is the full design record: every decision, its reasoning, and the revisions.

### The admin console

A mobile-first console at `/admin` covers the day-to-day: a Today view, a calendar and list of bookings, manual bookings and date blocks, cancellations and refunds, collecting an outstanding balance, the room-by-season rate grid, room descriptions and photos, the restaurant menu, events, page copy, the text of the transactional emails, and inquiries from the contact form. Owners get a web push notification when a booking is confirmed.

## Tech stack

- **Backend:** Go, chi, pgx, sqlc, goose, stripe-go, go-webauthn
- **Database:** PostgreSQL (17 in CI and production; `btree_gist` for the exclusion constraint)
- **Frontend:** React 19, TypeScript, Vite, React Router, Tailwind CSS, Stripe Elements
- **Services:** Stripe (payments), Resend (email), Sentry (errors), Web Push (VAPID)
- **Testing:** Go tests against a real Postgres, Playwright for the browser journey
- **Ops:** Caddy, systemd units and timers, GitHub Actions

## Running locally

Requires Go 1.26+, Node 22+ and Docker (for Postgres).

```bash
# Postgres, schema and seed data
docker compose up -d postgres
cp .env.example .env
export DATABASE_URL='postgres://bealhouse:bealhouse@localhost:5432/bealhouse?sslmode=disable'
go run ./cmd/server migrate up
make seed

# build the SPA, then the binary that embeds it
cd web && npm ci && npm run build && cd ..
go build -o bin/bealhouse ./cmd/server

# walk the whole booking journey with no Stripe account
STRIPE_FAKE=true ./bin/bealhouse
# open http://localhost:8080
```

The binary also boots with no `DATABASE_URL` at all, so frontend work does not need Postgres; `/api/health` reports what is and is not configured. For hot reload, run the binary and `cd web && npm run dev` side by side (Vite proxies `/api`). `make help` lists every task.

## Tests

```bash
go test ./...                                      # needs Postgres running, migrated and seeded
go test -race -count=1 ./...                       # what CI runs
go test ./internal/occupancy/ ./internal/booking/ ./internal/console/ -count=100   # the concurrency suite, hard
cd web && npx playwright install chromium && npx playwright test                  # browser journey
```

Tests run against a real Postgres, because the guarantees they check (the exclusion constraint, the GiST index, transaction isolation) are Postgres properties. Tests that change reference data run inside a rolled-back transaction. CI runs `gofmt`, `go vet`, the sqlc freshness check, migrations through the binary itself, the full suite under `-race`, and the Playwright suite on every push, with the 100x concurrency suite nightly.

## Project status

All application features are built and the full Stripe test-mode verification has been run (test cards, 3-D Secure, webhooks, Test Clocks for the scheduled balance charge). What remains before launch is not code: final copy and photographs from the owners, live payment keys, and the DNS cutover to the inn's domain.

Deliberately out of scope for now: table reservations, guest accounts, gift cards and event deposits. Availability rows already carry a `source` column so syncing with booking channels can be added later as an adapter rather than a rewrite; no channel sync exists today.

## Operating it

Day-to-day development commands and the repo layout are in [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md). Deployment, backups and the restore drill are documented in [deploy/README.md](deploy/README.md). What the owners still configure from the console is in [OWNER-SETUP.md](OWNER-SETUP.md).

## License

No license file. <!-- TODO(Dom): this is a client/family site; "all rights reserved" (no LICENSE) is a reasonable choice. Say so explicitly here if you keep it that way. -->
