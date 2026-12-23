//go:build stripelive

package httpx

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver, for goose only
	"github.com/pressly/goose/v3"
	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/db/migrations"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
)

// The live test-mode harness: the chaos suite's money paths again, against
// Stripe's own test mode rather than the pocket account, so what Stripe really
// does with each call and each test card is what gets checked.
//
// It needs a Stripe TEST key and the Stripe CLI forwarding events to it, and
// is never run by `go test ./...`. scripts/stripe-test-mode.sh sets it up and
// deploy/README.md ("Testing payments against Stripe's test mode") says how.
// What it touches, and nothing else:
//
//   - Stripe, in test mode only. A key that is not sk_test_ or rk_test_ stops
//     it before anything is sent.
//   - A scratch database, bealhouse_stripetest, which it drops and builds
//     afresh from the migrations and the room and rate seeds on every run. It
//     refuses any server that is not this machine, and never reads
//     DATABASE_URL.
//
// The real router serves the webhook on STRIPELIVE_ADDR, where `stripe listen`
// forwards every event in the account. Each path is a script with Stripe's
// documented test payment methods; after each step it waits for Stripe to go
// quiet (every event created since the run began has arrived and been taken),
// delivering again anything the server refused, as Stripe retries and the CLI
// does not. Each booking is then held to the same expectations and invariants
// as in the chaos suite, with the ledger compared to what Stripe's API says it
// holds. Last, every event that arrived is delivered again, in reverse and
// then shuffled, and nothing may change.
//
// Refund jobs and the T-7 charge are run by the test, through the real
// gateway, rather than waited for: the server's job runner is not started, so
// queued mail stays in the jobs table to be counted.

const (
	liveDBName = "bealhouse_stripetest"
	liveOwner  = "owner@stripe-test.invalid"
	liveReturn = "https://stripe-test.invalid/return"

	// liveFirstDay is how many days out the first path's stay begins; each
	// path after it is three days nearer, so the T-7 charge for one path never
	// finds an earlier path's stay due.
	liveFirstDay = 120

	liveWait = 90 * time.Second
)

// Stripe's documented test payment methods.
const (
	pmVisa         = "pm_card_visa"
	pm3DSRequired  = "pm_card_threeDSecure2Required"
	pmDeclined     = "pm_card_chargeDeclined"
	pmNoFunds      = "pm_card_chargeDeclinedInsufficientFunds"
	pmAuthAlways   = "pm_card_authenticationRequired" // needs the guest on every charge, off-session included
	pmCustomerFail = "pm_card_chargeCustomerFail"     // attaches, then every charge is declined
	pmRefundFail   = "pm_card_refundFail"             // charges, then every refund fails a little later
)

type liveHarness struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	q     *db.Queries
	sc    *stripe.Client
	gw    *liveGateway
	whsec string
	hook  string // the server's webhook address
	start time.Time

	day int // the current path's stay, in days from today

	mu         sync.Mutex
	deliveries []liveDelivery          // in the order they arrived
	last       map[string]int          // event id → the status last answered
	versions   map[string]int          // API version → events
	codes      map[string]struct{}     // every booking the run made
	notes      map[string]string       // path → what Stripe said, for the table
	piCache    []*stripe.PaymentIntent // this run's intents, refreshed per check
	piCachedAt time.Time
}

type liveDelivery struct {
	id, typ string
	body    []byte
}

// liveGateway is the real gateway, with a hook the T-7 race path uses to
// cancel the stay between the job deciding to charge and Stripe charging.
type liveGateway struct {
	*gateway.Stripe
	beforeCharge func()
}

func (g *liveGateway) ChargeOffSession(ctx context.Context, in payments.OffSessionRequest) (payments.Intent, error) {
	if hook := g.beforeCharge; hook != nil {
		g.beforeCharge = nil
		hook()
	}
	return g.Stripe.ChargeOffSession(ctx, in)
}

