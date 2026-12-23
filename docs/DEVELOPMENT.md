# Beal House: development and operations

Booking engine, marketing site, and admin console for a 7-room inn. One Go binary
serves the JSON API and an embedded React SPA. See [ARCHITECTURE.md](../ARCHITECTURE.md)
for the design and the build order this repo follows.

**Status:** steps 1–7 are done, and the site is up on its staging address with
the seed, the photographs, Resend and sandbox Stripe keys — the full Stripe
verification matrix was run against that sandbox on 2026-09-09. What is left
is not code: the owner's own words and photographs for the two rooms the old
site never had, the switch to live keys, and the DNS cutover.
`STRIPE_FAKE=true` walks the whole booking journey on a machine with no keys.

| Working today | Where |
|---|---|
| The booking flow, search → hold → pay → confirmed | [web/src/routes](../web/src/routes) |
| Double-booking prevention | [internal/occupancy](../internal/occupancy/occupancy.go) |
| `POST /api/bookings` — books and holds, revalidating server-side | [internal/booking](../internal/booking/booking.go) |
| Sellable spans per room, for the date picker | [internal/availability](../internal/availability/calendar.go) |
| Deposits, tax, refunds | [internal/pricing](../internal/pricing/pricing.go) |
| Payments, the ledger and the webhook | [internal/payments](../internal/payments) · [internal/gateway](../internal/gateway) |
| The ten emails, queued not sent inline | [internal/email](../internal/email) |
| Passkey sign-in, no password anywhere | [internal/admin](../internal/admin) |
| Everything the owner does once signed in | [internal/console](../internal/console) |
| Photograph upload and serving | [internal/media](../internal/media) |
| Per-route `<head>`, JSON-LD, sitemap | [internal/httpx/meta.go](../internal/httpx/meta.go) |
| Deploying, backups and the restore drill | [deploy/](../deploy/README.md) |

## Prerequisites

| Tool | Notes |
|---|---|
| Go 1.26+ | `goose` and `sqlc` come from `go tool`, so nothing extra to install |
| Node 22.22+ | for the Vite build and the Playwright suite |
| Docker | local Postgres via `docker compose` |
| GNU make | optional — every target is a one-line command, listed below |

## First run

```bash
cd web && npm install && npm run build && cd ..
go build -o bin/bealhouse ./cmd/server
./bin/bealhouse
```

Then open <http://localhost:8080>. `/api/health` reports whether the database is
reachable; it stays `200 OK` either way so the binary is diagnosable when
Postgres is down.

With make: `make dev`.

## Database

```bash
docker compose up -d postgres
cp .env.example .env
go tool goose -dir internal/db/migrations postgres "$DATABASE_URL" up
```

The app boots without `DATABASE_URL` — health just reports `db: not_configured`.
That is deliberate, so frontend work does not require Postgres running.

**Postgres, not SQLite**, because `room_occupancy` relies on a GiST exclusion
constraint to make double-booking structurally impossible. Migration 00001
installs `btree_gist` for exactly that reason.

## Behind a proxy

`POST /api/bookings` is rate limited per client address, because it is anonymous
and every call takes a room off sale for the hold TTL. **Deployed behind Caddy,
set `BEHIND_PROXY=true`** — otherwise every guest looks like the proxy, shares one
bucket, and legitimate traffic starts seeing 429s. Locally it stays unset: the
header it enables is only trustworthy when something trusted sets it.

## Day-to-day

| Task | Command |
|---|---|
| Frontend with HMR | `cd web && npm run dev` → <http://localhost:5173> (proxies `/api` to :8080) |
| Full binary | `make dev` |
| Go tests | `go test ./...` |
| New migration | `go tool goose -dir internal/db/migrations -s create <name> sql` |
| Apply migrations | `go tool goose … up`, or `./bin/bealhouse migrate up` — same files |
| Regenerate queries | `go tool sqlc generate` |
| Concurrency, hard | `make stress`, or `go test ./internal/occupancy/ ./internal/booking/ ./internal/console/ -count=100 -timeout 20m` |
| Deploy | `BEAL_HOST=inn@… ./deploy/deploy.sh` — see [deploy/README.md](../deploy/README.md) |

The binary carries the migrations as well as the SPA, so `bealhouse migrate up`
brings a database up to the shape that exact binary expects with nothing else
installed beside it. `go tool goose` reads the same files and stays the
convenient thing locally; there is one history, not two.

CI ([.github/workflows/ci.yml](../.github/workflows/ci.yml)) runs gofmt, vet, the
generated-code check, and the full suite against a real Postgres on every push —
under `-race`, which is the one place it can run, since the development machine
has no C compiler. The 100× concurrency suite runs nightly.

For frontend work, run the Go binary and `npm run dev` side by side. For anything
touching the API, rebuild the binary — the SPA it serves is the one embedded at
compile time.

## Layout

