package httpx

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stripe/stripe-go/v86/webhook"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/payments"
	"bealhouse/internal/push"
	"bealhouse/internal/testdb"
)

// The webhook chaos suite: every money path, with Stripe's events delivered
// the way Stripe actually delivers them — at least once, in no promised order,
// late, and again — through the real handler with a real signature.
//
// Each path is a script: a guest books, pays with one of Stripe's test cards,
// the T-7 job runs, somebody cancels, a refund settles or fails. The pocket
// account (stripe_pocket_test.go) plays Stripe's part and records every event
// Stripe would send. Between the script's steps, what Stripe has sent so far
// is delivered in one of every possible order, each event once or twice, and a
// delivery the handler answers with an error is delivered again later, as
// Stripe retries. At the end everything ever sent is delivered once more, in
// reverse, after all of it has happened — and must change nothing at all.
//
// Each path is also walked with the webhook dead from beginning to end, and
// Stripe's own list of its events read instead (MissedEvents): it has to come
// out the same, and stay the same when every webhook arrives after all.
//
// After every run, whatever the order:
//
//   - the booking is where the path should leave it;
//   - the ledger matches what Stripe holds, payment for payment and refund
//     for refund, and the gross on the booking is its sum;
//   - each message went exactly as many times as the path earns, which is
//     where a second confirmation or receipt would show;
//   - exactly as many refund jobs were queued as the path earns;
//   - a confirmed stay owns its room, anything else owns none, and no two
//     stays share a night.
//
// Each run is its own rolled-back transaction, in this package's stretch of
// the calendar (CLAUDE.md: httpx books at today+400; these are +410 to +412).
// Runs every order of up to four events per step and 24 orders beyond that;
// BEALHOUSE_CHAOS_FULL=1 runs up to 720.

const (
	chaosIn, chaosOut = 410, 412
	chaosOwner        = "owner@chaos.example"
)

// chaosDB is where a run's rows live: its own transaction here, the scratch
// database's pool in the live test-mode run (stripe_live_test.go).
type chaosDB interface {
	db.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// chaosRun is one run of one path in one order.
type chaosRun struct {
	t   *testing.T
	ctx context.Context
	tx  chaosDB
	q   *db.Queries
	sim *pocket

	run   int  // which order of each step's events
	twice bool // deliver every event twice
	dead  bool // deliver nothing; the events are read from Stripe instead

	step      int
	steps     []int // events per step, recorded for sizing the runs
	delivered []pEvent
	backlog   []pEvent       // refused deliveries Stripe will try again
	ignored   map[string]int // event type → deliveries answered "ignored"

	// held is what Stripe holds for a booking: the pocket's books here,
	// Stripe's own in the live run.
	held func(code string) heldMoney
}

func (c *chaosRun) handler() http.HandlerFunc {
	return stripeWebhook(c.tx, hookSecret, letterhead{ownerEmail: chaosOwner})
}

// deliver posts one event as Stripe does — the raw body, signed now — and
// returns the status the handler answered.
func (c *chaosRun) deliver(ev pEvent) int {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/stripe", bytes.NewReader(ev.Body))
	req.Header.Set("Stripe-Signature", webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload: ev.Body, Secret: hookSecret, Timestamp: time.Now(),
	}).Header)
	rec := httptest.NewRecorder()
	c.handler()(rec, req)
	if strings.Contains(rec.Body.String(), `"ignored"`) {
		c.ignored[ev.Type]++
	}
	return rec.Code
}

// deliverAll is Stripe working through a batch: each event in turn, once or
// twice. One the handler did not take goes on the backlog and is retried at
// the next step, as Stripe retries for hours afterwards.
func (c *chaosRun) deliverAll(evs []pEvent) {
	c.t.Helper()
	for _, ev := range evs {
		times := 1
		if c.twice {
			times = 2
		}
		ok := false
		for range times {
			code := c.deliver(ev)
			switch {
			case code >= 200 && code < 300:
				ok = true
			case code == http.StatusInternalServerError:
				// Asked to come back later. Legitimate only while the thing it
				// reports has not been written down yet; drain says whether it
				// ever was.
			default:
				c.t.Errorf("%s (%s) answered %d, which Stripe retries for days", ev.Type, ev.ID, code)
			}
		}
		if !ok {
			c.backlog = append(c.backlog, ev)
		}
	}
}