func TestStripeLive(t *testing.T) {
	key := os.Getenv("STRIPE_SECRET_KEY")
	if !strings.HasPrefix(key, "sk_test_") && !strings.HasPrefix(key, "rk_test_") {
		t.Fatal("refusing to run: STRIPE_SECRET_KEY must be a Stripe TEST key (sk_test_ or rk_test_)")
	}
	whsec := os.Getenv("STRIPE_WEBHOOK_SECRET")
	if !strings.HasPrefix(whsec, "whsec_") {
		t.Fatal("STRIPE_WEBHOOK_SECRET must be the whsec_ secret `stripe listen --print-secret` prints")
	}
	addr := os.Getenv("STRIPELIVE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:4243"
	}

	ctx := context.Background()
	h := &liveHarness{
		t: t, ctx: ctx, whsec: whsec, hook: "http://" + addr + "/webhooks/stripe",
		last: map[string]int{}, versions: map[string]int{},
		codes: map[string]struct{}{}, notes: map[string]string{},
	}
	h.pool = scratchDatabase(t)
	h.q = db.New(h.pool)
	h.sc = stripe.NewClient(key)
	h.gw = &liveGateway{Stripe: gateway.NewStripe(key)}

	// The real router, as cmd/server builds it for the parts money touches.
	router := NewRouter(Deps{
		Pool:                h.pool,
		Gateway:             h.gw,
		StripeWebhookSecret: whsec,
		OwnerEmail:          liveOwner,
		SiteURL:             "https://stripe-test.invalid",
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listening on %s for `stripe listen` to forward to: %v", addr, err)
	}
	srv := &http.Server{Handler: h.record(router), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	// Events from before now are someone else's.
	h.start = time.Now().Add(-time.Second)

	var rows []string
	for i, p := range livePaths() {
		h.day = liveFirstDay - 3*i
		ok := t.Run(p.name, func(t *testing.T) {
			c := h.checker(t)
			want := p.script(h, t)
			h.settle(t)
			for code, w := range want {
				c.check(code, w)
			}
		})
		rows = append(rows, tableRow(ok, p.name, h.notes[p.name]))
	}

	ok := t.Run("no two confirmed stays share a room on a night", h.noDoubleOccupancy)
	rows = append(rows, tableRow(ok, "no two confirmed stays share a room on a night", ""))

	n := len(h.deliveries)
	ok = t.Run("every event again, late, reversed and shuffled", h.replay)
	rows = append(rows, tableRow(ok, "every event again, late, reversed and shuffled",
		fmt.Sprintf("%d events", n)))

	versions := make([]string, 0, len(h.versions))
	for v, n := range h.versions {
		versions = append(versions, fmt.Sprintf("%s ×%d", v, n))
	}
	sort.Strings(versions)
	rows = append(rows, fmt.Sprintf("INFO  events arrived on API version %s; the server is built for %s",
		strings.Join(versions, ", "), stripe.APIVersion))

	table := strings.Join(rows, "\n") + "\n"
	t.Log("\n" + table)
	if out := os.Getenv("STRIPELIVE_TABLE"); out != "" {
		if err := os.WriteFile(out, []byte(table), 0o644); err != nil {
			t.Errorf("writing the table: %v", err)
		}
	}
}

func tableRow(ok bool, name, note string) string {
	mark := "PASS"
	if !ok {
		mark = "FAIL"
	}
	row := mark + "  " + name
	if note != "" {
		row += " — " + note
	}
	return row
}

// scratchDatabase drops and rebuilds bealhouse_stripetest on this machine's
// Postgres, migrated and seeded, and returns a pool on it.
func scratchDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	admin := os.Getenv("STRIPELIVE_ADMIN_URL")
	if admin == "" {
		admin = "postgres://bealhouse:bealhouse@localhost:5432/postgres?sslmode=disable"
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("STRIPELIVE_ADMIN_URL: %v", err)
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		t.Fatalf("refusing to run: STRIPELIVE_ADMIN_URL points at %q; the scratch database lives on this machine only", u.Hostname())
	}

	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connecting to Postgres on this machine (docker compose up -d postgres): %v", err)
	}
	for _, stmt := range []string{
		"DROP DATABASE IF EXISTS " + liveDBName + " WITH (FORCE)",
		"CREATE DATABASE " + liveDBName,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			_ = conn.Close(ctx)
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = conn.Close(ctx)

	u.Path = "/" + liveDBName
	scratch := u.String()

	pool, err := pgxpool.New(ctx, scratch)
	if err != nil {
		t.Fatalf("connecting to %s: %v", liveDBName, err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS btree_gist"); err != nil {
		t.Fatalf("creating btree_gist (the role needs to be able to): %v", err)
	}

	sqlDB, err := sql.Open("pgx", scratch)
	if err != nil {
		t.Fatalf("opening %s for the migrations: %v", liveDBName, err)
	}
	defer sqlDB.Close()
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(sqlDB, "."); err != nil {
		t.Fatalf("migrating %s: %v", liveDBName, err)
	}

	for _, seed := range []string{"../db/seed/rooms.sql", "../db/seed/rates.sql"} {
		text, err := os.ReadFile(seed)
		if err != nil {
			t.Fatalf("reading %s: %v", seed, err)
		}
		if _, err := pool.Exec(ctx, string(text)); err != nil {
			t.Fatalf("loading %s: %v", seed, err)
		}
	}
	return pool
}

// record notes every delivery the server answers, by event, so the harness
// knows when Stripe has gone quiet and has the exact bodies to replay.
func (h *liveHarness) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/webhooks/stripe" {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "reading", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)

		var head struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			APIVersion string `json:"api_version"`
		}
		_ = json.Unmarshal(body, &head)

		h.mu.Lock()
		defer h.mu.Unlock()
		if _, seen := h.last[head.ID]; !seen {
			h.deliveries = append(h.deliveries, liveDelivery{id: head.ID, typ: head.Type, body: body})
			h.versions[head.APIVersion]++
		}
		h.last[head.ID] = sw.status
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// post delivers one body to the server the way Stripe does, signed now.
func (h *liveHarness) post(body []byte) (int, error) {
	sig := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload: body, Secret: h.whsec, Timestamp: time.Now(),
	}).Header
	req, err := http.NewRequestWithContext(h.ctx, http.MethodPost, h.hook, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Stripe-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// settle waits for Stripe to go quiet: every event it has created since the
// run began has reached the server and been taken, three looks in a row. One
// the server refused is delivered again, as Stripe would retry it.
func (h *liveHarness) settle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(liveWait)
	quiet := 0
	var waiting []string
	for time.Now().Before(deadline) {
		ids, err := h.stripeEvents()
		if err != nil {
			t.Fatalf("listing Stripe's events: %v", err)
		}
		waiting = waiting[:0]
		var retry [][]byte
		h.mu.Lock()
		for _, id := range ids {
			status, seen := h.last[id]
			switch {
			case !seen:
				waiting = append(waiting, id)
			case status >= 300:
				waiting = append(waiting, id)
				for _, d := range h.deliveries {
					if d.id == id {
						retry = append(retry, d.body)
					}
				}
			}
		}
		h.mu.Unlock()
		for _, body := range retry {
			_, _ = h.post(body)
		}

		if len(waiting) == 0 {
			if quiet++; quiet == 3 {
				return
			}
		} else {
			quiet = 0
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("Stripe's events had not all arrived and been taken after %s: %v "+
		"(is `stripe listen` still forwarding to %s?)", liveWait, waiting, h.hook)
}

func (h *liveHarness) stripeEvents() ([]string, error) {
	params := &stripe.EventListParams{
		CreatedRange: &stripe.RangeQueryParams{GreaterThanOrEqual: h.start.Unix()},
	}
	params.Limit = stripe.Int64(100)
	var ids []string
	for ev, err := range h.sc.V1Events.List(h.ctx, params).All(h.ctx) {
		if err != nil {
			return nil, err
		}
		ids = append(ids, ev.ID)
	}
	return ids, nil
}

// checker is the chaos suite's checks, reading the scratch database and
// Stripe's own books.
func (h *liveHarness) checker(t *testing.T) *chaosRun {
	return &chaosRun{t: t, ctx: h.ctx, tx: h.pool, q: h.q, held: h.held, ignored: map[string]int{}}
}

// held is what Stripe says it holds for a booking: every intent of this run
// carrying its code, and every refund against those.
func (h *liveHarness) held(code string) heldMoney {
	out := heldMoney{
		charges: map[string]int64{}, refundsLive: map[string]int64{},
		refundsFailed: map[string]int64{}, refundedByFrom: map[string]int64{},
	}
	intents, err := h.intents()
	if err != nil {
		h.t.Errorf("listing Stripe's payment intents: %v", err)
		return out
	}
	for _, pi := range intents {
		if pi.Metadata["booking_code"] != code || pi.Status != stripe.PaymentIntentStatusSucceeded {
			continue
		}
		out.charges[pi.ID] = pi.AmountReceived

		params := &stripe.RefundListParams{PaymentIntent: stripe.String(pi.ID)}
		for r, err := range h.sc.V1Refunds.List(h.ctx, params).All(h.ctx) {
			if err != nil {
				h.t.Errorf("listing Stripe's refunds for %s: %v", pi.ID, err)
				break
			}
			switch r.Status {
			case stripe.RefundStatusFailed, stripe.RefundStatusCanceled:
				out.refundsFailed[r.ID] = r.Amount
			default:
				out.refundsLive[r.ID] = r.Amount
				out.refundedByFrom[pi.ID] += r.Amount
			}
		}
	}
	return out
}

func (h *liveHarness) intents() ([]*stripe.PaymentIntent, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Since(h.piCachedAt) < 2*time.Second {
		return h.piCache, nil
	}
	params := &stripe.PaymentIntentListParams{
		CreatedRange: &stripe.RangeQueryParams{GreaterThanOrEqual: h.start.Unix()},
	}
	params.Limit = stripe.Int64(100)
	var out []*stripe.PaymentIntent
	for pi, err := range h.sc.V1PaymentIntents.List(h.ctx, params).All(h.ctx) {
		if err != nil {
			return nil, err
		}
		out = append(out, pi)
	}
	h.piCache, h.piCachedAt = out, time.Now()
	return out, nil
}

// book holds a room on the website for the current path's dates.
func (h *liveHarness) book(t *testing.T, who string) booking.Booking {
	t.Helper()
	made, err := booking.Create(h.ctx, h.pool, booking.Request{
		RoomSlug: "rose-chamber",
		Checkin:  civil.AddDays(civil.Today(), h.day),
		Checkout: civil.AddDays(civil.Today(), h.day+2),
		Guests:   2,
		Guest: booking.Guest{
			Name: who, Email: strings.ToLower(strings.ReplaceAll(who, " ", ".")) + "@example.com",
			Phone: "603-555-0100",
		},
		AcceptedPolicies: true,
	})
	if err != nil {
		t.Fatalf("holding the room: %v", err)
	}
	h.codes[made.Code] = struct{}{}
	return made
}

func (h *liveHarness) phoneBooking(t *testing.T) booking.Booking {
	t.Helper()
	made, err := booking.Create(h.ctx, h.pool, booking.Request{
		RoomSlug: "rose-chamber",
		Checkin:  civil.AddDays(civil.Today(), h.day),
		Checkout: civil.AddDays(civil.Today(), h.day+2),
		Guests:   2,
		Guest:    booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		Manual:   true, AcceptedPolicies: true,
		AfterCreate: func(ctx context.Context, q *db.Queries, code string) error {
			return payments.QueueConfirmation(ctx, q, code, 0, liveOwner, nil)
		},
	})
	if err != nil {
		t.Fatalf("taking a phone booking: %v", err)
	}
	h.codes[made.Code] = struct{}{}
	return made
}

func (h *liveHarness) open(t *testing.T, code string) payments.Opened {
	t.Helper()
	opened, err := payments.Open(h.ctx, h.q, h.gw, code)
	if err != nil {
		t.Fatalf("opening a payment for %s: %v", code, err)
	}
	return opened
}

// pay is the guest's browser confirming the intent with a card. Stripe's
// answer is returned rather than judged: a decline is an error here.
func (h *liveHarness) pay(intentID, pm string) (*stripe.PaymentIntent, error) {
	return h.sc.V1PaymentIntents.Confirm(h.ctx, intentID, &stripe.PaymentIntentConfirmParams{
		PaymentMethod: stripe.String(pm),
		ReturnURL:     stripe.String(liveReturn),
	})
}

func (h *liveHarness) mustPay(t *testing.T, intentID, pm string) {
	t.Helper()
	pi, err := h.pay(intentID, pm)
	if err != nil {
		t.Fatalf("paying %s with %s: %v", intentID, pm, err)
	}
	if pi.Status != stripe.PaymentIntentStatusSucceeded {
		t.Fatalf("paying %s with %s left it %s", intentID, pm, pi.Status)
	}
}

// payDeposit books, pays the deposit with the card, and waits for the
// confirmation Stripe's events bring.
func (h *liveHarness) payDeposit(t *testing.T, pm string) booking.Booking {
	t.Helper()
	made := h.book(t, "Ada Lovelace")
	opened := h.open(t, made.Code)
	h.mustPay(t, opened.IntentID, pm)
	h.settle(t)
	if s := h.checker(t).read(made.Code); s.Status != booking.StatusConfirmed {
		t.Fatalf("%s is %s after its deposit was paid", made.Code, s.Status)
	}
	return made
}

// stillPending is the check between a failed attempt and the next: no money,
// no stay, no message.
func (h *liveHarness) stillPending(t *testing.T, code string) {
	t.Helper()
	h.settle(t)
	s := h.checker(t).read(code)
	if s.Status != booking.StatusPending || s.Paid != 0 || len(s.Mail) != 0 {
		t.Errorf("%s after a failed attempt: %s, paid %d, mail %v; want pending, nothing paid or sent",
			code, s.Status, s.Paid, s.Mail)
	}
}

// swapCard puts another test card on the guest's Stripe customer and makes it
// the one the T-7 job will charge.
func (h *liveHarness) swapCard(t *testing.T, code, pm string) {
	t.Helper()
	var customer string
	if err := h.pool.QueryRow(h.ctx,
		`SELECT coalesce(stripe_customer_id, '') FROM bookings WHERE code = $1`, code).Scan(&customer); err != nil || customer == "" {
		t.Fatalf("%s has no Stripe customer (%v)", code, err)
	}
	attached, err := h.sc.V1PaymentMethods.Attach(h.ctx, pm, &stripe.PaymentMethodAttachParams{
		Customer: stripe.String(customer),
	})
	if err != nil {
		t.Fatalf("attaching %s: %v", pm, err)
	}
	if _, err := h.pool.Exec(h.ctx,
		`UPDATE bookings SET stripe_payment_method_id = $2 WHERE code = $1`, code, attached.ID); err != nil {
		t.Fatalf("saving the new card: %v", err)
	}
}

// chargeDay runs the T-7 job on the current path's charge day.
func (h *liveHarness) chargeDay(t *testing.T, name string) {
	t.Helper()
	if _, err := h.pool.Exec(h.ctx, `UPDATE bookings SET balance_charge_at = $1 WHERE balance_charge_at = $2`,
		civil.AddDays(civil.Today(), -1), civil.AddDays(civil.Today(), h.day-7)); err != nil {
		t.Fatalf("bringing the charge day forward: %v", err)
	}
	if err := payments.ChargeJob(h.q, h.pool, h.gw, liveOwner)(h.ctx, nil); err != nil {
		h.notes[name] = "T-7 job: " + err.Error()
	}
	h.settle(t)
}

// runJobs runs every refund job queued for these bookings through the real
// gateway, twice each, then waits for every refund to settle at Stripe.
func (h *liveHarness) runJobs(t *testing.T, codes ...string) {
	t.Helper()
	handler := payments.RefundJob(h.pool, h.gw)
	for _, code := range codes {
		rows, err := h.pool.Query(h.ctx,
			`SELECT payload FROM jobs WHERE kind = $1 AND payload->>'code' = $2 ORDER BY id`,
			payments.RefundJobKind, code)
		if err != nil {
			t.Fatalf("listing refund jobs: %v", err)
		}
		payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			t.Fatalf("reading refund jobs: %v", err)
		}
		for _, p := range payloads {
			for attempt := range 2 {
				if err := handler(h.ctx, p); err != nil {
					t.Errorf("refund job for %s failed on attempt %d: %v", code, attempt+1, err)
				}
			}
		}
	}
	h.refundsSettled(t, codes...)
	h.settle(t)
}

// refundsSettled waits until no refund for these bookings is still pending
// at Stripe. A refund to pm_card_refundFail fails a few seconds after it is
// accepted.
func (h *liveHarness) refundsSettled(t *testing.T, codes ...string) {
	t.Helper()
	deadline := time.Now().Add(liveWait)
	for {
		pending := 0
		h.piCachedAt = time.Time{}
		for _, code := range codes {
			intents, err := h.intents()
			if err != nil {
				t.Fatalf("listing intents: %v", err)
			}
			for _, pi := range intents {
				if pi.Metadata["booking_code"] != code {
					continue
				}
				params := &stripe.RefundListParams{PaymentIntent: stripe.String(pi.ID)}
				for r, err := range h.sc.V1Refunds.List(h.ctx, params).All(h.ctx) {
					if err != nil {
						t.Fatalf("listing refunds: %v", err)
					}
					if r.Status == stripe.RefundStatusPending || r.Status == stripe.RefundStatusRequiresAction {
						pending++
					}
				}
			}
		}
		if pending == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d refunds still pending at Stripe after %s", pending, liveWait)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *liveHarness) cancel(t *testing.T, code string) payments.Cancellation {
	t.Helper()
	got, err := payments.Cancel(h.ctx, h.pool, code, civil.Today())
	if err != nil {
		t.Fatalf("cancelling %s: %v", code, err)
	}
	return got
}

// lapse lets a hold run out and the sweeper find it, past the grace period.
func (h *liveHarness) lapse(t *testing.T, code string) {
	t.Helper()
	for _, stmt := range []string{
		`UPDATE room_occupancy SET expires_at = now() - interval '1 minute'
		 WHERE booking_id = (SELECT id FROM bookings WHERE code = $1) AND kind = 'hold'`,
		`UPDATE bookings SET payment_started_at = now() - interval '1 day' WHERE code = $1`,
	} {
		if _, err := h.pool.Exec(h.ctx, stmt, code); err != nil {
			t.Fatalf("lapsing the hold: %v", err)
		}
	}
	if _, _, err := booking.Sweep(h.ctx, h.q); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
}

func (h *liveHarness) noDoubleOccupancy(t *testing.T) {
	var clashes int
	if err := h.pool.QueryRow(h.ctx, `
		SELECT count(*)
		FROM booking_rooms a
		JOIN bookings ab ON ab.id = a.booking_id
		JOIN booking_rooms b ON b.room_id = a.room_id AND b.booking_id > a.booking_id
		JOIN bookings bb ON bb.id = b.booking_id
		WHERE ab.status = 'confirmed' AND bb.status = 'confirmed'
		  AND daterange(a.checkin, a.checkout, '[)') && daterange(b.checkin, b.checkout, '[)')`).Scan(&clashes); err != nil {
		t.Fatalf("looking for double occupancy: %v", err)
	}
	if clashes > 0 {
		t.Errorf("%d pairs of confirmed stays share a room on the same night", clashes)
	}
}

// replay delivers every event that arrived again, after everything has
// happened: reversed, then in a shuffled order. Then it runs every refund job
// again. None of it may change any booking.
func (h *liveHarness) replay(t *testing.T) {
	c := h.checker(t)
	codes := make([]string, 0, len(h.codes))
	for code := range h.codes {
		codes = append(codes, code)
	}
	sort.Strings(codes)

	before := map[string]state{}
	for _, code := range codes {
		before[code] = c.read(code)
	}

	h.mu.Lock()
	all := append([]liveDelivery(nil), h.deliveries...)
	h.mu.Unlock()

	reversed := make([]liveDelivery, len(all))
	for i, d := range all {
		reversed[len(all)-1-i] = d
	}
	shuffled := append([]liveDelivery(nil), all...)
	rand.New(rand.NewPCG(5, 7)).Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})

	for _, order := range [][]liveDelivery{reversed, shuffled} {
		for _, d := range order {
			status, err := h.post(d.body)
			if err != nil {
				t.Fatalf("delivering %s again: %v", d.id, err)
			}
			if status >= 300 {
				t.Errorf("%s (%s) delivered again was answered %d", d.id, d.typ, status)
			}
		}
	}
	h.runJobs(t, codes...)

	for _, code := range codes {
		if after := c.read(code); !reflect.DeepEqual(before[code], after) {
			t.Errorf("%s changed when its events came again:\nbefore %+v\nafter  %+v", code, before[code], after)
		}
	}
}

