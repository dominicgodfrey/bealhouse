# Working on Beal House

Direct booking engine, marketing site, and admin console for a 7-room inn.
[ARCHITECTURE.md](ARCHITECTURE.md) is the design and the numbered decisions;
[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) is how to run it. Read the decisions table before changing
anything about money, dates, or availability — several were revised after the
document was first written and the revisions are marked.

**Build-order steps 1 through 7 are done and the site is up on its staging
address with sandbox Stripe keys and Resend configured.** The full Stripe
verification matrix in ARCHITECTURE.md was run against a sandbox on 2026-09-09.
What is left is the owner's content, the switch to live keys and the DNS
cutover — see *Step 4* below and the checklist at the end of
`deploy/README.md`. `STRIPE_FAKE` is for a laptop with no keys, so the whole
journey stays walkable locally.

## Core flows live in one place (read before adding code)

The code here is mostly written by AI agents. Its tests pass; what goes wrong is
inner quality: the same rule written again in a new place, in fresh words, so
copies drift apart without any test failing. An audit on 2026-12-20 found
almost no copy-pasted code and about a dozen copies of "what is owed". These
are the issue types it found most often, and the rule for each.

**Core flows:** quote and price, hold and booking, payment and webhook, T-7
balance charge, cancellation and refund, what is owed, booking status, policy
figures (deposit, charge time, lead days), dates in the inn's time zone.

1. **One rule, one function.** Before writing a money, status or date rule,
   search for the one that exists and call it. The homes:
   - what is owed, whether a stay is live, whether the rest can be collected
     now, the status names: `internal/stay` (`Owed`, `Remaining`, `IsLive`,
     `Collectable`);
   - prices, deposits, tax, penalties, refunds: `internal/pricing`;
   - calendar dates: `internal/civil`, and `web/src/lib/dates.ts` on the web;
   - dollars and percentages typed by the owner: `web/src/lib/money.ts`.
   A second copy is allowed only if calling the first is massively worse, and
   then it gets a test that pins the two together.
2. **The web displays, the server decides.** The web does not work out money
   or "may I" rules. The server sends the answer as a field or a flag
   (`outstandingCents`, `collectable`, `cancellable`, `refundableCents`) and the
   screen shows it. A new rule the screen needs is a new field, not new math.
3. **The database holds the invariants.** Double booking (the exclusion
   constraint), status moves (the trigger in migration 00032), money checks.
   A rule only the callers enforce is one caller away from broken.
4. **An amount is an amount.** Never let zero or a missing value mean "all".
   Full refunds go through `queueFullRefund`; `QueueRefund` and
   `QueueManualRefund` refuse zero.
5. **A screen that acts on a figure sends the figure it showed**, and the server
   refuses if it has changed (`CancelAsQuoted`, `RefundAsShown`). Two tabs or
   two owners are normal here.
6. **Anything that can take days is recorded as in flight**, so a retry or a
   scan does not start it again after an idempotency key lapses (the T-7 charge
   marks `balance_charge_settling_at`).
7. **Comments say why, not history.** No "used to", no audit IDs as the only
   explanation; git and the audit report hold the history. A comment that
   states a guarantee ("nothing here computes money") must stay true, so check
   it when you change the code under it.
8. **Every money parser and converter has a unit test**, in Go or in
   `web/unit/` (`npm run test:unit`, plain Node, no framework).

Before merging, grep the diff for subtraction on `TotalCents`/`totalCents`,
raw status strings (`"confirmed"`), `new Date(` on the web and literal policy
figures ("12pm", "seven days", 50 for the deposit). Each hit is either a call to
the one home of that rule or a reason written in the commit message.

## Local setup

Postgres runs in Docker; the app does not.

```bash
docker compose up -d postgres
go tool goose -dir internal/db/migrations postgres "postgres://bealhouse:bealhouse@localhost:5432/bealhouse?sslmode=disable" up
```

Then load the seed — **tests fail without it**, since they assert against the
seven real rooms and a priced calendar:

```bash
docker compose exec -T postgres psql -U bealhouse -d bealhouse -v ON_ERROR_STOP=1 -f - < internal/db/seed/rooms.sql
```

...and the same for `internal/db/seed/rates.sql`.

Build and run:

```bash
cd web && npm install && npm run build && cd .. && go build -o bin/bealhouse ./cmd/server
```

The binary needs `DATABASE_URL` set (or a `.env`) for `/api/availability`; without
it the server still boots and reports `db: not_configured`.

## Environment quirks on this machine

- **`make` is not installed.** The Makefile is accurate but you must run the
  underlying commands, or install make.
- **Go and Docker may be missing from a shell's PATH** even though both are on the
  persisted PATH — shells started before installation carry a stale copy. Prefix
  with `C:\Program Files\Go\bin` and
  `C:\Program Files\Docker\Docker\resources\bin` if a command is not found.
- **`go test -race` does not work** — it needs cgo and there is no C compiler here.
  Stress concurrency with `-count=N` instead.
- **`go build -o bin/bealhouse` writes `bin/bealhouse`, with no `.exe`.** If a
  `bin/bealhouse.exe` is lying around from some earlier build, `./bin/bealhouse.exe`
  starts *that* one and it can be days old — a route added an hour ago 404s and
  everything else looks fine, which is a long way to chase. Run the extensionless
  file, or check the timestamps in `bin/` before believing a smoke test.