// retryBacklog is Stripe's next attempt at everything refused so far.
func (c *chaosRun) retryBacklog() {
	c.t.Helper()
	backlog := c.backlog
	c.backlog = nil
	c.deliverAll(backlog)
}

// catchUp is the server reading Stripe's own list of what it reported.
func (c *chaosRun) catchUp() {
	c.t.Helper()
	if err := missedEvents(c).CatchUp(c.ctx); err != nil {
		c.t.Errorf("catching up with Stripe's events: %v", err)
	}
}

func missedEvents(c *chaosRun) *MissedEvents {
	return NewMissedEvents(c.q, c.tx, c.sim, chaosOwner, nil, "")
}

// drain retries the backlog a few rounds more. Anything still refused is a
// delivery Stripe would give up on after three days, with whatever it
// reported never written down.
func (c *chaosRun) drain() {
	c.t.Helper()
	if c.dead {
		c.catchUp()
	}
	for range 5 {
		if len(c.backlog) == 0 {
			return
		}
		c.retryBacklog()
	}
	for _, ev := range c.backlog {
		c.t.Errorf("Stripe would give up on %s (%s): the webhook refused it every time", ev.Type, ev.ID)
	}
}

// flush delivers what Stripe has sent since the last step, in this run's
// order for this step, after another try at anything refused before.
func (c *chaosRun) flush() {
	c.t.Helper()
	c.retryBacklog()
	evs := c.sim.take()
	c.steps = append(c.steps, len(evs))
	c.step++
	if c.dead {
		c.delivered = append(c.delivered, evs...)
		c.catchUp()
		return
	}
	if len(evs) == 0 {
		return
	}
	ordered := permutation(evs, c.run+c.step)
	c.delivered = append(c.delivered, ordered...)
	c.deliverAll(ordered)
}

// permutation is the n-th order of evs, cycling through every order there is.
func permutation(evs []pEvent, n int) []pEvent {
	out := append([]pEvent(nil), evs...)
	k := len(out)
	total := 1
	for i := 2; i <= k; i++ {
		total *= i
	}
	n %= total
	// The factorial number system: digit i picks which remaining event goes
	// i-th, so 0..k!-1 are every order exactly once.
	rest := out
	result := make([]pEvent, 0, k)
	for i := k; i > 0; i-- {
		f := 1
		for j := 2; j < i; j++ {
			f *= j
		}
		pick := n / f
		n %= f
		result = append(result, rest[pick])
		rest = append(append([]pEvent(nil), rest[:pick]...), rest[pick+1:]...)
	}
	return result
}

// runJobs runs every refund job queued for the run's bookings, each one
// twice: the second is the runner having crashed after the job did its work
// and before it could mark it done, which is a retry Stripe's idempotency and
// the ledger have to absorb.
func (c *chaosRun) runJobs() {
	c.t.Helper()
	handler := payments.RefundJob(c.tx, c.sim)
	for _, code := range c.codes() {
		rows, err := c.tx.Query(c.ctx,
			`SELECT payload FROM jobs WHERE kind = $1 AND payload->>'code' = $2 ORDER BY id`,
			payments.RefundJobKind, code)
		if err != nil {
			c.t.Fatalf("listing refund jobs: %v", err)
		}
		var payloads [][]byte
		for rows.Next() {
			var p []byte
			if err := rows.Scan(&p); err != nil {
				c.t.Fatalf("reading a refund job: %v", err)
			}
			payloads = append(payloads, p)
		}
		rows.Close()

		for _, p := range payloads {
			for attempt := range 2 {
				if err := handler(c.ctx, p); err != nil {
					c.t.Errorf("refund job for %s failed on attempt %d: %v", code, attempt+1, err)
				}
			}
		}
	}
}