type livePath struct {
	name   string
	script func(h *liveHarness, t *testing.T) map[string]expect
}

func livePaths() []livePath {
	return []livePath{
		{"deposit paid (pm_card_visa)", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			return map[string]expect{made.Code: deposited(made)}
		}},

		// The challenge itself needs a person at a browser, so the guest gives
		// up on it and pays with another card on the same intent.
		{"deposit needing 3-D Secure, abandoned, then another card", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.book(t, "Ada Lovelace")
			opened := h.open(t, made.Code)
			pi, err := h.pay(opened.IntentID, pm3DSRequired)
			if err != nil {
				t.Fatalf("confirming with %s: %v", pm3DSRequired, err)
			}
			if pi.Status != stripe.PaymentIntentStatusRequiresAction {
				t.Errorf("%s left the intent %s, want requires_action", pm3DSRequired, pi.Status)
			}
			h.stillPending(t, made.Code)

			// Stripe.js moves an abandoned challenge on to a failure before
			// the next card; from the server the next card goes straight on
			// the intent. If Stripe will not have that, the check that
			// matters has been made: nothing paid, nothing confirmed.
			if pi, err := h.pay(opened.IntentID, pmVisa); err != nil || pi.Status != stripe.PaymentIntentStatusSucceeded {
				h.notes["deposit needing 3-D Secure, abandoned, then another card"] = fmt.Sprintf(
					"Stripe would not take a second card while the challenge was open (%v); checked it stays pending", err)
				return map[string]expect{made.Code: {status: booking.StatusPending}}
			}
			return map[string]expect{made.Code: deposited(made)}
		}},

		{"deposit declined, then insufficient funds, then paid", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.book(t, "Ada Lovelace")
			opened := h.open(t, made.Code)
			for _, pm := range []string{pmDeclined, pmNoFunds} {
				if _, err := h.pay(opened.IntentID, pm); err == nil {
					t.Errorf("%s was accepted", pm)
				}
				h.stillPending(t, made.Code)
			}
			h.mustPay(t, opened.IntentID, pmVisa)
			return map[string]expect{made.Code: deposited(made)}
		}},

		{"balance taken off-session at T-7", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			h.chargeDay(t, "balance taken off-session at T-7")

			want := deposited(made)
			want.paid = made.Quote.TotalCents
			want.mail[mReceipt] = 1
			return map[string]expect{made.Code: want}
		}},

		{"balance needs the guest to authenticate (pm_card_authenticationRequired)", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			h.swapCard(t, made.Code, pmAuthAlways)
			h.chargeDay(t, "balance needs the guest to authenticate (pm_card_authenticationRequired)")

			want := deposited(made)
			want.flagged = true
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.push["balance"] = 1
			return map[string]expect{made.Code: want}
		}},

		{"balance declined at T-7, then paid by the emailed link", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			h.swapCard(t, made.Code, pmCustomerFail)
			h.chargeDay(t, "balance declined at T-7, then paid by the emailed link")
			link := h.open(t, made.Code)
			h.mustPay(t, link.IntentID, pmVisa)

			want := deposited(made)
			want.paid = made.Quote.TotalCents
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.mail[mReceipt] = 1
			want.push["balance"] = 1
			return map[string]expect{made.Code: want}
		}},

		// Decision #30. Needs MOTO to work on the account; see the MOTO path.
		{"balance paid twice: keyed-in card and emailed link, one refunded", func(h *liveHarness, t *testing.T) map[string]expect {
			const name = "balance paid twice: keyed-in card and emailed link, one refunded"
			made := h.payDeposit(t, pmVisa)
			h.swapCard(t, made.Code, pmCustomerFail)
			h.chargeDay(t, name)
			link := h.open(t, made.Code)
			keyed, err := payments.OpenKeyedIn(h.ctx, h.q, h.gw, made.Code)
			if err != nil {
				h.notes[name] = "Stripe refused the keyed-in card: " + err.Error()
				t.Fatalf("opening the keyed-in card: %v", err)
			}
			h.mustPay(t, keyed.IntentID, pmVisa)
			h.mustPay(t, link.IntentID, pmVisa)
			h.settle(t)
			h.runJobs(t, made.Code)

			balance := made.Quote.TotalCents - made.Quote.DepositCents
			want := deposited(made)
			want.paid = made.Quote.TotalCents + balance
			want.refunded = balance
			want.refundJobs = 1
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.mail[mReceipt] = 1
			want.mail[mRefundSent] = 1
			want.push["balance"] = 1
			want.push["overpaid"] = 1
			return map[string]expect{made.Code: want}
		}},

		{"guest cancels, refund sent", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			cancelled := h.cancel(t, made.Code)
			h.runJobs(t, made.Code)
			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.DepositCents,
				refunded:   cancelled.RefundCents,
				refundJobs: jobsFor(cancelled.RefundCents),
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 1},
				push:       map[string]int{"new": 1},
				card:       true,
			}}
		}},

		{"goodwill refund from the console", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			if err := payments.QueueManualRefund(h.ctx, h.q, made.Code, 2000, ""); err != nil {
				t.Fatalf("queueing the refund: %v", err)
			}
			h.runJobs(t, made.Code)

			want := deposited(made)
			want.refunded = 2000
			want.refundJobs = 1
			want.mail[mRefundSent] = 1
			return map[string]expect{made.Code: want}
		}},

		// A refund is cut to what is left only when Stripe says no to it, so what
		// that looks like is asked of Stripe itself.
		{"money given back by hand, and a refund it leaves too little for", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			var intent string
			if err := h.pool.QueryRow(h.ctx, `SELECT payment_intent_id FROM bookings WHERE code = $1`, made.Code).Scan(&intent); err != nil {
				t.Fatalf("finding the deposit: %v", err)
			}
			if _, err := h.sc.V1Refunds.Create(h.ctx, &stripe.RefundCreateParams{
				PaymentIntent: stripe.String(intent), Amount: stripe.Int64(2000),
			}); err != nil {
				t.Fatalf("refunding by hand: %v", err)
			}
			if _, err := h.gw.Refund(h.ctx, payments.RefundRequest{
				BookingCode: made.Code, Request: "too-much", IntentID: intent, AmountCents: made.Quote.DepositCents,
			}); !errors.Is(err, payments.ErrRefundRefused) {
				t.Errorf("a refund of more than is left answered %v, want a refusal", err)
			}
			h.refundsSettled(t, made.Code)

			want := deposited(made)
			want.refunded = 2000
			return map[string]expect{made.Code: want}
		}},

		{"refund fails after it was sent (pm_card_refundFail)", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmRefundFail)
			if err := payments.QueueManualRefund(h.ctx, h.q, made.Code, 2000, ""); err != nil {
				t.Fatalf("queueing the refund: %v", err)
			}
			h.runJobs(t, made.Code)

			want := deposited(made)
			want.refundFailed = 2000
			want.refundJobs = 1
			want.mail[mRefundSent] = 1
			want.mail[mRefundFailed] = 1
			want.push["refund-failed"] = 1
			return map[string]expect{made.Code: want}
		}},

		{"cancellation refund fails (pm_card_refundFail)", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmRefundFail)
			cancelled := h.cancel(t, made.Code)
			if cancelled.RefundCents == 0 {
				t.Fatalf("cancelling %d days out refunds nothing, so there is no refund to fail", h.day)
			}
			h.runJobs(t, made.Code)
			return map[string]expect{made.Code: {
				status:       booking.StatusCancelled,
				paid:         made.Quote.DepositCents,
				refundFailed: cancelled.RefundCents,
				refundJobs:   1,
				mail:         map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 1, mRefundFailed: 1},
				push:         map[string]int{"new": 1, "refund-failed": 1},
				card:         true,
			}}
		}},

		{"paid after the hold lapsed, room still free", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.book(t, "Ada Lovelace")
			opened := h.open(t, made.Code)
			h.settle(t)
			h.lapse(t, made.Code)
			h.mustPay(t, opened.IntentID, pmVisa)
			return map[string]expect{made.Code: deposited(made)}
		}},

		{"paid after the hold lapsed, room resold", func(h *liveHarness, t *testing.T) map[string]expect {
			late := h.book(t, "Ada Lovelace")
			opened := h.open(t, late.Code)
			h.settle(t)
			h.lapse(t, late.Code)
			next := h.book(t, "Mary Somerville")
			h.mustPay(t, opened.IntentID, pmVisa)
			h.settle(t)
			h.runJobs(t, late.Code, next.Code)
			return map[string]expect{
				late.Code: {
					status:     booking.StatusCancelled,
					paid:       late.Quote.DepositCents,
					refunded:   late.Quote.DepositCents,
					refundJobs: 1,
					mail:       map[string]int{mCancelled: 1},
					card:       true,
				},
				next.Code: {status: booking.StatusPending},
			}
		}},

		{"T-7 charge lands after the guest cancelled", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			var cancelled payments.Cancellation
			h.gw.beforeCharge = func() { cancelled = h.cancel(t, made.Code) }
			h.chargeDay(t, "T-7 charge lands after the guest cancelled")
			h.runJobs(t, made.Code)

			balance := made.Quote.TotalCents - made.Quote.DepositCents
			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.TotalCents,
				refunded:   cancelled.RefundCents + balance,
				refundJobs: jobsFor(cancelled.RefundCents) + 1,
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 2},
				push:       map[string]int{"new": 1},
				card:       true,
			}}
		}},

		{"balance link paid after the guest cancelled", func(h *liveHarness, t *testing.T) map[string]expect {
			made := h.payDeposit(t, pmVisa)
			h.swapCard(t, made.Code, pmCustomerFail)
			h.chargeDay(t, "balance link paid after the guest cancelled")
			link := h.open(t, made.Code)
			cancelled := h.cancel(t, made.Code)
			h.mustPay(t, link.IntentID, pmVisa)
			h.settle(t)
			h.runJobs(t, made.Code)

			balance := made.Quote.TotalCents - made.Quote.DepositCents
			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.TotalCents,
				refunded:   cancelled.RefundCents + balance,
				refundJobs: jobsFor(cancelled.RefundCents) + 1,
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mRefused: 1, mOwnerRefused: 1, mCancelled: 2},
				push:       map[string]int{"new": 1, "balance": 1},
				card:       true,
			}}
		}},

		// Stripe documents payment_method_options.card.moto as settable only
		// when confirming, and the console confirms in the browser, where
		// Stripe.js cannot set it. This is the path that says whether Stripe
		// takes the intent the gateway makes, and pays it.
		{"phone booking paid by keyed-in card (MOTO)", func(h *liveHarness, t *testing.T) map[string]expect {
			const name = "phone booking paid by keyed-in card (MOTO)"
			made := h.phoneBooking(t)
			keyed, err := payments.OpenKeyedIn(h.ctx, h.q, h.gw, made.Code)
			if err != nil {
				h.notes[name] = "Stripe refused the keyed-in card: " + err.Error()
				t.Fatalf("opening the keyed-in card: %v", err)
			}
			h.mustPay(t, keyed.IntentID, pmVisa)
			return map[string]expect{made.Code: {
				status: booking.StatusConfirmed,
				paid:   made.Quote.TotalCents,
				mail:   map[string]int{mConfirmation: 1, mOwner: 1, mReceipt: 1},
				push:   map[string]int{"new": 1},
			}}
		}},
	}
}

// jobsFor is how many refund jobs a cancellation refunding this much queues.
func jobsFor(refundCents int64) int {
	if refundCents > 0 {
		return 1
	}
	return 0
}