```
cmd/server/              the binary: HTTP server and job runner, plus the
                         migrate, enroll and vapid subcommands
cmd/importphotos/        one-shot: the old site's photographs, through the upload pipeline
cmd/importowners/        one-shot: the About page's photograph
internal/config/         environment + .env loading
internal/httpx/          chi router, JSON API, the Stripe webhook, the per-route
                         head and body, SPA serving with history fallback
internal/availability/   the search: capacity, occupancy, rates, min stay;
                         and the sellable spans the date picker greys from
internal/booking/        a booking and its hold, in one transaction; the manage
                         link; the hold sweep and the departure-morning note
internal/occupancy/      the exclusion constraint and its error translation
internal/rates/          seasons to nightly calendar
internal/pricing/        integer-cent money: deposits, tax, refunds
internal/payments/       the payment state machine, the ledger, refunds, the T-7
                         charge — and no Stripe SDK
internal/gateway/        everything Stripe-shaped: the adapter, the fake, the webhook parser
internal/jobs/           the durable job runner
internal/email/          the ten messages, their editable copy, the Resend sender
internal/push/           Web Push to the owner's phones
internal/admin/          passkey sign-in and sessions
internal/console/        everything the owner does once signed in
internal/media/          photograph upload, re-encoding and serving
internal/pdf/            the confirmation PDF
internal/sentry/         error reporting, as an slog handler
internal/civil/          the inn's calendar in America/New_York
internal/testdb/         test helpers: real Postgres, rolled-back transactions
internal/db/migrations/  goose SQL migrations
internal/db/queries/     hand-written SQL; sqlc generates Go into internal/db/gen
internal/db/seed/        the seven rooms, the owner's copy, the local area, the
                         rate grid, and a mock menu for development only
web/src/lib/             the API clients, civil dates, money, span rules
web/src/routes/          the public pages and the booking flow; admin/ is the console
web/e2e/                 the Playwright suite
web/embed.go             embeds web/dist into the binary
deploy/                  units, Caddyfile, deploy, backup and restore scripts
scripts/                 stripe-test-mode.sh: every money path against Stripe's test mode
```

Dates in the frontend are `YYYY-MM-DD` strings, never `Date` objects. A `Date`
is an instant, and the moment one is used for a check-in the guest's browser
timezone starts deciding what day it is — someone in Los Angeles opening the
picker at 9pm would be offered yesterday. `web/src/lib/dates.ts` mirrors
`internal/civil` on the server.

Tests need Postgres running and seeded; they skip cleanly when it is not
reachable. Tests that rewrite reference data run inside a rolled-back
transaction, so `go test ./...` never leaves the dev database altered.

The browser suite is Playwright, and it starts the binary itself:

```bash
cd web && npx playwright install chromium && npx playwright test
```

It covers what only a browser can — that the booking flow's screens join up and
carry one total between them, that the `<head>` the Go server writes reaches the
document, and that the console's gate holds — against the stand-in payment
processor, so it needs no Stripe account. It books real rooms in its own stretch
of the calendar and clears them before and after the run.

`web/dist/` is committed with an empty `.gitkeep` because `//go:embed all:dist`
will not compile against a missing directory. Vite's `emptyOutDir` deletes it on
every build, so a small plugin in `vite.config.ts` writes it back.

## Content ownership

Room descriptions, photos, amenities, and rate seasons are all owner-managed
through the admin console, and none of it should be edited in SQL now that the
console exists.

The seed is in halves. `rooms.sql` is the seven rooms as facts and marks every
description `PLACEHOLDER`. `content.sql` is provisional copy transcribed off the
inn's current site — the owner's own sentences — and fills amenities and clears
those placeholders; only one of the seven rooms is described there, because only
one was described on the site it came from. (That site has since added a Flume
Suite paragraph, not yet transcribed — see OWNER-SETUP §2.) `menu-mock.sql` is invented structure
for exercising the editor and must not reach production. `rates.sql` is the
inn's real seasons and prices, and it is the one seed whose numbers charge a card.

**[OWNER-SETUP.md](../OWNER-SETUP.md) is the checklist**: every screen that still
needs the owner, where it is, and what is placeholder in the database today.

## Not yet built

Step 8, launch, and most of what is left there is an account or a decision
rather than code — see the checklist at the end of
[deploy/README.md](../deploy/README.md). The deploy layer itself is written and the
restore drill has been run.

What needs an account is in: `gateway.Stripe` has been through the verification
matrix in ARCHITECTURE.md against a sandbox — test cards, 3-D Secure,
`stripe listen`, Test Clocks — and `email.Resend` sends from the staging box.
Going live is swapping the three Stripe keys for the live set and registering
the webhook on the final domain. Push notifications need no account, only a
`bealhouse vapid` key pair, which the box has.

What needs the owner: one read of the rate grid (it is already the inn's real
prices, and the one thing here that charges a card), room descriptions,
photographs for two rooms, the menu, the page prose, and a pass over the ten
email messages — all of it in [OWNER-SETUP.md](../OWNER-SETUP.md). Everything but
the rates renders as *nothing* until written, rather than as a placeholder
somebody has to remember to delete.

AVIF is deliberately not built (decision #16). Photographs ship as a ladder of
four widths in JPEG and WebP; AVIF is feasible with no cgo, and would move the
encoding into a background job for the last slice of the saving.