func (c *chaosRun) codes() []string {
	out := make([]string, 0, len(c.sim.codes))
	for code := range c.sim.codes {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// book holds a room on the website, as a guest arriving in chaosIn days.
func (c *chaosRun) book(slug, who string) booking.Booking {
	c.t.Helper()
	made, err := booking.Create(c.ctx, c.tx, booking.Request{
		RoomSlug: slug,
		Checkin:  civil.AddDays(civil.Today(), chaosIn),
		Checkout: civil.AddDays(civil.Today(), chaosOut),
		Guests:   2,
		Guest: booking.Guest{
			Name: who, Email: strings.ToLower(strings.ReplaceAll(who, " ", ".")) + "@example.com",
			Phone: "603-555-0100",
		},
		AcceptedPolicies: true,
	})
	if err != nil {
		c.t.Fatalf("holding %s: %v", slug, err)
	}
	c.sim.codes[made.Code] = true
	return made
}

// phoneBooking is the owner writing down a booking taken on the telephone,
// confirmed with its confirmation queued, as the console does it.
func (c *chaosRun) phoneBooking(slug string) booking.Booking {
	c.t.Helper()
	made, err := booking.Create(c.ctx, c.tx, booking.Request{
		RoomSlug: slug,
		Checkin:  civil.AddDays(civil.Today(), chaosIn),
		Checkout: civil.AddDays(civil.Today(), chaosOut),
		Guests:   2,
		Guest:    booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		Manual:   true, AcceptedPolicies: true,
		AfterCreate: func(ctx context.Context, q *db.Queries, code string) error {
			return payments.QueueConfirmation(ctx, q, code, 0, chaosOwner, nil)
		},
	})
	if err != nil {
		c.t.Fatalf("taking a phone booking: %v", err)
	}
	c.sim.codes[made.Code] = true
	return made
}

func (c *chaosRun) open(code string) payments.Opened {
	c.t.Helper()
	opened, err := payments.Open(c.ctx, c.q, c.sim, code)
	if err != nil {
		c.t.Fatalf("opening a payment for %s: %v", code, err)
	}
	return opened
}

// chargeDay runs the T-7 job as the server does, the day after this run's
// stays fell due: the day is brought to the stays, so the job's own noon rule
// finds them whatever time the suite runs.
func (c *chaosRun) chargeDay() {
	c.t.Helper()
	if _, err := c.tx.Exec(c.ctx, `
		UPDATE bookings SET balance_charge_at = $2
		WHERE code = ANY($1) AND balance_charge_at IS NOT NULL`,
		c.codes(), civil.AddDays(civil.Today(), -1)); err != nil {
		c.t.Fatalf("bringing the charge day forward: %v", err)
	}
	if err := payments.ChargeJob(c.q, c.tx, c.sim, chaosOwner)(c.ctx, nil); err != nil {
		// Other packages' committed stays can be due on the same day. They are
		// not this run's, and the pocket refuses to charge them; anything that
		// names one of this run's bookings is real.
		for _, code := range c.codes() {
			if strings.Contains(err.Error(), code) {
				c.t.Fatalf("the T-7 job failed for %s: %v", code, err)
			}
		}
	}
}

// lapse lets a booking's hold run out and the sweeper find it, past the
// payment grace period.
func (c *chaosRun) lapse(code string) {
	c.t.Helper()
	if _, err := c.tx.Exec(c.ctx, `
		UPDATE room_occupancy SET expires_at = now() - interval '1 minute'
		WHERE booking_id = (SELECT id FROM bookings WHERE code = $1) AND kind = 'hold'`, code); err != nil {
		c.t.Fatalf("lapsing the hold: %v", err)
	}
	if _, err := c.tx.Exec(c.ctx, `
		UPDATE bookings SET payment_started_at = now() - interval '1 day' WHERE code = $1`, code); err != nil {
		c.t.Fatalf("ageing the payment: %v", err)
	}
	if _, _, err := booking.Sweep(c.ctx, c.q); err != nil {
		c.t.Fatalf("sweeping: %v", err)
	}
}

// expect is where a path should leave one booking.
type expect struct {
	status string

	// paid is the gross the booking should show.
	paid int64

	// refunded is what should have gone back and stayed back; refundFailed
	// what went and came back.
	refunded, refundFailed int64

	// refundJobs is how many payment.refund jobs the path earns.
	refundJobs int

	// mail is every message for the booking, by template. Anything not
	// listed must not have been sent at all.
	mail map[string]int

	// push is the notifications to the inn's handsets, by tag.
	push map[string]int

	// flagged is whether the stay should carry the refused-balance flag.
	flagged bool

	// card is whether the T-7 charge has a saved card to use.
	card bool
}

// state is everything about a booking an invariant reads, so a late
// redelivery can be shown to change none of it.
type state struct {
	Status      string
	Paid        int64
	Flagged     bool
	Ledger      []string
	Mail        map[string]int
	Push        map[string]int
	RefundJobs  int
	Occupancy   int
	Card        string
	RefundedNet int64
	FailedNet   int64
}

func (c *chaosRun) read(code string) state {
	c.t.Helper()
	b, err := c.q.GetBookingForPayment(c.ctx, code)
	if err != nil {
		c.t.Fatalf("reading %s: %v", code, err)
	}
	s := state{
		Status: b.Status, Paid: b.AmountPaidCents, Flagged: b.BalanceChargeFailedAt.Valid,
		Mail: map[string]int{}, Push: map[string]int{},
	}

	rows, err := c.q.ListPaymentsForBooking(c.ctx, b.ID)
	if err != nil {
		c.t.Fatalf("reading the ledger: %v", err)
	}
	for _, r := range rows {
		s.Ledger = append(s.Ledger, fmt.Sprintf("%s %s %s %d of=%s", r.Kind, r.Status, r.StripeID, r.AmountCents, r.RefundOf))
		if r.Kind == payments.KindRefund {
			if r.Status == "succeeded" {
				s.RefundedNet += r.AmountCents
			} else {
				s.FailedNet += r.AmountCents
			}
		}
	}
	sort.Strings(s.Ledger)

	if err := c.tx.QueryRow(c.ctx, `
		SELECT coalesce(stripe_customer_id, '') || '/' || coalesce(stripe_payment_method_id, '')
		FROM bookings WHERE id = $1`, b.ID).Scan(&s.Card); err != nil {
		c.t.Fatalf("reading the card: %v", err)
	}

	jobs, err := c.tx.Query(c.ctx, `
		SELECT kind, coalesce(payload->>'template', ''), coalesce(payload->>'tag', ''), coalesce(payload->>'code', '')
		FROM jobs
		WHERE (kind = $1 AND payload::text LIKE '%' || $4 || '%')
		   OR (kind = $2 AND payload->>'tag' LIKE $4 || '%')
		   OR (kind = $3 AND payload->>'code' = $4)`,
		email.JobKind, push.JobKind, payments.RefundJobKind, code)
	if err != nil {
		c.t.Fatalf("reading the queue: %v", err)
	}
	for jobs.Next() {
		var kind, template, tag, jobCode string
		if err := jobs.Scan(&kind, &template, &tag, &jobCode); err != nil {
			c.t.Fatalf("reading a job: %v", err)
		}
		switch kind {
		case email.JobKind:
			s.Mail[template]++
		case push.JobKind:
			what := strings.TrimPrefix(tag, code+"-")
			if tag == code {
				what = "new"
			}
			s.Push[what]++
		case payments.RefundJobKind:
			s.RefundJobs++
		}
	}
	jobs.Close()

	if err := c.tx.QueryRow(c.ctx,
		`SELECT count(*) FROM room_occupancy WHERE booking_id = $1`, b.ID).Scan(&s.Occupancy); err != nil {
		c.t.Fatalf("reading the occupancy: %v", err)
	}
	return s
}

// check holds one booking to its path's expectation and to the invariants
// every path shares.
func (c *chaosRun) check(code string, want expect) {
	c.t.Helper()
	got := c.read(code)

	if got.Status != want.status {
		c.t.Errorf("%s: status %q, want %q", code, got.Status, want.status)
	}
	if got.Paid != want.paid {
		c.t.Errorf("%s: gross %d, want %d", code, got.Paid, want.paid)
	}
	if hasCard := got.Card != "/"; hasCard != want.card {
		c.t.Errorf("%s: saved card %q, want one saved: %v", code, got.Card, want.card)
	}
	if got.Flagged != want.flagged {
		c.t.Errorf("%s: refused-balance flag %v, want %v", code, got.Flagged, want.flagged)
	}
	if got.RefundedNet != want.refunded || got.FailedNet != want.refundFailed {
		c.t.Errorf("%s: refunded %d (failed %d), want %d (failed %d)",
			code, got.RefundedNet, got.FailedNet, want.refunded, want.refundFailed)
	}
	if got.RefundJobs != want.refundJobs {
		c.t.Errorf("%s: %d refund jobs queued, want %d", code, got.RefundJobs, want.refundJobs)
	}
	if !sameCounts(got.Mail, want.mail) {
		c.t.Errorf("%s: mail %v, want %v", code, got.Mail, want.mail)
	}
	if !sameCounts(got.Push, want.push) {
		c.t.Errorf("%s: pushes %v, want %v", code, got.Push, want.push)
	}

	// The ledger is what Stripe holds: every payment that succeeded there is a
	// succeeded row here at the amount received, and nothing else is; every
	// refund that is on its way or arrived is a succeeded refund row; every
	// one that came back is a failed one.
	held := c.held(code)
	ledger := map[string]int64{}
	refunds := map[string]int64{}
	failed := map[string]int64{}
	b, _ := c.q.GetBookingForPayment(c.ctx, code)
	rows, _ := c.q.ListPaymentsForBooking(c.ctx, b.ID)
	var sum int64
	for _, r := range rows {
		switch {
		case r.Kind != payments.KindRefund && r.Status == "succeeded":
			ledger[r.StripeID] += r.AmountCents
			sum += r.AmountCents
		case r.Kind == payments.KindRefund && r.Status == "succeeded":
			refunds[r.StripeID] += r.AmountCents
		case r.Kind == payments.KindRefund:
			failed[r.StripeID] += r.AmountCents
		}
	}
	if !reflect.DeepEqual(nonEmpty(ledger), nonEmpty(held.charges)) {
		c.t.Errorf("%s: the ledger's payments %v are not what Stripe took %v", code, ledger, held.charges)
	}
	if sum != got.Paid {
		c.t.Errorf("%s: the gross %d is not the ledger's %d", code, got.Paid, sum)
	}
	if !reflect.DeepEqual(nonEmpty(refunds), nonEmpty(held.refundsLive)) {
		c.t.Errorf("%s: the ledger's refunds %v are not what Stripe is returning %v", code, refunds, held.refundsLive)
	}
	if !reflect.DeepEqual(nonEmpty(failed), nonEmpty(held.refundsFailed)) {
		c.t.Errorf("%s: the ledger's failed refunds %v are not Stripe's %v", code, failed, held.refundsFailed)
	}

	// A confirmed stay owns its room as a booking, never a hold; anything else
	// owns nothing.
	switch got.Status {
	case booking.StatusConfirmed:
		var holds int
		_ = c.tx.QueryRow(c.ctx, `SELECT count(*) FROM room_occupancy WHERE booking_id = $1 AND kind <> 'booking'`, b.ID).Scan(&holds)
		if got.Occupancy == 0 || holds > 0 {
			c.t.Errorf("%s: confirmed with %d occupancy rows, %d of them not a booking", code, got.Occupancy, holds)
		}
	case booking.StatusCancelled, booking.StatusExpired:
		if got.Occupancy != 0 {
			c.t.Errorf("%s: %s and still holding %d nights", code, got.Status, got.Occupancy)
		}
	}
}

// noDoubleOccupancy is the one that matters most: no two stays going ahead
// share a room on a night, whatever their occupancy rows say.
func (c *chaosRun) noDoubleOccupancy() {
	c.t.Helper()
	var clashes int
	if err := c.tx.QueryRow(c.ctx, `
		SELECT count(*)
		FROM booking_rooms a
		JOIN bookings ab ON ab.id = a.booking_id
		JOIN booking_rooms b ON b.room_id = a.room_id AND b.booking_id > a.booking_id
		JOIN bookings bb ON bb.id = b.booking_id
		WHERE ab.status = 'confirmed' AND bb.status = 'confirmed'
		  AND daterange(a.checkin, a.checkout, '[)') && daterange(b.checkin, b.checkout, '[)')
		  AND a.checkin >= $1 AND a.checkin < $2`,
		civil.AddDays(civil.Today(), chaosIn-1), civil.AddDays(civil.Today(), chaosOut+1)).Scan(&clashes); err != nil {
		c.t.Fatalf("looking for double occupancy: %v", err)
	}
	if clashes > 0 {
		c.t.Errorf("%d pairs of confirmed stays share a room on the same night", clashes)
	}
}

func sameCounts(got, want map[string]int) bool {
	return reflect.DeepEqual(nonEmptyInt(got), nonEmptyInt(want))
}

func nonEmpty(m map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for k, v := range m {
		if v != 0 {
			out[k] = v
		}
	}
	return out
}

func nonEmptyInt(m map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range m {
		if v != 0 {
			out[k] = v
		}
	}
	return out
}

// path is one way money moves, scripted. It returns where each of its
// bookings should end up.
type path struct {
	name   string
	script func(c *chaosRun) map[string]expect
}

func TestStripeChaos(t *testing.T) {
	pool := testdb.Connect(t)
	// Rolled back, and still Exclusive: lapse runs the sweeper and chargeDay
	// the T-7 job, and both are statements over the whole database. Inside
	// this run's transaction they lock other packages' committed rows (the
	// payments chaos test's lapsed holds and due balances) until it rolls
	// back, and then claim a room under its advisory lock, which is a
	// deadlock with that test whenever the two overlap.
	testdb.Exclusive(t, pool)

	maxOrders := 24
	if os.Getenv("BEALHOUSE_CHAOS_FULL") != "" {
		maxOrders = 720
	}

	for _, p := range chaosPaths() {
		t.Run(p.name, func(t *testing.T) {
			// A first run to learn how many events each step sends, which
			// decides how many runs it takes to see every order of them.
			sizes := runPath(t, pool, p, 0, false, false)
			orders := 1
			for _, n := range sizes {
				f := 1
				for i := 2; i <= n; i++ {
					f *= i
				}
				orders = max(orders, f)
			}
			orders = min(orders, maxOrders)
			t.Logf("steps %v: %d orders", sizes, orders)

			for run := 1; run < orders; run++ {
				runPath(t, pool, p, run, false, false)
				if t.Failed() {
					t.Fatalf("failed on order %d", run)
				}
			}
			// And each event twice, in a spread of orders.
			for run := 0; run < orders; run += max(1, orders/6) {
				runPath(t, pool, p, run, true, false)
				if t.Failed() {
					t.Fatalf("failed on order %d with every event delivered twice", run)
				}
			}
			// And with no webhook at all, on an even and an odd run (raceTheCaller).
			for run := range 2 {
				runPath(t, pool, p, run, false, true)
				if t.Failed() {
					t.Fatalf("failed on run %d with the webhook dead", run)
				}
			}
		})
	}
}

// newChaosRun is one run by itself, for a story told as its own test rather
// than as a path delivered in every order.
func newChaosRun(t *testing.T) *chaosRun {
	t.Helper()
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	tx := testdb.Tx(t, pool)
	c := &chaosRun{
		t: t, ctx: context.Background(), tx: tx, q: db.New(tx), sim: newPocket(t),
		ignored: map[string]int{},
	}
	c.held = c.sim.held
	return c
}

// runPath runs one path in one order and checks it, and returns how many
// events each step sent.
func runPath(t *testing.T, pool interface {
	Begin(context.Context) (pgx.Tx, error)
}, p path, run int, twice, dead bool) []int {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("beginning: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	c := &chaosRun{
		t: t, ctx: ctx, tx: tx, q: db.New(tx), sim: newPocket(t),
		run: run, twice: twice, dead: dead, ignored: map[string]int{},
	}
	c.held = c.sim.held
	want := p.script(c)
	c.flush()
	c.drain()

	codes := make([]string, 0, len(want))
	for code := range want {
		codes = append(codes, code)
	}
	sort.Strings(codes)

	before := map[string]state{}
	for _, code := range codes {
		c.check(code, want[code])
		before[code] = c.read(code)
	}
	c.noDoubleOccupancy()

	// Late: everything Stripe ever sent, again, after all of it happened, in
	// reverse. Redelivery is Stripe's right at any time, and it must be
	// nothing but a no-op.
	late := append([]pEvent(nil), c.delivered...)
	for i, j := 0, len(late)-1; i < j; i, j = i+1, j-1 {
		late[i], late[j] = late[j], late[i]
	}
	shuffled := append([]pEvent(nil), late...)
	rand.New(rand.NewPCG(uint64(run), 7)).Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})
	c.twice, c.dead = false, false
	c.deliverAll(late)
	c.deliverAll(shuffled)
	c.drain()
	c.catchUp()
	c.runJobs()

	for _, code := range codes {
		if after := c.read(code); !reflect.DeepEqual(after, before[code]) {
			t.Errorf("%s: a late redelivery changed the booking:\nbefore %+v\nafter  %+v", code, before[code], after)
		}
	}
	if t.Failed() {
		t.Logf("order %d, twice=%v, webhook dead=%v; delivered: %s", run, twice, dead, eventTypes(c.delivered))
	}
	return c.steps
}

func eventTypes(evs []pEvent) string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return strings.Join(out, ", ")
}