- **Docker Desktop can fail to start after an unclean shutdown**, crashing with
  "remove …engine.sock: The file cannot be accessed by the system." It leaves
  orphaned AF_UNIX socket reparse points that nothing — not Docker, not
  `Remove-Item`, not `del` — can delete. **Rename the parent directory aside**
  and it starts clean; Docker recreates it. The two seen so far are
  `%LOCALAPPDATA%\docker-secrets-engine\` and `%LOCALAPPDATA%\Docker\run\`, and
  the error names whichever it hit first.
  **Rename both in the same stop, before starting Docker again.** Fixing the one
  in the message and restarting does not converge: the failed startup recreates
  the directory you just renamed and leaves a fresh orphan in it, so the next
  attempt fails on the other one, and the one after that on the first again.
  Watched from the log it looks like the same bug reappearing, and it is really
  two of them taking turns. `%LOCALAPPDATA%\Docker\log\host\com.docker.backend.exe.log`
  is where the real error is; the GUI only offers Quit.
  The dialog's "Reset to factory defaults" would also fix it and would destroy
  every container and volume, including this project's Postgres data. Do not.
- **Do not rewrite Go or SQL files with PowerShell string replacement.** It mangles
  UTF-8; em-dashes in comments came back as mojibake. Use the Edit tool, and run
  `gofmt -l .` afterwards either way.
- **The live box is reachable from here** as `inn@<host in ~/.ssh/known_hosts>`
  with `~/.ssh/beal_ed25519`, passwordless sudo, exactly as `deploy/README.md`
  provisions it. **Reads work from a session; writes do not.** The auto-mode
  permission classifier refuses any `scp` to the box and any `ssh` that runs
  `sudo` on it, whatever the phrasing — it refused tar, scp, a script
  containing them, and a one-line `UPDATE`. Do not keep rephrasing: prepare the
  files and the exact command, hand them to the user, and verify the result
  afterwards over the public site or a read-only `ssh`. When handing over a
  command, read the quoting traps under *The photographs, once* in
  `deploy/README.md` first — three of the four commands handed over on
  2026-09-09 failed on them.

## Conventions that matter

- **Money is integer cents. Never floats, anywhere.** Both rates — tax and the
  refund processing retention — cross the database boundary pre-scaled to
  hundred-thousandths (`pricing.Rate`) so no numeric is ever decoded into a
  float64.
- **A refund always keeps the card processor's cut** (decision #26, 3% in
  `settings.refund_processing_rate`). Stripe does not return its fee when a
  payment is refunded, so `pricing.Refund` retains `max(penalty, fee)` — the max,
  not the sum, or a late cancellation pays for the same transaction twice. The
  fee rounds **up**. `TestRefundNeverLeavesTheInnOutOfPocket` is the property
  that matters; leave it in place.
- **Arrivals are capped at `settings.max_advance_months`** (default 6) ahead,
  in `availability.Search`, and the calendar's `lastArrival` greys later ones.
  Manual bookings (`availability.Request.Owner`) skip it and the minimum stay,
  so the owner can take a one-night stay by phone. **The test suites book out
  to today+660**, so `testdb.Connect` and the e2e cleanup raise the local
  database's limit to 24 months; never point them at the live database.
  `testdb` gives it back when the last test still running finishes (a shared
  advisory lock, and the old value recorded in the `settings` table's comment
  so a killed run is restored by the next one). The e2e cleanup does not yet,
  so after `npx playwright test` set it back by hand if it matters.
- **Stays are capped at `settings.max_stay_nights`** (decision #27, 31 nights).
  Enforced in `availability.Search`, so `booking.Create` inherits it by re-running
  that query. The picker greys past it and says why.
  Manual bookings are capped at `availability.OwnerMaxStayNights` (365) instead,
  since the website sends a longer stay to the owner by phone.
- **Two different date conventions, deliberately.** `room_occupancy.during` is
  half-open `[check-in, check-out)`, so the checkout date is not a night and
  same-day turnovers do not collide. Rate seasons use **inclusive** `ends_on`,
  because that is what an owner means by "Jun 1 to Aug 31". Every date in the
  rates schema is a night. Mixing these up is the expensive mistake here.
- **Civil dates, not instants.** Use `internal/civil` for anything calendar-shaped;
  it resolves in America/New_York with embedded tzdata.
- **The database enforces the invariants**, not the handlers: the exclusion
  constraint, the accessibility honesty rule, the money reconciliation checks,
  hold expiry agreement. Add new invariants there too where possible.
- **Claiming a room goes through `occupancy.Create`**, never `q.CreateOccupancy`
  directly. It takes the per-room advisory lock that stops deadlocks and
  translates `23P01` into `ErrRoomTaken`. See the concurrency section in
  ARCHITECTURE.md for why this is not optional.
  **It deliberately does not retry a deadlock**, and putting one back would undo
  a fix rather than add a safeguard: the claims that matter run inside a
  transaction the deadlock has already aborted, so a retry there can only return
  `25P02` and hide the `40P01` that explains it. The advisory lock is what stops
  claims deadlocking; running the whole thing again belongs to the caller, and
  every caller can — the jobs runner, the guest's own request, the owner's
  button.

## Deploying

Everything lives in [`deploy/`](deploy/) and the runbook is
[`deploy/README.md`](deploy/README.md). `BEAL_HOST=… ./deploy/deploy.sh`.

- **The binary carries its own migrations** (`internal/db/migrations/embed.go`,
  `bealhouse migrate up`) as well as the SPA. `go tool goose` reads the same
  files, so there is one history — what embedding buys is that the code on the
  server and the schema applied to its database cannot come from different
  commits.
- **The deploy migrates with the new binary before installing it.** A failed
  migration then leaves the old one serving guests. The consequence is that the
  old binary runs against the new schema for a second or two, so migrations
  should be additive: add a column and backfill in one deploy, require it in the
  next.
- **A rollback restores the binary, not the database**, and the script says so
  when it happens.
- **`/api/health` answers 200 with `"db":"down"`** rather than failing, because
  the binary has to be diagnosable when Postgres is not. Anything checking it —
  the deploy, an uptime monitor — must read the field and not the status code.
- **The backup takes the database and `MEDIA_DIR` as one set**, under one
  timestamp. `pg_dump` does not contain the photographs, so the two are only a
  backup together. `restore.sh drill` restores a set into a scratch database and
  a temporary directory, checks every photo row against a real file, and throws
  both away; `restore.sh verify` runs that check against what is live. Run the
  drill — a backup nobody has restored is a hypothesis.
- **Caddy sets no security headers.** The binary sets CSP, HSTS and the rest,
  and the CSP in particular has to change in step with what the app loads.
- **`BEHIND_PROXY=true` is not optional behind Caddy** and must not be set
  without it. See the note in `deploy/Caddyfile`; both halves or neither.

CI is `.github/workflows/ci.yml`: gofmt, vet, a check that `internal/db/gen`
matches the SQL, and the full suite against a real Postgres on every push —
**under `-race`**, which is the one place it runs, since this machine has no C
compiler. The 100× concurrency suite is nightly, or `workflow_dispatch`.
The browser suite is a job of its own *(pass 7, P7-TESTS-4)*, beside the Go
one on a fresh database rather than after it on the one the Go suite has just
used; on a failure its traces and screenshots are the `playwright-results`
artifact. The Go suite runs with `-shuffle=on`: a failure prints the seed, and
`-shuffle=<seed>` replays that order.

## After editing SQL

```bash
go tool sqlc generate
```

Queries live in `internal/db/queries/`, migrations in `internal/db/migrations/`,
and generated Go lands in `internal/db/gen/` — never edit the generated files.
Range types are built and unpacked inside SQL so Go only ever passes plain dates.

New migration:

```bash
go tool goose -dir internal/db/migrations -s create some_name sql
```

## Testing

Tests hit a real Postgres and skip cleanly when one is not reachable — the
guarantees being tested are properties of Postgres, so there is nothing worth
faking. Tests that rewrite reference data run inside a rolled-back transaction
(`testdb.Tx`), so `go test ./...` never leaves the dev database altered.

Concurrency tests are the reason step 2 was built before any UI. They found a real
deadlock. If you touch `room_occupancy`, `occupancy.Create` or `booking.Create`,
re-run them hard (this is `make stress`; `console` is in it because blocking
every room is the one multi-room claim):

```bash
go test ./internal/occupancy/ ./internal/booking/ ./internal/console/ -count=100 -timeout 20m
```

**A server on the test database fails the suite** *(pass 7, P7-TESTS-2)*.
Its job runner works the same tables the packages commit rows to: it sweeps
their holds, takes the T-7 charge on their stays and claims the jobs they
queue, and what fails then is an assertion nowhere near the cause. So
`testdb.Connect` tags the tests' connections `bealhouse-test` and refuses to
start while any other session on the database has run one of sqlc's
statements (everything the binary sends is, nothing typed in psql is). A
`go run ./cmd/server` or the browser suite's server left up on the same
database is the usual one: stop it, or point `TEST_DATABASE_URL` at a
database of the tests' own.

**Two rules keep the packages from tripping over each other.** `go test ./...` runs
them in parallel against one shared database, so:

- A test that **commits** rows takes `testdb.Exclusive` first. Otherwise another
  package's `DELETE FROM room_occupancy` lands mid-race and turns a concurrency
  assertion into a coin flip.
- **...and so does a rolled-back test that runs a job runner.** `jobs` and `email`
  share one `jobs` table, and `jobs`' concurrency test commits rows into it. A
  runner under test will happily claim one of those, find no handler, and turn an
  assertion about what was sent into a coin flip. Both packages empty the queue
  inside their own transaction *and* take `Exclusive`. Count by `kind`, never
  `CountJobs`, for the same reason.
- **...and so does a rolled-back test that runs a statement over the whole
  database**: the sweeper (`booking.Sweep`) or the T-7 job
  (`payments.ChargeBalances`). A rollback hides the rows it writes, not the
  locks it takes: inside the test's transaction the sweep row-locks the
  payments chaos test's lapsed holds until the test ends, then the test claims
  a room under its advisory lock, and the two deadlock (pass 7, P7-TESTS-1; it
  surfaced as 40P01 in either package, once in five full parallel runs).
  `httpx`'s Stripe chaos suite and `booking`'s sweep test do this. `payments`'
  own rolled-back tests sweep and charge too and need not, because the only
  committed rows those statements can reach are that package's chaos test's,
  which never runs beside them.
  **Take `Exclusive` before the test's transaction begins**, never partway: a
  transaction that already holds a room's advisory lock and then waits for
  `Exclusive` hangs against a holder waiting for that room, on two connections
  Postgres cannot see as one cycle.
- Each package books in **its own stretch of calendar**. A committed booking inside
  another package's window silently breaks that package.

  | Package | Window |
  |---|---|
  | occupancy | fixed 2027 and 2028 dates |
  | availability — search tests | today+30 to +35 |
  | availability — calendar tests | today+120 to +150 |
  | booking | today+200 |
  | payments | today+300 |
  | httpx — webhook and manage tests | today+400 (Stripe chaos suite: +410 to +412) |
  | httpx — money invariants | today to +30, under `Exclusive`; the ones that commit skip if the room is booked |
  | console | today+500 to +712 |
  | **Playwright** (`web/e2e/`) | today+600, sixty days of it |

- **A package whose fixture claims more than one room per transaction takes
  `Exclusive` too**, and that one is about locks rather than rows.
  `occupancy.Create` takes a per-room advisory lock held to the end of the
  transaction, so two packages claiming rooms in different orders is an AB-BA
  deadlock — the suite failed about one full parallel run in four, in whichever
  package lost, reporting `25P02` ("current transaction is aborted") rather than
  a deadlock. `availability` and `console` are the two. **One thing in the
  application does this, and always in room-id order**: blocking every room
  (`console.BlockAll`, one transaction). Everything else claims exactly one
  room, which is what makes the advisory lock sufficient; a second multi-room
  claim has to take the same order or it can deadlock against that one.

  **The today+30 window is the soft spot.** The date picker opens on the current
  month, so clicking through the booking flow by hand lands a real hold right in
  it, and the availability search tests then fail with a room mysteriously
  missing. If those tests fail that way and pass in isolation, look for a stray
  `pending` booking before suspecting the code.

### What must always be true of dates and rooms — `internal/invariants/dates`

The rules about nights, prices, who can book what and when money falls due are
written down there as numbered invariants, and tested against a second, plain
account of the same rules: every short history of a room, every small calendar,
every day of five years, and everybody at once. Read the numbered lists at the
top of each file before changing one of those rules. A failure prints the steps
that led to it. It makes a database of its own beside the test one, so it needs
no window and no `testdb.Exclusive`; the clock is set by `testing/synctest`.
`web/unit/dates_invariants.test.ts` is the website's half.

```bash
go test ./internal/invariants/dates                    # about ten seconds
INVARIANTS_DEEP=1 go test ./internal/invariants/dates -timeout 6h -v
```

### Money against Stripe — four layers

- **`internal/httpx/stripe_chaos_test.go`**, in the ordinary run. Every money
  path, against an in-test Stripe account whose events are built from
  stripe-mock's fixtures for our API version (`testdata/stripe/`), delivered
  through the real webhook handler in every order, twice, and late. A new money
  path gets a script in `stripe_chaos_paths_test.go`; a new event the handler
  acts on gets emitted by the pocket account (`stripe_pocket_test.go`) and goes
  in `gateway.EventTypes`, which the deploy guide's list is held to. Every path
  also runs with the webhook dead, on `httpx.MissedEvents` alone.
- **`-tags stripemock`** (`internal/gateway/stripemock_test.go`, its own CI job):
  every request the real gateway sends, against stripe-mock pinned to the
  release whose spec matches `stripe.APIVersion`. Move that pin with the SDK.
- **`-tags stripelive`** (`internal/httpx/stripe_live_test.go`, never in CI):
  the same paths against Stripe's real test mode, run from a laptop with
  `scripts/stripe-test-mode.sh`; deploy/README.md has the steps. Test keys
  only, and a scratch database it builds itself.
- **The money invariants** (`internal/pricing/pricing_invariants_test.go` and
  `internal/httpx/money_*invariants_test.go`), in the ordinary run and, with
  `BEALHOUSE_INVARIANTS=<minutes>`, for as long as you like. The rules are
  numbered in `money_invariants_test.go`; the real entry points are driven
  through every short sequence of steps, long random ones, and several at once,
  against a reference that shares no code with them. A failure prints the
  shortest sequence that shows it. **A change to a rule about money changes the
  reference too** (`money_model_invariants_test.go`), written from the rule and
  not copied from the code. After any change to money, one long run.

### The browser suite — `web/e2e/`

```bash
cd web && npx playwright test
```

CI runs it in two halves, each with a database of its own: `slow*.spec.ts` (every
request gone wrong in turn) with `phones*.spec.ts` (every state of every screen
at four sizes), and everything else. A new spec file is in the second without
being named.

Playwright, over the real binary and the real database. It **repeats nothing the
Go suite can assert more cheaply** — what it covers is the joins nothing else
can see: that the five screens of the booking flow actually connect, that the
total a guest agreed to is the one the hold is written with, that the `<head>`
the Go server writes reaches the document a crawler fetches, and that the
console's gate is a sign-in rather than the SPA's index page.

- **It starts the server itself**, with `go run ./cmd/server` on `:8099` and
  `STRIPE_FAKE=true`. `go run` and not `bin/bealhouse`, for both reasons the
  environment notes above give: the built file has no extension and a Windows
  shell will not execute it, and a stale `bin/bealhouse.exe` beside it is a
  documented afternoon.
- **It reuses a server already on :8099** outside CI, which is convenient and is
  also a trap — a stray one left from something else means the whole suite runs
  against the wrong configuration and fails in ways that look like application
  bugs (no database, the wrong `SITE_URL` in every canonical). If most of it
  fails at once, check what is on that port before reading the diffs.
- **It books real rooms and clears up after itself**, in the today+600 window
  above. The cleanup runs as globalSetup *and* globalTeardown: a run killed
  partway leaves committed bookings that take rooms off sale for good, and the
  next run then finds nothing available.
- **A booking code is `BH-` and six characters** over an alphabet with no I, O,
  0 or 1 (`internal/booking/code.go`) — not six characters flat, which is what
  the first version of the journey test asserted.
- **`a11y.spec.ts` runs axe over every guest page and console screen**, at a
  phone's width and a laptop's, and fails on what axe rates serious or
  critical plus the three landmark rules listed in it; moderate and minor
  findings are left to judgement. It reaches the console without a passkey by
  writing a `user_sessions` row the way a sign-in does
  (`e2e/support/owner.ts`) and deletes it afterwards. The server runs with
  `BEHIND_PROXY=true` so each visitor can carry its own X-Forwarded-For: the
  sweep is several hundred reads, which the rate limiter would otherwise
  refuse halfway. The same file holds the keyboard and screen-reader checks
  axe cannot make (focus after a confirmation or a move, the floating
  calendar, the status after paying).

## Content is the owner's, not ours

Room descriptions, photos, amenities, and rate seasons are all managed through the
admin console. Do not invent content, and do not seed guesses.

**The seed is in two halves, and the split is the point.** `rooms.sql` is the
seven rooms as *facts* — occupancy, beds, views — and leaves every
description `PLACEHOLDER` so a leak onto the live site is unmistakable rather
than plausible. `content.sql` is *provisional copy transcribed from the inn's
current site*: every sentence in it is the owner's own, taken off a page they
wrote, and it fills amenities and clears the placeholders. Five of the seven
rooms are published there and only one carries a written description, so exactly
one room gets one and the other six are blank on purpose. `menu-mock.sql` is
neither — it is invented structure to exercise the editor, and it must not reach
production. `rates.sql` is the inn's real grid — a Standard season and a Fall
season per year, the owner's own numbers — and it is the one seed whose numbers
charge a card. **Tests never assert a seeded price as a constant**: which season
a relative test window lands in depends on the day the suite runs, so they read
the calendar entry or check the quote's own arithmetic instead.

`web/public/placeholders/*.svg` stands in for photos as a **UI fallback** rather
than seeded rows — a placeholder in the database is one somebody has to remember
to delete.

**The photographs are on the live site** as of 2026-09-09 — thirty of them,
five rooms and five pages, carried over by hand as `deploy/README.md` records
under *The photographs, once*. Flume Suite (renamed from "Flume" the same day,
slug unchanged) and Back Lavender have none anywhere, the old site included,
and show `web/public/placeholders/*.svg` until the owner's phone supplies some.

**What is still the owner's to write is tracked in [OWNER-SETUP.md](OWNER-SETUP.md)**,
screen by screen, with what is placeholder in the database today. Keep it true
when the seed or the console changes; it is the document somebody hands to the
owner, and a stale line in it is a job nobody does or one they do twice.

**Email copy** (`internal/email/templates/`) shipped blank on the same reasoning
and no longer does: the owner asked for a starting point rather than empty
files, so all ten (the T-8 warning withdrawn; the owner's refused-balance notice, the refund-sent letter and the owner's refund-failed notice added) carry real sentences. **They are written to be edited,
not to be shipped unread** — the owner's own words replace them from the console,
and the shipped file is what stands in until they do. Each keeps the branch that
carries its meaning (the confirmation says nothing about a balance on a stay paid
in full), every body is wrapped in `{{if .Data}}`, and every subject keeps literal
text *outside* that guard, because `Names()` renders every one against nil as a
smoke test and a subject that came out empty would send that way. The shared
layout is still not copy and still not editable.

**Every message has one shape** *(2026-12-16, UXEMAIL-3)*: a guest letter is
the greeting, what happened, the stay in a panel (the site's booking panel,
`#e9dccf` with a `#d3b9a8` edge, its rows Reference, Room, Arriving, Leaving,
Nights and money where the payload has them), what to do next, at most one
button (ink `#33201c` with paper text, the site's primary button) with its
address written under it, and "Warm regards, The Beal House". A notice to the
inn is a bold headline and the same panel, no greeting. Labels and small print
are the site's `#66504b`, never a Tailwind stone grey (those were under AA).
Dates are rows, not an arrow: "a → b (2 nights)" wrapped mid-date at phone
width. `shape_test.go` and `layout_test.go` hold all of this for every message
and branch, including that the shipped copy saved unchanged from the editor
sends the identical message. **The styles are repeated inline in each
template on purpose** — the owner edits one template as plain HTML, so nothing
shared can reach into it — and copy an owner saved before this keeps its older
look until it is reset or re-saved.

**And the copy is editable data, not just a file.** A row in `email_templates`
overrides the shipped template for one message; no row means the shipped one, so
resetting is a `DELETE` and a message added in a later release appears in the
editor with its own words already in it. `Renderer` reads the override **on every
send** — no cache, so a save applies to the next message rather than the next
deploy. Two things stay out of the editor: the **layout**, because one bad edit
there breaks every message rather than the one on screen, and the **payload**,
because what a template can say about a booking is fixed by the structs in
`email/data.go`. **Anything that saves copy must call `email.Parse` first** —
copy that will not compile fails at send time, which is after the guest's card
has been charged and with nothing in front of the owner to connect it to the
sentence they typed.

**The logo is the owner's and is now in the repo**, as one path in
`web/public/logo.svg` — three connected buildings, on a **211 × 58** grid, in
the menu's barn red (`#a8241e`). It was ink until the site was brought into step
with the printed menu, where the crest above the wordmark is this same outline
in this same red.

**It is a trace of the owner's artwork, not a drawing of it.** The outline was
walked on the source raster's pixel grid and fitted to straight lines; it
renders within 0.3% of the original's own pixels, and that difference is
anti-aliasing on the roof slopes. The numbers in it are measurements — **do not
tidy them by eye.** The version before it was drawn from a description and had
the proportions visibly wrong (316 × 108 against a true 211 × 58), which is
exactly the mistake re-tidying would reintroduce.

Three derivatives sit beside it and must be kept in step by hand if the shape
ever changes: `favicon.svg` is the same path reversed out of a solid tile,
square because the mark is nearly four times wider than tall and a browser tab
renders that at a height nothing can read; `logo-email.png` is it rasterised at
640 × 176, because mail clients do not render SVG and the layout asks for it at
160 wide; `pdf.mark` draws the same outline a fourth time from `markOutline`, in
fpdf primitives on the same grid, because a PDF wants vectors and not a raster
to keep in step.

**The favicon is the one that is reversed, and it stays that way.** At tab size
the mark is a few pixels of hairline and red-on-paper disappears, which is the
whole reason that file is not just `logo.svg`. So its tile takes the accent and
the mark takes the paper — the same two colours as everywhere else, the same way
round as the owner's artwork, which was white on black.

The source artwork is a small raster (225 px square, the mark 211 × 58 inside
it), so this trace inherits its quantisation — a few one-pixel jogs on the
chimney tops are the source's, not design intent. **If a vector original ever
turns up, it should replace this outright** rather than be reconciled with it.

The letterhead URL **must be absolute** — mail clients do not resolve relative
paths, Gmail strips `data:` URIs from `<img>`, and CID attachments hurt
deliverability. `EMAIL_LOGO_URL` therefore defaults to `SITE_URL` +
`/logo-email.png` rather than being set by hand, since the asset ships in the
bundle this same binary serves. Set it only to serve the file from elsewhere. No
`SITE_URL` means no origin to make it absolute with, and the templates fall back
to the inn's name in text.

**The marketing pages ship as structure with the owner's content in it.** Rooms,
restaurant, events, about and local area all read live data — the seven rooms,
the menu, what is on — plus an optional prose slot from `page_copy`. **A page
with nothing written renders no paragraph at all**, not a placeholder: the
restaurant says the menu is not up and to ring the inn, the events page shows
only its form. That is honest and looks deliberate, where an invented sentence
about the food would sit on the public internet until somebody remembered it.

**The inn is "The Beal House", with the article**, which is how it names itself.
One string, `innName` in `internal/httpx/meta.go` and `inn.name` in
`web/src/lib/contact.ts`.

**The site is set in the dinner menu's type and painted in its palette**
(`index.css`). Fraunces for the wordmark and every heading, Karla for
everything else, warm ink on warm paper with one barn red accent. The printed
menu is the inn's identity and a site in a different face is a different inn.

- **There are webfonts now, and there deliberately were not before.** The rule
  that stood here — Optima then Candara, already installed everywhere, zero
  bytes, no FOUT — is still the fallback stack and still what renders during
  `swap`. What is paid for the match is held down on every axis available:
  **self-hosted** in `web/src/fonts`, so `font-src 'self'` in the CSP is
  untouched and there is no third-party request on the critical path;
  **variable** files, so one download covers 300–600 rather than one per
  weight; `font-display: swap`; and `unicode-range`, so the latin-ext files
  only arrive on a page that has a character in them. A **first** visit pays
  ~99 KB. **Do not reach for Google's CDN** — it costs two CSP hosts and a
  render-blocking hop for nothing this does not already have.
  - **`src/fonts` and not `public/fonts`, and that is what makes "first visit"
    true.** Referenced relatively from `index.css`, Vite fingerprints them into
    `/assets`, which `serveSPA` already answers `immutable` for a year. In
    `public/` they would keep their own names and be served `no-cache` — and
    `no-cache` needs a validator to become a 304, which the embedded bundle
    cannot supply: `embed.FS` files have no modification time, so nothing sets
    `Last-Modified` and nothing sets an `ETag`. All ~99 KB would go out again on
    every cold load. It also means swapping a typeface renames the file by
    itself rather than by somebody remembering to.
- **`font-serif` is a real second family again**, not the alias to the sans it
  used to be. Headings take it through one scoped element rule in `index.css`
  rather than a `font-serif` added to forty elements that would then have to be
  kept in step.
- The `.tabular-nums` rule is not decoration: Karla's default figures are
  proportional, as Candara's are old-style and Georgia's were before it, and
  money in a column needs the lining set.

**The palette is the menu's, and it is applied by redefining the ramp rather
than by rewriting the utilities.** Tailwind v4 compiles `text-neutral-700` to
`var(--color-neutral-700)`, so `.site` — one class, on `Layout`'s root element —
redefines `neutral-50…950` and `white` to the menu's paper (#f7f1e8), rule,
muted and ink (#33201c), and everything underneath repaints. The dark end is
checked and not eyeballed, on both grounds: `neutral-500` is 5.9:1 on paper and 4.9:1 on the
sienna panels, which is where the small print lives (it was 4.2 there until 2026-12), and
`neutral-400` is a field's edge at 3:1 or better on either. Fields inside a sienna panel are
`bg-white` (paper) with a `neutral-400` border, so they read as fields.

  **The console is a separate chunk** (`web/src/adminConsole.ts`, loaded lazily from
  `main.tsx`, as are `/bookings/:code/pay` with Stripe's components and `/health`), so a
  guest's entry bundle carries none of it. A lazy chunk that fails to load reloads the page
  once, which is what a tab left open across a deploy needs; `/assets` answers a missing
  file with a 404 so that failure is clean.

  **`Layout` is the seam, and that is why the console is untouched.** The public
  pages render a `Layout`; the console imports `ErrorNote` and `Loading` from
  that file but never the shell, so it keeps the grey ramp *and the old humanist
  stack* from `:root` — the faces are scoped to `.site` exactly as the colours
  are, which is also why the console fetches no webfont at all. It is a tool,
  not the inn's front, and the inn's paper stock behind a table of bookings
  would be costume. Nothing public renders outside that element — there are no
  portals — so there is no second place to remember.

  **`--color-sienna` and `--color-sienna-line` are still a pair and still mean
  what they meant** — the fill on every panel the public site has (cards, forms,
  the menu's rules, the calendar) and the same hue carried past it to read as an
  edge. Only the values moved, onto the menu's second ground. A
  `border-neutral-200` on one of these is still the wrong line.

  **The barn red is one accent and stays one.** The mark, and the rule under the
  site header, which is the menu's masthead rule. Money stays ink: a price in
  red reads as a sale.

**The home page is one screenful and does not scroll**, on a desktop monitor and
on a phone alike (`Layout`'s `fills`). Header, the search under it, the
restaurant and events buttons above the footer, the footer on the bottom edge,
and the whole middle left clear because what is behind it is the house. That
constraint is the design rather than a style: a page that can scroll always has
room for one more paragraph, and this one has to decide what it is for. Anything
added to it comes out of the empty middle — it does not get a scrollbar.

- **The backdrop is a slideshow**: `page_photos` for slug `home` — the house —
  then the local area page's own photographs, cross-fading and looping. Only
  opacity animates, so it never shows a blank frame and never touches layout.
  Photographs join the DOM one slide ahead of being shown and then stay, because
  `loading="lazy"` does nothing for an image already in the viewport at opacity
  0 — mounting them all at once downloaded every one at full width while the
  first was still arriving. The first is `fetchpriority="high"` and the server
  preloads it from the head (`backdropPreload` in meta.go). One photograph starts no timer, and neither does a
  visitor who has asked for less motion. It becomes a `<video>` the moment
  `backdropVideo` in `Home.tsx` names one, with the first photograph as poster.
- **The calendar starts closed and floats**, never pushing the page (SearchForm's
  `overlay`). It hangs off the bottom of the field **at every size**, phone
  included. It used to become a sheet pinned to the bottom of the viewport below
  a `roomy` breakpoint, and that variant is gone: it put the panel somewhere
  different on a phone than on a monitor for no reason a guest could see, with
  the field it belongs to up the screen and the panel against the bottom edge.
  - **What the breakpoint was guarding is still real**, and is now guarded by
    measurement. The home page cannot scroll, so a panel taller than the space
    under the field has a bottom that no gesture can reach. `fit` in SearchForm
    gives it exactly the room between its own top edge and the viewport, and it
    scrolls inside that. **Not a `max-h-[calc(100dvh-…)]` class**: the constant
    such a class needs is how far down the field ends, and that moves with the
    header, with the fields going from stacked to side by side, and with the
    dates line wrapping once a range is chosen.
  - The trade is a **landscape phone**, where there are about 155px under the
    field and the calendar is a short scrolling panel. The sheet had more room
    there. Portrait, which is what a phone books in, gains the whole thing.
  - **Nothing between that panel and the viewport may carry a
    `backdrop-filter`**: a blurred ancestor becomes the containing block for
    absolutely positioned descendants as well as fixed ones, and the panel would
    pin itself to the card it is trying to escape.
- **Search with no dates opens the calendar** rather than sitting greyed out.

**Everything that used to be below the fold there is on `/about`**: the owner's
story, the address, the telephone, a map and the contact form. It is a page that
can be as long as it needs to be, and unlike the About page `/local-area`
replaced, it is never empty — the address and the map are facts about the inn
rather than copy somebody has to write.

**The privacy policy is the last section of `/policies`** ("Your details",
anchored `#privacy`), written from what the system keeps — the guest row, the
Stripe reference, the inquiry, the console's notes, the access log — and
naming the third parties this repository actually has: Stripe and the email
provider. **Every section of `/policies` is now editable in the console**
(2026-12, at the owner's request): the `policies` slot is the intro and
`policies-booking`, `-paying`, `-cancelling`, `-privacy` are the sections. Their
shipped wording is in `web/src/lib/policies.ts` and shows until a row is written;
emptying a section brings it back. Figures are `{tokens}` filled from
`/api/policies`, so edited wording still states what the code does. The cost:
once the owner saves the privacy section, a change to what is stored or who
receives it no longer reaches the page by commit, so tell them when one does. Deletion is a
person: a guest emails or rings, and the owner removes the rows. The console
can delete a guest's *note* but not the guest, so the section promises no
button. The confirm page and both forms link to the anchor.

**The tax line names its rate everywhere it appears** — "NH Meals & Rooms tax
(8.5%)" — and the rate comes from the quote, not a constant. `pricing.Quote`
carries `TaxRatePercent`, set by `Compute` and, for a stored booking, from the
snapshot in `tax_rate_snapshot`, so a guest reading their hold or the PDF after
a rate change still sees the rate they were charged at. The policies page reads
its copy of the rate from `/api/policies` for the same reason.

**The address and telephone are site chrome, not `page_copy`.** They are in the
footer of every page including the ones with no prose slot at all, and an empty
console field must not be able to take the telephone number off the site. They
live in two files — `meta.go` for the structured data and `web/src/lib/contact.ts`
for the pages — with no build step between them, so **change both**.

**The map is OpenStreetMap's iframe embed**, which is why `frame-src` in the CSP
names it. An iframe and no third-party JavaScript on the one public page that
also has a form on it, no API key, and one CSP entry rather than two.

**The `<head>` is written by the server, per route** (`internal/httpx/meta.go`, decision #3). The
SPA is one document for every address, so the fallback fills in that page's title, description,
canonical, Open Graph tags and JSON-LD before serving it.

- **Every `<title>` starts "Beal House · " and then names the page** (revised 2026-12 after the
  audit): "Beal House · Rooms", "Beal House · Flume Suite", "Beal House · Inn in Littleton, New
  Hampshire" on the home page. It was the constant "Beal House" on every page, which is what the
  owner asked the tab to say, and the tab still starts that way and truncates from the right.
  What the constant cost was the strongest on-page signal on seven room pages that shared one
  title, and WCAG 2.4.2 for a screen reader that could not tell pages apart. `headMeta.Tab` is
  the page's word; the SPA passes the same word as `Layout`'s `title` so the tab stays right as
  a visitor navigates without a reload. `tabTitle` in meta.go and `tabBrand` in
  `web/src/lib/contact.ts` are the two copies of the brand; **change both**. `headMeta.Title`
  still feeds `og:title` alone. **The home page has one `h1`**, visually hidden, naming the inn
  and the town — the wordmark is the visible name and the screen is the house's.

- **It reimplements no read model.** The rooms in the head come from `roomCards`, which is what
  `GET /api/rooms` answers with; the menu is `ops.PublicMenu`; the prose is `ops.PageFor`. A
  second query assembling them slightly differently is how the document a crawler indexes ends
  up quoting a price the page does not show.
- **Vite's static `<title>` is stripped from the shell**, not joined by a second one. A browser
  takes the first and a crawler may take either, which is the failure that looks fine on screen
  and puts "Beal House" on all seven room results.
- **A description is the owner's words or nothing.** Same rule as the pages: no copy written means
  no `<meta name="description">` at all, because an empty one tells a search engine the page has
  nothing to say. The home page's fallback is the one sentence this repository supplies and it
  says only what the footer already says.
- **Absolute URLs need `SITE_URL`**, exactly like the email letterhead. No origin means no
  canonical, no `og:url`, no `og:image` and no `sitemap.xml` — a `<loc>` is defined as absolute
  and a file full of relative ones is rejected whole.
- **This is the one place console text becomes markup.** Page copy is plain text with no markdown
  parser so that the console cannot put a `<script>` on the public site; `html/template` for the
  attributes and `json.Marshal`'s `<` escaping inside the `ld+json` blocks are the other
  half of that. Two different escapers — `TestTheOwnersWordsCannotEscapeTheDocument` asserts both.
- **The booking flow and the console are `noindex` with no canonical**, and `robots.txt`
  `Disallow`s them. A GET under `/book` or `/bookings` ends in a hold, so a crawler walking them
  takes real rooms off sale for the TTL — decision #29's problem arriving politely.
- **`robots.txt` and `sitemap.xml` are on the root router ahead of the SPA fallback**, for the
  reason `/media/*` is: answered by the fallback they would be a page of HTML with a 200, and a
  crawler parsing that as a rule set does something nobody predicted.
- **Nothing here may fail a request.** A query that errors costs the structured data and logs a
  warning; the visible page is what the visitor came for.

**The body is written by the server too** (`internal/httpx/prerender.go`), and it is the half
that matters to anything that is not Google.

- **Google renders the bundle; the crawlers behind the assistants do not.** GPTBot, ClaudeBot,
  PerplexityBot and the rest fetch HTML and read what arrives. Until this existed they got a
  head and `<div id="root"></div>`: no words, no prices, and **no links to any other page**,
  so the only route into the site was the sitemap.
- **It goes inside `<div id="root">`, and React clears it** on its first render. Deliberately
  not a `<noscript>`, which text-extraction pipelines strip along with `<script>` often
  enough to have made the whole thing a coin flip. The visible cost is that a visitor on a
  slow connection sees a plain version of the page first, which is a better First
  Contentful Paint than a blank screen and the reason the small `<style>` block is there.
- **It issues no query of its own and reimplements no read model.** Every page is filled from
  the rows `forPath` already fetched, in the same pass. `copyFor` now returns the prose once
  and is read twice, cut for the description and whole for the body. Three pages cost one
  extra single-row query each: settings on `/` and `/policies`, the attractions list on
  `/local-area`.
- **Every `NoIndex` route renders no body at all.** A body full of links under `/book` is an
  invitation to walk into a hold (decision #29).
- `html/template`, so the owner's console text is escaped into the body exactly as it is into
  the head. `TestTheOwnersWordsCannotEscapeTheServedBody` is the other half of
  `TestTheOwnersWordsCannotEscapeTheDocument`.

**The inn is one schema.org entity, named `{SITE_URL}/#inn`.** Before this each page described
the same house separately (a `LodgingBusiness` on the home page, a second one inside the About
page's `ContactPage`, a `Place` inside every event, seven `HotelRoom`s attached to nothing), which
a search engine may read as several businesses at one address. The full node lives on the home
page as a **`BedAndBreakfast`** (the narrower type, with `checkinTime`, `checkoutTime`,
`priceRange`, `numberOfRooms` and `petsAllowed: false`); everything else points at it by `@id`
through `innRef()`. Room pages also carry a `BreadcrumbList`.

**`robots.txt` welcomes crawlers outright**, with `Allow: /` in **one** `User-agent: *` group and
the console, the API and the booking flow disallowed. **One group, never one per crawler**: a
named group *replaces* the `*` group for that agent rather than adding to it, so a well-meant
`User-agent: GPTBot` + `Allow: /` would hand that one crawler the booking flow with the Disallow
lines silently not applying. The welcome agents are named in a comment instead.

- **The API reads the public pages make are `Allow`ed** (`publicReads` in `sitemap.go`):
  `/api/rooms`, `/calendar`, `/copy/`, `/menu`, `/events`, `/attractions`, `/policies`.
  Google renders the bundle and obeys robots.txt for its fetches, and React clears the served
  body on its first render, so with all of `/api` disallowed the page Google indexed was
  "Loading…". The longest rule wins, so those beat `Disallow: /api` and nothing else does. A
  page that starts fetching a new endpoint adds it there.
- **A request under any host but `SITE_URL`'s gets `X-Robots-Tag: noindex`** (`offsite.go`),
  which is what keeps `new.thebealhouse.com` out of the index once the site has moved. It
  compares names ignoring case, port and a trailing dot, marks nothing with no `SITE_URL` or no
  `Host`, and depends on Caddy passing the visitor's `Host` through — **never add `header_up
  Host`** to the proxy, or every page of the real site is noindexed.

**`/llms.txt` is the inn in plain text** (`internal/httpx/llms.go`): the rooms with what they
cost, the check-in and check-out times, the tax, the cancellation window, the menu, what is on,
what is nearby, and the contact details. Generated from the same read models as everything else,
so there is nothing in it to keep in step. The convention is not honoured by contract by anyone
and may never be; it costs one route and no maintenance, which is the whole argument for it.

**`sitemap.xml` carries `<lastmod>` and no `<priority>`.** Google has said for years that it
ignores priority and changefreq, and a number nobody reads is a number somebody maintains. The
dates are real (`rooms.updated_at` per room, `page_copy.updated_at` per page) and **absent**
rather than guessed for a page nobody has written, because a file that stamps everything with
"now" teaches a crawler to ignore the field.

**What is deliberately not here.** `FAQPage` on the policies page: Google restricted those rich
results to authoritative sites in 2023, so it would buy nothing a search engine shows, and the
answers a model wants are now in the served body and `/llms.txt` anyway. A second copy of the
policy sentences in Go, drifting from `Policies.tsx`, would buy nothing. `sameAs` links to the Google
Business Profile and the social accounts: nobody has supplied them, and they are the highest-value
thing still missing, tracked in `OWNER-SETUP.md`.

**Photographs upload from the console** (`internal/media`, decision #16). An
image arrives, is decoded, scaled so its longest side is at most 2400px,
re-encoded as JPEG and written to `MEDIA_DIR` under a name that is the SHA-256
of its own bytes. `/media/*` serves it.

- **Re-encoding is not polish.** A phone photograph is 4000px and several
  megabytes, and serving that to somebody on mountain mobile data fails the one
  job the page has. Decoding is also the *only* real check that a file is an
  image — its name and its content type are both the caller's to invent.
- **Content addressing buys three things**: the same photograph uploaded twice
  is one file, two uploads cannot collide, and the URL can be `immutable`
  because the bytes at a name can never change. The corollary is that
  **removing a photo from a room does not delete the file** — two rooms may
  point at the same bytes, and an orphan costs kilobytes where a wrong delete
  costs a photograph off somebody else's page.
- **`/media/*` is registered before the SPA fallback**, which is the whole point
  of it being on the root router. The fallback answers unknown GETs with
  index.html and a 200; for an `<img>` that is a broken picture with no error
  anywhere. A missing photograph 404s.
- **`media.Name` is the only way a stored path becomes a filename.** It refuses
  separators, dot-files and anything not under the prefix, so whatever ends up
  in the database cannot address a file outside the directory.
- **`MEDIA_DIR` is not in the binary and not in `pg_dump`.** On the VPS it
  belongs somewhere a deploy does not overwrite and the nightly backup does
  reach — a restore that brings back the paths and not the files is a site of
  broken images.
- **Alt text is required on every one** — the column is NOT NULL, the save
  refuses a blank, and the editor marks the box amber until it has one. A room
  with no photo falls back to `availability.PlaceholderPhoto(slug)`.

**An upload produces a ladder: 480/960/1600/2400, in JPEG and WebP.** The page
picks with `srcset`, through `web/src/components/Photo.tsx`.

- **The widths matter far more than the formats.** Measured: the 960px JPEG is
  76 KB against 955 KB at 2400px — twelve times — where WebP saves a further
  half at the same width. A card four hundred CSS pixels wide was downloading
  the full-size file, and no format recovers that.
- **The rung is in the filename** (`<hash>-w960.webp`), so which rungs exist is
  knowable from the stored path alone. That is what makes `media.Sources` a
  **pure function** — no directory listing, no column, no Store threaded through
  three packages — and why the srcset can never name a file that was not
  written. A 404 inside a srcset does not fall back; it is a broken image.
- **`src` is always a whole file, never a rung.** The canonical JPEG is the
  fallback and works in anything.
- **The hash is still of the canonical JPEG**, so dedup and `immutable` hold for
  it. The rungs are named *from* that hash, so they are only as immutable as the
  encoder settings: changing `jpegQuality`, `webpQuality` or the ladder means new
  canonical names, not new bytes at old ones. Changing `maxEdge` gets that for
  free; a quality change does not.
- A path stored before the ladder existed gets **no srcset at all** and renders
  the plain `<img src>`. Nothing to migrate.

**AVIF is deliberately not built.** It is feasible with no cgo — the same
WASM-backed family — and measured at −61% against JPEG at full size. It costs
5.3 MB of binary and ~1.7s per upload, and that second number is what decides
it: it would push the work into a background job, which then needs the API to
report which variants exist *yet* so a `<picture>` never points at a file not
written. JPEG plus WebP takes about half a second and needs none of that.

**The encoder is `gen2brain/webp`, chosen for one property:** libwebp compiled
to WebAssembly and translated from that to Go, so it builds with
`CGO_ENABLED=0` on a machine with no C compiler — this one. Do not swap it for
one that runs WebAssembly under wazero: the unit's `MemoryDenyWriteExecute=yes`
makes that panic on the first upload. The pure-Go alternatives encode lossless
VP8L only, which for a photograph is larger than the JPEG it replaces. It costs
about 5 MB on the binary.

## The booking flow, as built

Search → results → room page → confirm → hold → pay → confirmed. Everything up to
the hold has no Stripe in it at all and still works with no processor configured;
only the last two steps need one.

- **A booking and its hold are written in one transaction** by `booking.Create`.
  The hold is a `room_occupancy` row with an expiry, so the exclusion constraint
  guards a checkout in progress exactly the way it guards a confirmed stay.
- **The booking path re-runs the availability query rather than trusting the
  client.** Capacity, occupancy, rate coverage and min-stay are therefore
  re-checked by the same SQL that produced the search results — one rule set, not
  two that drift. A hand-crafted one-night payload is refused.
- That check is not what claims the room. A concurrent booker can pass it a moment
  later; the exclusion constraint still decides at the insert. `booking.IsUnavailable`
  covers both outcomes, which are different internally and identical to a guest.
- **`GET /api/calendar` is what the date picker greys from**: unbroken runs of
  sellable nights per room, each night carrying its minimum stay. Not free nights —
  with seven rooms their union contains stays no single room covers (decision #14).
  Asked for no `to`, it runs to the end of the last stay on sale.
- **Frontend dates are `YYYY-MM-DD` strings, never `Date` objects**, for the same
  reason the server uses `internal/civil`. See `web/src/lib/dates.ts`.
- **Browser storage goes through `web/src/lib/storage.ts`, never
  `localStorage` or `sessionStorage` directly.** A browser that refuses the site
  storage throws on any touch of it, a read included. What a booking cannot do
  without (the pay token, the hold's request id) is kept in memory as well;
  everything else there is a convenience. The one unguarded use, in the loader for the pay page's
  code, turned an emailed payment link into "This page did not load" for such a
  guest (P6-REST-2; e2e `…in a browser that refuses storage`).
- The API returns `[]` and never `null` for an empty list. A room with no photos
  crashed the results page once already; there is a test that fails if a null
  reaches the wire.
- **The hold sweep is a durable job now** (`booking.SweepJob`, registered on
  `internal/jobs` as `hold.sweep`). It reclaims lapsed holds so an abandoned
  checkout cannot take a room off sale forever. The step-3 ticker is gone.
- **The browser redirect does not confirm anything** — the webhook does. A guest
  who pays and closes the tab has still paid. The consequence is a real gap in
  which the money has moved and the booking still says pending, so the return
  page polls `GET /api/bookings/{code}` and, after 30s, says plainly that the
  payment went through and the booking is catching up. That message is not an
  error and must not read like one.

## The HTTP surface

- **`POST /api/bookings` is rate limited harder than everything else, and that
  is about revenue rather than load.** It needs no account and no payment, and
  every call takes a real room off sale for `hold_ttl_minutes`. With seven rooms
  and no limit, a loop holds the whole inn indefinitely and the owner watches an
  empty house show as fully booked. Reads share a much looser bucket,
  and the console has one of its own, looser still, so the owner and the guests on
  the inn's Wi-Fi do not spend each other's.
- **The limiter's key must not be client-chosen.** chi's `middleware.RealIP` was
  removed: it reads the *first* `X-Forwarded-For` entry, which is whatever the
  caller sent, because Caddy appends rather than replaces. `clientIP` reads the
  **last** hop and only when `BEHIND_PROXY=true`; without it the header is
  ignored entirely. Wrongly on, anyone invents an address and walks around the
  limit — so it is off by default.
  **The key folds IPv6 onto its /64** (`limiterKey`). Every IPv6 allocation is
  at least a /64, so keyed on the full address a caller has 2^64 fresh buckets
  to walk through and the booking limit is worth nothing on a network with an
  AAAA record. `clientIP` still returns the real address for logs; only the
  bucket key is folded.
- **Per-process, not per-cluster.** One binary on one VPS (decision #2) makes
  that fine. A second box makes the limit per-box, which is a reason to move it
  to Caddy or Postgres, not a reason to have skipped it.
- **`POST /api/inquiries` has its own small bucket and an 8 KB body**, not the
  console's 512 KB `decodeBody`. Every row lands in the owner's list and pushes
  a notification to their phone. The two forms carry a **honeypot** field
  (`website`, `web/src/components/Honeypot.tsx`): a value in it means the
  message is discarded and the sender still told thank you, because a refusal
  is a signal to route around. No CAPTCHA, on purpose — it would cost every
  visitor a puzzle and the site a third-party script.
- **Error strings must not carry a guest's address.** Anything at Error level
  is forwarded to Sentry once a DSN is set, and Sentry is not a party the
  privacy section names. The job row already holds the envelope beside the
  error; `TestResendReturnsAnErrorCarryingTheProvidersReason` asserts the
  recipient is *not* in it.
- **The SPA fallback answers GET and HEAD only.** A POST to an unrouted path is
  somebody expecting an endpoint, and answering it with index.html and a 200 is
  worse than answering nothing — see the webhook note below.
- **The CSP already allows Stripe**: every source its security guide lists for
  Stripe.js and for Link (`TestThePolicyAllowsWhatTheCardFormAndThePagesLoad`),
  because the Payment Element will not load otherwise, and
  `www.openstreetmap.org` in `frame-src` for the About page's map. It has no
  `unsafe-inline` for scripts and the Vite build needs none; keep it that way.
  HSTS is asserted only on a request that actually arrived over TLS.
  - **Stripe.js is imported from `@stripe/stripe-js/pure`, in its one loader
    (`web/src/lib/stripe.ts`), and that is not a style choice.** The plain import fetches js.stripe.com as
    a side effect of the import itself — its own README says so — and the
    bundle had no route splitting then, so it ran on the home page, the rooms
    and the restaurant, bringing Stripe's fraud beacon and an `m.stripe.com`
    third-party cookie to every visitor. It was doing that while the inn had no
    Stripe account at all. Lighthouse on the home page is what found it; the
    fix took Best Practices from 77 to 100. `Pay.tsx` and the console are lazy
    chunks now, but **one plain import in anything the entry bundle reaches
    puts it back on every page**, which is why the loader still uses `/pure`,
    why only `Pay.tsx` and the console's `Collect.tsx` import it, and why the
    type comes from a separate `import type` (erased at compile time, so it
    carries no side effect). Both card forms take Stripe.js from that loader
    rather than keeping a copy each: Collect's copy had missed the SWEEPWEB-2
    fix and cached a failed load (P7-CODE-3).
  - Loading Stripe.js everywhere is Stripe's own recommendation — browsing
    signal improves their fraud detection — so this trades a little of that for
    keeping a third party off pages that take no payment, which is the same
    reasoning the webfonts are self-hosted under. `loadStripe.setLoadParameters({
    advancedFraudSignals: false })` gives up the rest of it and moves fraud
    liability; that one is the owner's call, not a default to take quietly.

## Step 4: payments

**Built and tested, and almost none of it needed an account:**

- `internal/payments` is the whole state machine, and it **still knows nothing
  about Stripe** — it takes amounts and opaque object ids. That is what lets the
  hard cases be tested against real Postgres with no key and no network.
  `RecordCharge`, `RecordFailure`, `RecordRefund`, `Open`, `Seen`, the T-7
  scan, and the two balance jobs.
- **`internal/gateway` is where everything Stripe-shaped lives.** It implements
  `payments.Gateway`, an interface of exactly three operations: open a payment,
  charge a saved card off-session, send money back. `payments` defines the
  interface and never imports the SDK. Three implementations — `Stripe`, `Fake`,
  and `Disabled`, which is the default and fails every call.
- `POST /api/bookings/{code}/payment-intent` and the signature-verified
  `POST /webhooks/stripe`, on the **root** router.
- `balance.charge` (T-7, at **12pm America/New_York**: `payments.ChargeDay`
  only treats today's charge date as due from noon, and the job runs every
  fifteen minutes so it lands just after), plus `rates.rebuild`. The T-8
  "charged tomorrow" email was withdrawn in 2026-12 at the owner's request; the
  confirmation email, the held page and the policies state the date and time
  instead. `bookings.balance_warned_at` is left in place, unused.
- `internal/email` renders the ten messages and queues them as `email.send` jobs.
  **Never send inline** — the queue is the outbox, and its retry is why a Resend
  outage delays a confirmation instead of failing the booking that earned it.
  `Resend` implements `Sender` over plain `net/http` — one endpoint, one JSON
  body — and is selected the moment `RESEND_API_KEY` and `EMAIL_FROM` are both
  set — which it is on the live box, where the domain's DKIM and sending
  records are in place. Half a
  configuration logs an error and is treated as none: the binary still starts,
  because the reason mail is queued at all is that email must never stop the inn
  taking bookings. **"None" means `LogSender` only in dev**; any other `ENV`
  gets `HeldSender`, which fails each send so the message stays queued until
  the key is back, rather than being logged, counted as sent and deleted.
- The Payment Element, and the return-polling page behind it.

**`gateway.Stripe` has been through the whole verification matrix against a
sandbox** — test cards, a decline, 3-D Secure, duplicate and out-of-order
webhook delivery through `stripe listen`, and **Test Clocks** through T-8 and
T-7 — on 2026-09-09. The live box runs on sandbox keys today. Going live is a
configuration change and not a code one: swap `STRIPE_SECRET_KEY`,
`STRIPE_WEBHOOK_SECRET` and `STRIPE_PUBLISHABLE_KEY` for the live set, register
the webhook endpoint on the final domain, and run one success and one decline
against it.

**`STRIPE_FAKE=true` is for a machine with no keys.** It substitutes a processor
that mints ids and takes no money, and the pay page offers a stand-in button
instead of a card form.
Everything past that button is real: `POST /api/dev/pay/{code}` builds a properly
signed delivery and sends it through the same webhook handler, signature
verification and state machine a live payment would use. It refuses to exist
unless **no** Stripe variable is set at all and `ENV=dev` — the "no variables"
half is doing the work, because ENV defaults to `dev` and a half-configured
deploy is a mistake to stop on rather than a licence to fake the missing half.

**A webhook signature needs no account to test.** It is an HMAC over the raw body
with a shared secret, so tests hold both ends (`webhook.GenerateTestSignedPayload`).
Read the raw body **before anything else touches it** — a decode-and-re-encode
anywhere upstream makes every genuine delivery fail to verify.

**Verify and decode in two steps**, with `webhook.ValidatePayload` rather than
`ConstructEvent`. ConstructEvent folds a bad signature and an unexpected payload
into one error, and the first is a 401 while the second is not. It also rejects
an API-version mismatch outright, which would fail every delivery until somebody
noticed a dashboard setting; `ParseWebhook` logs that and carries on, because it
reads five long-stable fields off a PaymentIntent and a launch day where no
payment is recorded is the worse outcome. **That is the one judgement call here
worth revisiting** if the fields it reads ever stop being stable.

**Do not gate that call on `payments.Seen`.** `Seen` commits on its own
connection, so marking the event handled out there and doing the work in
`RecordCharge`'s transaction lets the two come apart: the work fails, Stripe
redelivers, `Seen` says "already handled", and a payment that was never recorded
is skipped forever. `RecordCharge` takes the event id and writes it inside its
own transaction for exactly this reason. `Seen` is for event types that write no
payment row.

**The PaymentIntent's amount is derived server-side** from the booking's own
`deposit_cents`/`total_cents`, never read from the request body — otherwise a
guest names their own price. `payments.Open` does it and the endpoint accepts no
body at all. `RecordCharge` will not confirm a stay whose gross collected falls
short of what was due at booking (`Underpaid`), but that is a backstop, not the
control.

**Mail is queued inside the transaction that earns it**, always — the
confirmation and owner copy in `RecordCharge`, the receipt on a balance landing,
the failure notice beside `MarkBalanceChargeFailed`. The queue is a table, so the message and the fact commit together
and a crash between them cannot lose either. `RecordCharge` confirms
unconditionally but only mails when the status it read at the *start* of the
transaction was not already confirmed; without that, the T-7 charge sends every
guest a second "you're booked" a week before arrival.

**The cancellation email belongs to the cancellation, not to the transfer.**
Queued by whichever transaction cancelled the stay — `refundDue` for a resold
room, `Cancel` for a guest who changed their mind — and *not* by `RecordRefund`,
which runs once per intent being refunded and used to tell a deposit-plus-balance
guest twice, each message naming part of the money. It also has to go out when
the refund is zero: a late cancellation still happened and the guest is owed the
confirmation.

**Email payloads carry money and dates already formatted** (`email.Money`,
`email.Day`). Data crosses the jobs table as JSON and comes back as
`map[string]any`, which would turn integer cents into a float64. Payload JSON
tags match the field names so `{{.Data.Code}}` reads the same either side of the
queue.

**A declined card is not a job failure.** `payments.Declined` from the gateway is
an outcome — flag the booking, mail the guest, leave the stay confirmed. Any
other error is returned so the runner retries, because the money may have moved
and this server does not know. Getting these the wrong way round either mails a
guest hourly or tells them their card failed after it was charged.

**Only a refusal of the T-7 charge flags the stay**, and the booking says which
that is: `Outstanding` opens no other balance payment on a stay whose scheduled
charge nobody has refused, so a balance that fails there is that charge, whoever
reports it. The job and the webhook race over a refused card and the first one
flags; a bank debit is refused days later (`payment_intent.payment_failed`, or
`.canceled`), and only the webhook will say so. A guest mistyping a card on a pay
link gets a ledger row and nothing else. **A refused balance is collectable**: `payments.Outstanding`
treats a confirmed stay with `balance_charge_failed_at` set as payable for what
is left, so the console's "Take a card now" and "Email them a link" both work
(the link is also the only way a guest whose bank wants 3-D Secure can pay), and
the flag clears itself when the stay is paid in full. A stay whose charge is
still to come stays unpayable, or the job charges a card for money already paid.

Rules that hold whatever gets built on top:

- The `bookings` money columns are **snapshots, not a ledger**: `deposit_cents` and
  `balance_due_cents` describe how the quote splits and never change again. Two
  CHECK constraints depend on that staying true, so record payments rather than
  rewriting the split.
- **`amount_paid_cents` is the gross and only ever grows.** A refund is a row in
  `payments`, never a subtraction (decision #25) — `pricing.Refund` derives from
  what was collected, so reducing it makes a second cancellation compute a smaller
  refund off an already-reduced figure.
- **Idempotency is the unique index on `payments (stripe_id, status)`**, not a
  flag read earlier in the handler. Stripe delivers at least once and redelivers
  on any non-2xx. `stripe_events` covers the event types that write no payment
  row.
  **The `status` half of that key is not decoration.** A declined card is retried
  on the *same* PaymentIntent, so one id legitimately carries one failed row and
  one succeeded row. While the index was on `stripe_id` alone the success
  collided with the failure, `RecordCharge` read the empty insert as "already
  applied", and the guest was charged for a booking that stayed pending until the
  sweeper resold the room. `TestDeclinedCardRetriedOnTheSameIntentStillConfirms`
  is the regression; leave it in place.
- **A late payment is a real case, not an edge case** (decision #24). If the hold
  has lapsed, `payments` re-claims the room through `occupancy.Create` and lets the
  exclusion constraint decide; a lost race means cancel and refund in full. The
  re-claim runs inside a **savepoint**, because losing it raises `23P01`, which
  would otherwise poison the transaction and take the payment record down with it.
- **The refund on that path is a queued job, not a value returned to the caller**
  (`payment.refund`, queued inside the transaction that cancelled the booking).
  `RecordCharge` is idempotent, so a caller that failed to issue the refund would
  get `AlreadyApplied` on the redelivery and the money would never go back — a
  guest charged for a room somebody else is standing in, with nothing anywhere
  left to notice it. The job refunds each collected payment against the intent
  that took it, so a deposit-plus-balance stay produces two refunds rather than
  one Stripe would reject.
- **`QueueRefund` takes an amount and refuses zero; `queueFullRefund` sends back
  everything.** The second is decision #24's penalty-free path: its job works the
  figure out from the ledger when it runs and so stays right if another payment
  landed in between. A guest's own
  cancellation cannot: what the inn keeps depends on which side of T-7 they
  cancelled, so that amount is settled in the transaction that cancelled the stay
  and carried. A partial refund is spread over the intents **in ledger order**,
  filling each before moving on. That is worked out once and kept on the job
  (*Every refund is its own request*, below), because a retry that divided it
  differently would ask Stripe for amounts it had not seen and every one would be
  a fresh refund. Parts already in the ledger are not sent again, which is the
  guard that still holds after Stripe's own idempotency keys age out at
  twenty-four hours.
- **A refund that comes back is taken off the money returned.** Stripe can
  accept a refund and fail it days later (a closed card); the money returns to
  the inn's balance, not the guest. `refund.failed` marks that ledger row
  `failed` (`payments.RecordRefundFailure`), which puts the amount back into
  what the console can refund, and pushes "Refund failed" to the handsets —
  the guest was told it was on its way, so this needs a person. A refund
  Stripe answers as already failed is an error in `gateway.Stripe.Refund`, not
  a row. The webhook endpoint has to be subscribed to every type in
  `gateway.EventTypes`; a refund made in Stripe's dashboard arrives the same way
  and goes on the ledger.
- **The sweeper leaves mid-payment bookings alone** for
  `settings.payment_grace_minutes`. That protects the booking's bookkeeping only —
  the hold is still reclaimed on its own TTL, so the room always goes back on sale.
- `balance_charge_at` being NULL is the short-notice flag (decision #7), not a
  missing value: those stays are charged in full at booking and have no T-7 job.
- Promotion from hold to booking belongs to the `payment_intent.succeeded`
  **webhook**, not the browser redirect (decision, step 6 of the booking flow).
- **Job scheduling uses the database's clock.** `run_at` defaults to `now()` in SQL
  rather than being stamped in Go; the claim compares against `now()`, and inside a
  transaction that is the transaction's start time, so a Go-stamped "run now" job is
  never due.
- **A panicking job handler costs its job a retry, not the process.** The runner
  is a goroutine, so an unrecovered panic anywhere in a handler takes the binary
  down and the booking API with it. `jobs.run` recovers, records the panic and
  its stack in `last_error`, and backs the job off like any other failure.
- **The departure-morning note matches its day exactly** (`booking.SendCheckoutEmails`,
registered as `checkout.remind`). It runs every fifteen minutes rather than hourly,
because the message is meant to be in the inbox when the guest wakes up on the day
they leave, and an hourly job phased by the last restart can be an hour into it.
It deliberately does **not** catch up the way the balance charge does: a "you are leaving today" that arrives after the guest got home does
not. `checkout_email_sent_at` is set **in the transaction that queues the email**,
or the same guest hears from the inn ninety-six times that morning.


## Notifications to the owner's phone — `internal/push`

**Beside the email, never instead of it.** A booking or an inquiry reaches the
handset while the console is shut. Web Push with a VAPID pair, a service worker
in `web/public/sw.js`, and `push_subscriptions` (migration 00023).

- **Shaped exactly like `internal/email`, on purpose:** a durable job
  (`push.send`) on `internal/jobs`, a `Sender` with a real implementation and a
  logging one, and **nothing sent inline**. `push.Queue` takes a `*db.Queries`,
  so the notification commits with the booking that caused it.
- **A subscription can die, and that is the one piece of state this package
  owns.** A push service answering 404 or 410 means the browser is gone for
  good, so `ErrGone` is its own error and the handler **deletes the row** rather
  than retrying it forever while everything queues up behind it. Every other
  status is a retry, in a job of that browser's own, given up after twelve hours.
- **One job fans out to every browser**, and a browser that cannot be reached
  gets one of its own. Only that one is retried: a handset that already had the
  notification must not have it again, as though it were another booking.
- **A notification is a nudge, not a payload.** Title, body, a path to tap
  through to, and a `Tag` that collapses supersessions — distinct per booking
  code rather than per kind, because two bookings are two things to see.
  Anything richer would be a second read model to keep in step with the console
  that is one tap away. **It names no guest** *(2026-12)*: it is read off the
  lock screen by whoever is near the phone, so it gives the dates and the
  money, or that somebody wrote in, and the console it opens gives the name.
- **`bealhouse vapid` mints the pair, and both halves are required together.**
  Half a pair is an error in the log and treated as none. Generating a new pair
  **turns every phone off** — each has to subscribe again — which is why the keys
  are deployment configuration and not a setting.

## Step 6: admin auth

**Passkeys, and there is no password column anywhere** (decision #15, revised — it
used to say password plus TOTP). `internal/admin` holds it; `users`,
`user_passkeys`, `user_sessions`, `user_enrollments` and `webauthn_ceremonies`
hold the state. One shared owner account, one credential per phone.

**`bealhouse enroll` is the bootstrap and the only way in when no phone is
enrolled.** It proves shell access to the server, which is the strongest thing
available that is not a password. Every enrollment after the first can be minted
from an already-signed-in console. A console with no passkeys and nobody able to
reach the box stays shut — that is the correct failure, not a bug to work around.

**The token is printed, never logged**, and travels in the URL **fragment**: a
fragment is not sent to the server, not written to an access log, and not
forwarded in a Referer.

Four properties, each because the alternative has a specific hole:

- **Sessions are rows, stored as SHA-256 of the cookie value.** Rolling 30 days
  from last use (`SessionLifetime`), so a phone in use stays signed in and a
  lost one dies on its own, **and capped at 90 days from sign-in
  (`SessionCeiling`) however much it is used**, so a cookie copied off a phone
  cannot be kept alive forever *(SEC-7, decision #15 revised 2026-12; was a
  year and a year)*. Both are applied in `TouchSession`'s one `LEAST(...)`,
  **and checked again in `GetLiveSession`**, so a row written under an older,
  longer policy answers to the current one. The cookie is rolled with the row
  (`requireAdmin` rewrites it when `Identity.Renewed`); a cookie whose MaxAge
  was fixed at sign-in would make the idle window a fixed lifetime. Signing in
  again revokes the session the replaced cookie held. A stateless token could
  not be revoked; that is the whole reason this is a table.
- **An invitation is single use** — `UPDATE ... RETURNING`, so concurrent racers
  produce exactly one winner. Claimed at the *start* of the ceremony and released
  if it fails, so a mis-tapped Face ID does not burn it.
- **A challenge is consumed once** — `DELETE ... RETURNING`. One that can be
  answered twice is a signature that can be replayed.
- **Every refusal is `ErrDenied`.** Expired, spent, forged and never-existed
  answer identically, or the endpoint tells whoever is trying which guesses were
  close.

**Revoke sessions *before* deleting the passkey.** `user_sessions.passkey_id` is
`ON DELETE SET NULL`, so deleting first blanks the column and the revocation
matches nothing — the lost handset then stays signed in for the rest of its window.
`TestRevokingAPasskeySignsThatPhoneOut` caught exactly this; leave it in place.

**Cookies are `HttpOnly`, `SameSite=Strict`, `Path=/api/admin`,** and `Secure`
whenever the request arrived over TLS — from the request, not hardcoded, or
nobody can sign in on a laptop. Writes also require a JSON content type and
reject a cross-site `Sec-Fetch-Site`; an HTML form can do neither, and it is the
one cross-origin shape that needs no preflight.

**No SITE_URL outside dev means no console.** A WebAuthn assertion is verified
against an origin, and a server that guessed one would accept assertions minted
somewhere else. The routes stay registered and answer 503, so the owner gets a
sentence rather than the SPA's index.html.

**A passkey id crosses the wire as base64url, unpadded** — `admin.credentialID`,
never a raw `[]byte` field. `encoding/json` writes a `[]byte` as *standard*
base64: padded, and containing `+` and `/`. `DELETE /api/admin/passkeys/{id}`
decodes base64url, and a `/` in the value splits the path, so the request 404s
before any handler sees it. While that mismatch stood, the console listed
passkeys with ids that could revoke nothing.
`TestAPasskeyIsRevokedByTheIdTheListGaveOut` asserts the **round trip** — list,
then delete that exact string — because a literal on each side is what let the
two encodings drift apart in the first place.

**Enrollment refuses with its own sentence** (`deniedEnrollment`), not
`forbiddenAdmin`'s "not signed in", which is true of everybody on that page and
says nothing about the link in their hand. It is still one message for expired,
spent, forged and never-existed alike: the wording changes, not what it
distinguishes.

### The console's front end

`web/src/routes/admin/` — the gate and frame in `Console.tsx`, the enrollment
page, and the account screen. `web/src/lib/admin.ts` is its API and
`web/src/lib/webauthn.ts` the browser half of a ceremony.

- **No WebAuthn library.** `PublicKeyCredential.parseCreationOptionsFromJSON()`,
  `parseRequestOptionsFromJSON()` and `credential.toJSON()` are the platform's
  own, and they produce exactly the encoding go-webauthn already writes and
  reads. A second base64url implementation in the bundle would be a thing to
  keep in step with the first for no gain. A browser without them is told so;
  it is not offered a button that fails.
- **Both halves of a ceremony run inside the click.** Browsers require a user
  gesture, so anything begun on mount is refused before a prompt is ever shown.
- **The enrollment token comes out of the address bar as soon as it is read**,
  and is captured in an effect rather than only at mount. A fragment arriving on
  a page already open is a *same-document* navigation: nothing re-mounts, so a
  mount-time read misses it and the clearing step then destroys an invitation
  the owner had just pasted in.
- **The account screen shows two lists, not one** — phones that *can* sign in
  and phones that *are* signed in. They come apart in the case that matters: a
  lost handset is a session to end and a key to strike off, and the owner needs
  to see both to be sure they have done both.
- **A 401 from any console action re-checks the session rather than showing an
  error.** It is not a failure to report; it is a sign-in to ask for. A
  screen's own load goes through `useConsoleAsync` (in `Console.tsx`) for the
  same reason, and an action's failure through `report` in `ui.tsx`
  *(P7-WEB-1)*.
- **Asking again after a save is not loading** *(2026-12-17, P7-WEB-2)*.
  `useAsync` (`web/src/lib/useAsync.ts`, the guest pages' and the console's
  one loader) has `reload()`, which keeps what is on screen until the answer
  replaces it and keeps it if the answer is a failure; new deps are a
  different question, and the old answer goes in the same render. A screen
  draws `<Loading>` only for `loading && !data`. `{ keep: true }` is for a
  list narrowed as somebody types (the bookings search) and nowhere else.

### What the console does — `internal/console`

**Everything the owner does once signed in lives in one package, and it
reimplements no rule.** Claiming a room is `occupancy.Create`, pricing a stay is
`availability.Search`, refunding is `payments.Cancel` / `QueueRefund`,
regenerating the calendar is the SQL function, and saving email copy is
`email.Parse`. What the package adds is the read models — one query per screen,
in `internal/db/queries/console.sql` — and the transactions holding a multi-row
save together. `internal/httpx/console.go` above it only decodes and encodes.

The console is where the invariants can be walked around *by accident*, because
there is a person on the other end who is allowed to do things a guest cannot.
"Allowed to" is not "unconstrained":

- **A manual booking is `booking.Create` with `Manual` set**, not a second write
  path. Same availability re-check, same pricing, same claim through the
  exclusion constraint — an owner taking a booking by phone must not be able to
  double-book a room a guest on the website could not. The flag changes four
  things: confirmed rather than pending, an occupancy row of kind
  `booking` rather than an expiring `hold`, `balance_charge_at` left NULL
  because there is no saved card for a T-7 job to charge, and the website's
  limits on dates (minimum and longest stay, how far ahead) replaced by the
  owner's own, `availability.Request.Owner`.
- **A manual booking sends the same mail a website booking does.** The
  confirmation and the owner's copy are queued by `payments.QueueConfirmation` —
  the *same* payload builder the payment path uses, not a second construction of
  it, because two guests with the same booking must not be able to read different
  accounts of what they owe. The departure-morning note follows on its own, since
  that scan matches confirmed stays by checkout date and this is one. The two
  balance messages do not and must not: they announce and then take money from a
  saved card, and there is none.
- **There are three ways a phone booking gets paid for**, chosen on the form and
  changing nothing about the stay itself: settled offline, an emailed link
  (`payment_request`, the eighth template), or a card keyed in on the spot.
  Offline is the default, so an owner who does not read that section has not
  silently invoiced anybody.
  **`payments.Open` therefore accepts a confirmed booking** — but only one with
  `balance_charge_at` NULL and money outstanding, which is exactly this case. A
  confirmed booking that *does* have a charge date is a website booking whose
  card is on file and whose balance the T-7 job will take; letting a page collect
  it early is how a guest pays twice. `RequestPayment` refuses that booking for
  the same reason.
  Money landing on an already-confirmed stay is labelled `KindBalance`, so
  `RecordCharge` sends a receipt rather than a second "you're booked" — without
  it a guest paying an emailed link would be charged and told nothing at all.
- **Keying in a card is `payments.OpenKeyedIn`, and no card number touches this
  server.** The console mounts Stripe's own Payment Element against a client
  secret and the digits go from that iframe to Stripe, exactly as on the guest's
  pay page. **There is no endpoint here that accepts a card number and there must
  never be** — that is the whole of PCI SAQ-A for this inn.
  The intent carries `MOTO`, which is not a convenience flag: a guest on the
  telephone cannot answer a 3-D Secure challenge, because the challenge goes to
  *them*. Declaring the payment as mail-order/telephone-order exempts it, and
  moves fraud liability to the inn — the honest trade for taking a card nobody
  has seen, and what a telephone booking has always meant. It also has its own
  Stripe idempotency key, or an owner reaching for the card after emailing a link
  is handed the browser's intent, wallets and all, and watches it decline.

  **`BalanceDue` and `BalanceChargeOn` are set by two separate conditions** for
  exactly this reason. They came apart when the console started taking phone
  bookings — money outstanding, no date it will be collected on — and tying both
  to `balance_charge_at` sends that guest a confirmation shaped like *paid in
  full*, which is the one thing it must not say. Nothing changed for the website
  path: a deposit still leaves both set, a short-notice stay still leaves neither.
- **`booking.Request.AfterCreate` is what queues it**, inside the transaction
  that wrote the booking and *after* the room is claimed. A hook rather than
  `booking` doing the mailing itself, because the payload is built in `payments`
  and `booking` cannot import it — `payments` already imports `booking`. The
  console imports both and is where the two are joined.
  `TestARefusedManualBookingQueuesNoMail` is the property that matters: a booking
  that loses the race for its room must not have told anybody it happened.
- **Blocking goes through `occupancy.Create`** for the same reason, so an owner
  blocking nights a guest is halfway through paying for is refused rather than
  overriding them. **Unblocking filters on `kind = 'block'` in the SQL**, not in
  Go: an id naming a booking's occupancy row must match nothing, or a paid stay's
  room goes back on sale with the guest still arriving.
  `TestUnblockingWillNotReleaseABooking` is that property.
- **The rate preview applies the edit, takes the diff, and rolls back.** That is
  what makes the number the real season-resolution rule rather than an estimate
  from a second copy of it — nothing else could account for a lower-priority
  season underneath the one being edited. `rate_calendar_changes()` and
  `generated_rate_calendar()` in migration 00015 are that resolution lifted out
  of `rebuild_rate_calendar`, which now calls it, so there is one copy and not
  two. **If the preview ever commits, an owner asking "what would this do" has
  already done it** — `TestPreviewingASeasonLeavesTheCalendarAlone` guards it.
- **A manual refund refuses zero.** An owner leaving the amount box empty means
  *nothing*. A `payment.refund` job with no amount on it means the whole ledger
  (`queueFullRefund`), and the gap between the two readings is a whole stay's
  money.
- **A refund does not cancel.** `RecordRefund` writes the ledger row and
  nothing else. The two paths that cancel — `Cancel` and `refundDue` — release
  the room and cancel the booking in their own transaction; the console's
  "Refund without cancelling" (a no-show, a shortened stay, a gesture) must
  leave a stay still to come exactly as booked.
  `TestAPartialRefundLeavesAConfirmedStayBooked` guards it.
- **Every refund is its own request.** `QueueRefund` names each one, and the
  name goes on the job's unique key, on every refund row it records
  (`payments.refund_request`, with the intent it came from in `refund_of`,
  migration 00028) and into Stripe's idempotency key. A second refund queued
  while the first is still waiting is therefore a second refund rather than a
  silently dropped one, two equal refunds are two refunds, and a retry skips
  only its own finished slices. Allocation fills intents in ledger order from
  what each has *left*, **once**: `planRefund` writes the division on the
  request's job (`payload.slices`) before anything is sent, a retry sends what is
  left of it, and other requests count it as gone. Divided again on a retry, a
  refund that came back meanwhile would move the answer and the guest would be
  sent it twice. A request bigger than what is left sends what is
  left and logs, rather than failing at Stripe forever. `Cancel`, `RefundFor`
  and the console's manual refund all cap at `payments.Refundable` — the gross
  less what has gone back or is queued to — so the guest is told the figure
  that is actually queued.
- **The menu, the events list and a room's photos save as whole documents** in
  one transaction. That is how they are edited — reordered, moved between
  sections, repriced across a whole course in one sitting — and reconciling it as
  a stream of per-row edits would be a diff algorithm on the client whose failure
  mode is a half-applied menu on the public site. This way the failure mode is
  the previous menu, unchanged. `sort_order` is the array index at save time and
  never a number anybody types.
- **`Ops` takes a `Store`, not a pool** — `db.DBTX` plus `Begin` — so tests pass
  an open transaction whose nested `Begin` is a savepoint and roll back like the
  rest of the suite. Same arrangement as `booking.Beginner`.
- **What a template can say is served, not listed in the bundle.**
  `email.Fields(name)` reflects over the payload struct's JSON tags, so the
  editor's field list cannot drift from what the message actually carries. A
  name that is not in it renders as nothing, silently — which is exactly the
  mistake a hand-kept list causes.

**Page prose is `page_copy`, on the same terms as `email_templates`:** a row is
an override, no row means the page renders its structure with nothing in that
slot, and emptying both fields is a DELETE rather than a row of empty strings.
Plain text, not markdown — blank lines are paragraphs — because the alternative
is a parser in the bundle or a way to put a `<script>` on the public site from a
phone. The pages are `console.PageSlugs()`, a property of the binary.

  **`home` is in that list and renders no paragraph anywhere.** Its slot is the
  backdrop photograph behind the search and the meta description a search engine
  shows under the inn's name, which is why the console labels it as those two
  things rather than as "the home page".

  **`local_attractions` has a description per entry**, editable on the same
  screen. The sentences in the seed were written here and not by the owner —
  their site lists names and distances alone — so they are, with the links, the
  rows most worth their review. An entry with no description renders as a name
  and a distance, exactly as every entry did before the column.

## Step 5: the manage-booking link

**A booking code is an identifier, not an authenticator.** Six characters over a
32-letter alphabet, read out over the phone and printed on paperwork. Anything
that shows a guest's own details or spends their money asks for the signed token
as well — `GET /api/bookings/{code}/manage` and `POST /api/bookings/{code}/cancel`
both do, and `GET /api/bookings/{code}` deliberately still returns no contact
details.

**The token is an HMAC, not a row** (`booking.Links`). The expiry is inside the
signed message so it cannot be pushed out by editing the URL, and the code is
signed uppercase and trimmed so a mail client that lowercased the link does not
lock a guest out. A stored random token would buy revocation there is nowhere to
offer yet and cost a migration, a write per booking, and no capability at all for
any stay booked before the column.

**`BOOKING_LINK_SECRET` has no default and must not get one.** Generated at boot,
every outstanding link dies on each restart; compiled in, anyone holding this
source can cancel any guest's stay. Unset means no link in the confirmation and
403 from both endpoints — closed, and said out loud at startup.

**Opening a payment takes a token too, a different one** *(2026-12, SEC-3)*.
`POST /api/bookings/{code}/payment-intent` answers Stripe's client secret, which
reads the PaymentIntent back with the guest's receipt address on it, so it wants
`?t=` signed by `Links.SignPay`. A payment token pays and does nothing else, and
a manage token does not pay: the signature names its scope (`payScope`), and the
manage message is unchanged so links already sent keep working. It reaches the
guest two ways: the answer to `POST /api/bookings` carries `payToken` (a day,
`payTokenAfterHold`; `payments.Open` still refuses anything not payable), which
the SPA keeps in local storage (`web/src/lib/payToken.ts`) so a return from the
bank still pays; and the owner's emailed payment link, `Letterhead.PayURL`,
carries one good for a month after checkout, or after the day it is sent if
that is later. The console's keyed-in card is
behind the session and needs none. The one exception is a laptop: the fake
processor with no secret opens on the code alone.

**A missing token, a forged one, an expired one and a booking that does not exist
all answer the same 403.** Otherwise the endpoint tells anyone willing to try
which six-character codes are real.

**Cancelling is refused once the stay has begun** (`ErrStayUnderway`). Decision
#9's arithmetic has no branch for it — `IsLateCancellation` would call it late and
hand back half the money for a stay being consumed. A no-show is the owner's
conversation and the admin console's manual refund.

**The cancel endpoint moves no money itself.** It cancels the stay, puts the room
back on sale and queues `payment.refund`, all in one transaction. A guest whose
browser gave up waiting on Stripe must never be left with a booking that is
neither cancelled nor refunded.

**Quote before button.** The manage page shows what cancelling returns *today*
before offering to do it, and both figures come from the same arithmetic against
the same civil day (`payments.RefundFor`, then `payments.Cancel`). The browser
never sends an amount *to refund*. **It does send the figure it showed**
(`refundCents`, on the guest's cancel and the console's), and
`payments.CancelAsQuoted` cancels nothing if that is no longer exactly what
cancelling returns — 409 for the guest, a 400 sentence in the console. The two
figures came apart when the page was opened on T-7 and the button pressed after
midnight (half the money, silently), or a refund was sent in between. A body
with no figure cancels as before, for a tab opened before the deploy.
**The breakdown above the button adds up** *(2026-12-15, ADV-REFUND-5)*: paid,
less "Already refunded" (shown only when it is not zero: a goodwill refund, a
payment made twice), less what the inn keeps, is the refund. What the inn keeps
is derived as the remainder (`payments.lines`), so it is the policy's figure
on an untouched stay and the true one after an earlier refund. The guest's
manage page and the console show the same rows; the cancellation email and the
PDF give no breakdown, only the refund and what was paid.

**The confirmation PDF is rendered on demand, not stored.** `internal/pdf` is
pure — no database, no clock — and does no arithmetic: every figure is the
booking's snapshot, so the document, the email and the page cannot disagree. It
sits behind the same token, because it carries the guest's name. A stored file
would have to be kept in step with a row that still changes, and a stay whose
balance landed this morning must not hand out a PDF saying it is outstanding.

**fpdf's built-in fonts are single-byte, so every string goes through
`render.text`,** which runs the cp1252 translator. Without it a `·` renders as
`Â·` and "Châtelet" is worse. Anything outside cp1252 needs an embedded TrueType
font; that is a change to make when a guest needs it, not a megabyte carried on
the chance.

**Which is also why the PDF is the one surface not set in the site's faces.**
It takes the menu's colours — ink, the muted brown, the pale rule, the mark in
barn red — and keeps Times and Helvetica, because Fraunces and Karla here mean
embedding two TrueType files and giving up the built-in cp1252 handling above.
It does not take the paper: a guest printing this at home would spend a
cartridge laying #f7f1e8 over paper that is already that colour.

**The mark is drawn, not embedded** (`pdf.mark`, from `markOutline`) — the same
outline as `web/public/logo.svg`, on the same 211 × 58 grid. Four files now
carry that shape; if it ever changes, they move together.
