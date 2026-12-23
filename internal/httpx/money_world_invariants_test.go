package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stripe/stripe-go/v86/webhook"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/jobs"
	"bealhouse/internal/payments"
	"bealhouse/internal/push"
)

// world is the real code running against a real Postgres, with the till
// playing Stripe and the reference books beside it. Every operation goes in
// through the way in that production uses: the guest's and Stripe's HTTP
// handlers, the console's operations, the job runner and the T-7 job.
//
// It lives in one transaction that is never committed. Each of the code's own
// transactions is a savepoint in it, so one world can be split at any point
// (fork) to try every next step from the same place.
//
// Time passes by moving the stays: a day going by takes a day off every date
// the bookings hold, and today stays today. So everything that reads the
// clock, in Go or in Postgres, agrees about it.
type world struct {
	ctx   context.Context
	db    database
	till  *standIn
	books *books

	// gateway is the till, as the application reaches it.
	gateway payments.Gateway

	dead    bool // the server lost power; nothing it does next takes effect
	commits int  // transactions committed during this operation
	diesAt  int  // lose power right after this many commits; 0 never

	midway string // a violation found while the application was running

	lastJob int64 // the newest refund job already matched to its promise

	compared map[string]string // each booking's books when last compared

	trace []step

	// give remembers the last goodwill refund asked for, to press it twice.
	give struct {
		who          int
		cents, shown int64
		name         string
	}
	givings int

	// deaf is Stripe's deliveries no longer reaching the inn: all it hears is
	// what it goes and asks for.
	deaf bool

	struck bool // what a step meant to go wrong did
}

// database is a transaction, or the pool.
type database interface {
	db.DBTX
	Begin(context.Context) (pgx.Tx, error)
}

// broken is a violated invariant.
type broken struct{ what string }

func (w *world) fail(format string, args ...any) {
	panic(broken{fmt.Sprintf(format, args...)})
}

func (w *world) must(err error) {
	if err != nil {
		panic(fmt.Errorf("the harness itself failed after %s: %w", traced(w.trace), err))
	}
}

// ---------------------------------------------------------------------------
// The database the code under test sees
// ---------------------------------------------------------------------------

var errPower = errors.New("the server has lost power")

// store is the database, until the power goes.
type store struct{ w *world }

func (s store) Begin(ctx context.Context) (pgx.Tx, error) {
	if s.w.dead {
		return nil, errPower
	}
	tx, err := s.w.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: tx, w: s.w}, nil
}

func (s store) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if s.w.dead {
		return pgconn.CommandTag{}, errPower
	}
	return s.w.db.Exec(ctx, sql, args...)
}

func (s store) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.w.dead {
		return nil, errPower
	}
	return s.w.db.Query(ctx, sql, args...)
}

func (s store) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.w.dead {
		return deadRow{}
	}
	return s.w.db.QueryRow(ctx, sql, args...)
}

type deadRow struct{}

func (deadRow) Scan(...any) error { return errPower }

type storeTx struct {
	pgx.Tx
	w *world
}

func (t *storeTx) Commit(ctx context.Context) error {
	if err := t.Tx.Commit(ctx); err != nil {
		return err
	}
	t.w.commits++
	if t.w.commits == t.w.diesAt {
		t.w.dead = true
	}
	return nil
}

// fork is this world at a savepoint, to be thrown away or kept.
func (w *world) fork() *world {
	tx, err := w.db.Begin(w.ctx)
	w.must(err)
	out := &world{
		ctx: w.ctx, db: tx, till: w.till.clone(), books: w.books.clone(),
		lastJob: w.lastJob, compared: maps.Clone(w.compared), trace: slices.Clone(w.trace), give: w.give, givings: w.givings,
		deaf: w.deaf,
	}
	out.gateway = out.till
	out.till.powerCut = func() { out.dead = true }
	return out
}

func (w *world) rollback() { w.must(w.db.(pgx.Tx).Rollback(w.ctx)) }
func (w *world) keep()     { w.must(w.db.(pgx.Tx).Commit(w.ctx)) }

// ---------------------------------------------------------------------------
// The ways in
// ---------------------------------------------------------------------------

const worldOwner = "owner@invariants.example"

var worldLinks = booking.NewLinks("the invariants' own signing secret")

// web is the routes a guest and Stripe reach, built as NewRouter builds them.
// The only place this suite touches this package's unexported names.
func (w *world) web(method, path string, body []byte, header map[string]string) *httptest.ResponseRecorder {
	s := store{w}
	q := db.New(s)
	r := chi.NewRouter()
	r.Post("/webhooks/stripe", stripeWebhook(s, hookSecret, letterhead{ownerEmail: worldOwner}))
	r.Post("/api/bookings/{code}/payment-intent", createPaymentIntent(q, w.gateway, "pk_test", worldLinks))
	r.Get("/api/bookings/{code}/manage", manageBooking(q, worldLinks))
	r.Post("/api/bookings/{code}/cancel", cancelBooking(s, worldLinks))

	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func (w *world) desk() *console.Ops {
	return console.New(store{w}, nil, console.Letterhead{OwnerEmail: worldOwner},
		console.Processor{Gateway: w.gateway, PublishableKey: "pk_test"})
}

func inAYear() time.Time { return time.Now().AddDate(1, 0, 0) }

// deliver posts event i as Stripe does and answers what the inn said.
func (w *world) deliver(e tillEvent) int {
	stamp := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload: e.body, Secret: hookSecret, Timestamp: time.Now(),
	}).Header
	return w.web(http.MethodPost, "/webhooks/stripe", e.body, map[string]string{"Stripe-Signature": stamp}).Code
}

// post delivers event i, checks the answer, and tells the books what the inn
// has now heard. It reports whether the event was taken.
func (w *world) post(i int) bool {
	e := w.till.events[i]
	a := w.books.byCode(e.Code)

	recorded := w.recorded(a, e)
	code := w.deliver(e)
	if e.cameBack() && !w.till.byHand(e) && !recorded {
		// Reported before the job wrote the refund down. It has to be asked
		// for again, or nobody ever learns the money came back.
		if code < 500 {
			w.fail("I8: a refund that came back was answered %d before it was on the books, so it is never reported again", code)
		}
		return false
	}
	if code != http.StatusOK {
		w.fail("I9: %s for %s was answered %d, so Stripe gives up on it in the end", e.Type, a.name, code)
	}
	if e.Took {
		return true
	}
	if !recorded {
		// Money given back from a payment the inn has not heard of. There is
		// nothing to put it down against, and Stripe will not say it again.
		w.till.events[i].Missed = true
		return true
	}
	w.means(i, a)
	w.recount()
	return true
}

// cameBack is an event about a refund that did not reach the guest.
func (e tillEvent) cameBack() bool { return e.Type == evReturned || e.Type == evUndone }

// byHand is whether an event is about a refund made in Stripe's dashboard.
func (s *standIn) byHand(e tillEvent) bool {
	return (e.cameBack() || e.Type == evByHand) && s.refund(e.Object).Request == ""
}

// recorded is whether the inn has on its books what an event is about, for the
// events that mean nothing to it until it does.
func (w *world) recorded(a *account, e tillEvent) bool {
	switch {
	case w.till.byHand(e):
		from := w.till.refund(e.Object).Payment
		return slices.ContainsFunc(a.taken, func(t taken) bool { return t.payment == from })
	case e.cameBack():
		return w.refundRows(a)[e.Object] != ""
	}
	return true
}

// read is the server asking Stripe for everything it has said, which it does
// every minute. It reports whether any of it was news.
func (w *world) read() bool {
	written := map[int]bool{}
	for i, e := range w.till.events {
		if !e.Took && e.cameBack() && !w.till.byHand(e) {
			written[i] = w.recorded(w.books.byCode(e.Code), e)
		}
	}
	if err := NewMissedEvents(db.New(store{w}), store{w}, listed(w.till.events), worldOwner, nil, "").CatchUp(w.ctx); err != nil {
		w.fail("I9: reading Stripe's list failed: %v", err)
	}
	news := false
	for i, e := range w.till.events {
		a := w.books.byCode(e.Code)
		if known, asked := written[i]; e.Took || asked && !known || !asked && !w.recorded(a, e) {
			continue
		}
		news = true
		w.means(i, a)
	}
	w.recount()
	return news
}

// means tells the books what one event the inn has just taken means.
func (w *world) means(i int, a *account) {
	e := w.till.events[i]
	w.till.events[i].Took = true
	switch e.Type {
	case evPaid:
		w.books.take(a, e.Object, w.till.payment(e.Object).Cents)
	case evRefused, evStopped:
		// A refused T-7 charge. A debit's is heard of here and nowhere else, so
		// the stay has to be flagged now; a card's is also the answer the job
		// gets, and either of them may be the one to flag it.
		if p := w.till.payment(e.Object); p.OffSession && a.status == "confirmed" && a.gross() < a.total {
			a.refused = a.refused || a.debit || w.flagged(a)
			a.debit = false
		}
	case evByHand:
		if _, heard := a.byHand[e.Object]; !heard {
			a.heardByHand(e.Object, w.till.refund(e.Object).Cents)
		}
	case evReturned, evUndone:
		if w.till.byHand(e) {
			a.heardByHand(e.Object, 0)
		}
	}
}

// flagged is whether the database has a stay down as refused at T-7.
func (w *world) flagged(a *account) (yes bool) {
	w.must(w.db.QueryRow(w.ctx, `SELECT balance_charge_failed_at IS NOT NULL FROM bookings WHERE code = $1`, a.code).Scan(&yes))
	return yes
}

// ---------------------------------------------------------------------------
// Operations
// ---------------------------------------------------------------------------

// step is one operation: a verb, which booking, a number that means what the
// verb says, and what goes wrong during it.
type step struct {
	verb string
	who  int
	n    int
	bad  trouble
	at   int
}

func (s step) String() string {
	out := s.verb
	switch s.verb {
	case "event", "event again", "event twin", "refund job", "refund arrives", "refund comes back", "refund undone":
		out += fmt.Sprintf(" #%d", s.n+1)
	case "T-7 job":
		out += [...]string{", cards pay", ", cards refuse", ", debits start"}[s.n]
	case "days pass":
		out = fmt.Sprintf("%d days pass", s.n)
	case "goodwill":
		out += " " + string(rune('A'+s.who)) + [...]string{" a cent", " half", " all", " a cent too much"}[s.n]
	case "goodwill again", "prices change", "everything settles", "Stripe's list is read", "the webhook goes dead":
	default:
		out += " " + string(rune('A'+s.who))
		if s.n > 0 {
			out += fmt.Sprintf(" #%d", s.n+1)
		}
	}
	if s.bad != noTrouble {
		out += fmt.Sprintf(" (%s, number %d)", [...]string{"", "request lost", "answer lost", "power cut after the call",
			"event before the answer", "guest cancels meanwhile", "the other guests cancel meanwhile", "bank refuses meanwhile",
			"given back by hand meanwhile", "given back by hand meanwhile, and heard of", "refund by hand undone, then answer lost",
			"power cut after the commit"}[s.bad], s.at+1)
	}
	return out
}

func traced(steps []step) string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.String()
	}
	return strings.Join(out, "; ")
}

// do runs one step, or reports false when it makes no sense from here. Every
// step ends by comparing the database with the books.
func (w *world) do(s step) bool {
	w.dead, w.commits, w.diesAt = false, 0, 0
	w.till.calls, w.till.trouble, w.till.troubleAt = nil, s.bad, s.at
	w.till.during, w.till.before, w.struck = nil, nil, false
	w.till.powerCut = func() { w.dead = true }
	if s.bad == diesAfterCommit {
		w.till.trouble, w.diesAt = noTrouble, s.at+1
	}
	w.trace = append(w.trace, s)

	did := w.act(s) && w.wentWrong(s)
	if w.midway != "" {
		panic(broken{w.midway})
	}
	w.dead, w.diesAt, w.till.trouble = false, 0, noTrouble
	if !did {
		w.trace = w.trace[:len(w.trace)-1]
		return false
	}
	w.matchJobs()
	w.compare()
	return true
}

// wentWrong reports whether what was meant to go wrong had the chance to: a
// step with a fourth call lost, in a job that makes one, is not a step.
func (w *world) wentWrong(s step) bool {
	switch s.bad {
	case noTrouble:
		return true
	case diesAfterCommit:
		return w.dead
	case handFirst, handHeard, undoneThenLost:
		return w.struck
	}
	return s.at < len(w.till.calls)
}

func (w *world) act(s step) bool {
	if s.who >= len(w.books.stays) {
		return false
	}
	var a *account
	if s.who >= 0 {
		a = w.books.stays[s.who]
	}
	switch s.verb {
	case "open":
		return w.open(a, false)
	case "key in":
		return w.open(a, true)
	case "pay", "refuse":
		return w.pay(a, s.n, s.verb == "pay")
	case "event":
		if w.deaf || s.n >= len(w.till.events) || w.till.events[s.n].Took || w.till.events[s.n].Missed {
			return false
		}
		w.post(s.n)
		return true
	case "Stripe's list is read":
		return w.read()
	case "the webhook goes dead":
		if w.deaf {
			return false
		}
		w.deaf = true
		return true
	case "event again":
		if w.deaf || s.n >= len(w.till.events) || !w.till.events[s.n].Took {
			return false
		}
		w.post(s.n)
		return true
	case "event twin":
		return w.twin(s.n)
	case "hold runs out":
		return w.lapse(a, true)
	case "hold runs out mid-payment":
		return w.lapse(a, false)
	case "phone booking":
		return w.rival(a)
	case "T-7 job":
		return w.t7(cardMood(s.n))
	case "debit clears", "debit bounces":
		return w.debit(a, s.verb == "debit clears")
	case "days pass":
		return w.days(s.n)
	case "guest cancels":
		return w.look(a) && w.press(a)
	case "guest looks":
		return w.look(a)
	case "guest presses":
		return w.press(a)
	case "owner cancels":
		return w.ownerCancels(a)
	case "goodwill":
		return w.goodwill(s.who, s.n)
	case "goodwill again":
		return w.goodwillAgain()
	case "given by hand":
		return w.giveByHand(a, s.n)
	case "refund job":
		return w.refundJob(s.n)
	case "refund arrives", "refund comes back", "refund undone":
		return w.bank(s.n, s.verb)
	case "form is cancelled in Stripe":
		return w.stopForm(a, s.n)
	case "debit is cancelled in Stripe":
		return w.stopDebit(a)
	case "dispute":
		return w.dispute(a, s.n)
	case "dispute won":
		return w.disputesWon()
	case "prices change":
		w.reprice(int64(s.n))
		return true
	}
	panic("no such step: " + s.verb)
}

// priced is how many nights from today have the price sell sets.
const priced = 45

// sell sets what the room costs a night and what the tax and the cut are.
func (w *world) sell(nightly, taxRate, keeps int64) {
	w.books.keeps = keeps
	_, err := w.db.Exec(w.ctx, `UPDATE rate_calendar SET price_cents = $1, min_stay = 1
		WHERE date >= $2::date AND date < $2::date + $3::int AND room_id IN (SELECT id FROM rooms WHERE slug IN ($4, $5))`,
		nightly, civil.Today(), priced, roomSold, nextDoor)
	w.must(err)
	_, err = w.db.Exec(w.ctx, `UPDATE settings SET default_min_stay = 1,
		tax_rate = $1::bigint / 100000.0, refund_processing_rate = $2::bigint / 100000.0`, taxRate, keeps)
	w.must(err)
}

// reprice is the owner changing the rates and the tax, which is nothing to do
// with anybody who has already booked.
func (w *world) reprice(nightly int64) {
	w.sell(nightly, 12_345, w.books.keeps)
	w.books.repriced = true
}

// book is a guest holding a room, or the owner writing down a phone booking.
func (w *world) book(room string, arrives, nights int, phone bool) *account {
	in, out := civil.AddDays(civil.Today(), arrives), civil.AddDays(civil.Today(), arrives+nights)
	name := string(rune('A' + len(w.books.stays)))
	free := !w.books.roomGone(&account{room: room, arrives: arrives, nights: nights})

	var made booking.Booking
	var err error
	if phone {
		made, err = w.desk().CreateBooking(w.ctx, console.ManualBooking{
			RoomSlug: room, Checkin: in.Format(time.DateOnly), Checkout: out.Format(time.DateOnly), Guests: 1,
			Name: "Guest " + name, Email: "guest" + name + "@invariants.example", Phone: "603-555-0100",
		})
	} else {
		made, err = booking.Create(w.ctx, store{w}, booking.Request{
			RoomSlug: room, Checkin: in, Checkout: out, Guests: 1, AcceptedPolicies: true,
			Guest: booking.Guest{Name: "Guest " + name, Email: "guest" + name + "@invariants.example", Phone: "603-555-0100"},
		})
	}
	if (err == nil) != free {
		w.fail("I7: booking %s for day %d+%d: room free %v, but the answer was %v", room, arrives, nights, free, err)
	}
	if err != nil {
		return nil
	}

	var base, scaled int64
	w.must(w.db.QueryRow(w.ctx, `SELECT (SELECT sum(price_cents) FROM rate_calendar c JOIN rooms r ON r.id = c.room_id
		WHERE r.slug = $1 AND c.date >= $2 AND c.date < $3), (tax_rate * 100000)::bigint FROM settings`, room, in, out).Scan(&base, &scaled))
	a := &account{
		name: name, code: made.Code, room: room, phone: phone,
		total:   base + (2*base*scaled+100_000)/200_000,
		arrives: arrives, nights: nights, allAtBooking: !phone && arrives < 8,
		status: "pending", holds: true, quoted: -1,
	}
	a.deposit = (a.total + 1) / 2
	if phone {
		a.status = "confirmed"
	}
	if made.Quote.TotalCents != a.total || made.Quote.DepositCents != a.deposit ||
		made.Quote.DepositCents+made.Quote.BalanceCents != made.Quote.TotalCents {
		w.fail("I1: %d nights, %d in all, came to %+v, want total %d and deposit %d", nights, base, made.Quote, a.total, a.deposit)
	}
	w.books.stays = append(w.books.stays, a)
	w.till.known[made.Code] = true
	return a
}

// rival is the owner giving a room to somebody on the telephone for the same
// nights, whoever had it before.
func (w *world) rival(a *account) bool {
	if a.arrives < 0 || len(w.books.stays) >= 4 {
		return false
	}
	return w.book(a.room, a.arrives, a.nights, true) != nil
}

// open is the guest's pay page, or the owner about to key a card in.
func (w *world) open(a *account, keyedIn bool) bool {
	want := w.books.toPay(a)
	if keyedIn && a.status != "confirmed" {
		want = 0
	}
	before, first := len(w.till.payments), !a.opened
	var got int64 // zero when refused
	if keyedIn {
		card, err := w.desk().CollectByCard(w.ctx, a.code)
		if err == nil {
			got = max(card.AmountCents, 1)
		}
	} else {
		rec := w.web(http.MethodPost, "/api/bookings/"+a.code+"/payment-intent?t="+worldLinks.SignPay(a.code, inAYear()), nil, nil)
		switch rec.Code {
		case http.StatusCreated:
			var opened struct{ AmountCents int64 }
			w.must(json.Unmarshal(rec.Body.Bytes(), &opened))
			got = max(opened.AmountCents, 1)
		case http.StatusConflict:
		default:
			w.fail("I9: opening a payment for %s answered %d %s", a.name, rec.Code, rec.Body)
		}
	}
	if got != want {
		w.fail("I1: %s was asked for %d, and owes %d now", a.name, got, want)
	}
	if want > 0 {
		a.opened = true
	}
	return want > 0 && (first || len(w.till.payments) > before)
}

// open payments of one booking, oldest first.
func (w *world) forms(a *account) []string {
	var out []string
	for _, p := range w.till.payments {
		if p.Code == a.code && !p.OffSession && (p.State == "open" || p.State == "refused") {
			out = append(out, p.ID)
		}
	}
	return out
}

func (w *world) pay(a *account, n int, goesThrough bool) bool {
	forms := w.forms(a)
	if n >= len(forms) || (!goesThrough && w.till.payment(forms[n]).State == "refused") {
		return false
	}
	w.till.pay(forms[n], goesThrough)
	return true
}

// twin is Stripe reporting something it has already reported as a new event.
func (w *world) twin(n int) bool {
	if w.deaf || n >= len(w.till.events) || !w.till.events[n].Took {
		return false
	}
	e := w.till.events[n]
	id := fmt.Sprintf("%s_twin%d", e.ID, len(w.trace))
	e.body = bytes.Replace(e.body, []byte(e.ID), []byte(id), 1)
	if code := w.deliver(e); code != http.StatusOK {
		w.fail("I9: a second report of %s was answered %d", e.Type, code)
	}
	return true
}

// lapse is the hold running out and the sweeper finding it: with the guest
// long gone, or still somewhere inside a payment they opened.
func (w *world) lapse(a *account, gone bool) bool {
	if a.status != "pending" || (!gone && !(a.opened && a.holds)) {
		return false
	}
	_, err := w.db.Exec(w.ctx, `UPDATE room_occupancy SET expires_at = now() - interval '1 minute'
		WHERE kind = 'hold' AND booking_id = (SELECT id FROM bookings WHERE code = $1)`, a.code)
	w.must(err)
	if gone {
		_, err = w.db.Exec(w.ctx, `UPDATE bookings SET payment_started_at = payment_started_at - interval '1 day' WHERE code = $1`, a.code)
		w.must(err)
		a.lapse()
	} else {
		a.holds = false
	}
	return w.sweep()
}

func (w *world) sweep() bool {
	if _, _, err := booking.Sweep(w.ctx, db.New(store{w})); err != nil {
		w.fail("I9: the sweeper failed: %v", err)
	}
	return true
}

// t7 is the scheduled balance charge, with every saved card in one mood.
func (w *world) t7(mood cardMood) bool {
	due := map[string]bool{}
	for _, a := range w.books.stays {
		due[a.code] = a.dueAtT7()
	}
	w.till.saved = mood
	// What the server has heard so far, told to the books in the order it was.
	heard := 0
	hear := func() {
		for ; heard < len(w.till.calls); heard++ {
			c := w.till.calls[heard]
			a := w.books.byCode(c.Code)
			var no *payments.Declined
			switch {
			case c.Died || errors.Is(c.Heard, errLine):
			case c.Heard == nil:
				w.books.take(a, c.ID, c.Cents)
			case errors.As(c.Heard, &no):
				a.refused = a.status == "confirmed" && a.gross() < a.total
			case errors.Is(c.Heard, payments.ErrProcessing):
				a.debit = true
			}
		}
	}
	w.till.before = func(c tillCall, bad trouble) {
		hear()
		w.midCall(func() {
			a := w.books.byCode(c.Code)
			if !a.dueAtT7() {
				w.fail("I7: the T-7 job charged %s, which is %s and owes %d", a.name, a.status, a.total-a.gross())
			}
			if c.Cents != a.total-a.gross() {
				w.fail("I7: the T-7 job charged %s %d, and it owed %d", a.name, c.Cents, a.total-a.gross())
			}
			for _, o := range w.books.stays {
				if bad == cancelFirst && o == a || bad == othersCancel && o != a {
					w.cancelAnyhow(o)
				}
			}
		})
	}
	w.till.during = func(tillCall) { w.midCall(func() { w.postAll() }) }

	_, err := payments.ChargeBalances(w.ctx, db.New(store{w}), store{w}, w.gateway, civil.Today())
	hear()
	for _, a := range w.books.stays {
		if !due[a.code] || w.dead {
			continue
		}
		if err != nil && strings.Contains(err.Error(), a.code) && w.till.trouble == noTrouble {
			w.fail("I7: the T-7 job failed for %s: %v", a.name, err)
		}
		asked := slices.ContainsFunc(w.till.calls, func(c tillCall) bool { return c.Code == a.code })
		if !asked && a.status == "confirmed" {
			w.fail("I7: the balance of %s was due and the T-7 job never asked for it", a.name)
		}
	}
	w.till.before, w.till.during = nil, nil
	return true
}

// midCall runs something else while the server waits for the processor, and
// puts the call's own bookkeeping back. A violation found in the middle is kept
// for do to report: the application is on the stack here, and the job runner
// turns a panic into a failed job.
func (w *world) midCall(fn func()) {
	calls, wrong, at := w.till.calls, w.till.trouble, w.till.troubleAt
	w.till.trouble = noTrouble
	if what := attempt(fn); what != "" && w.midway == "" {
		w.midway = what
	}
	w.till.calls, w.till.trouble, w.till.troubleAt = calls, wrong, at
}

// stopForm is a payment nobody has made yet cancelled in Stripe's dashboard.
func (w *world) stopForm(a *account, n int) bool {
	forms := w.forms(a)
	if n >= len(forms) {
		return false
	}
	w.till.stop(w.till.payment(forms[n]))
	return true
}

func (w *world) stopDebit(a *account) bool {
	for i := range w.till.payments {
		if p := &w.till.payments[i]; p.Code == a.code && p.State == "settling" {
			w.till.stop(p)
			return true
		}
	}
	return false
}

// dispute is the guest's bank asking for one of their payments back, which
// stops every refund of it until the inn has won.
func (w *world) dispute(a *account, n int) bool {
	paid := w.paid(a)
	if n >= len(paid) || slices.ContainsFunc(w.till.payments, func(p tillPayment) bool { return p.Disputed }) {
		return false
	}
	w.till.payment(paid[n]).Disputed = true
	return true
}

func (w *world) disputesWon() (any bool) {
	for i := range w.till.payments {
		any = any || w.till.payments[i].Disputed
		w.till.payments[i].Disputed = false
	}
	return any
}

// paid is the payments of one booking that went through, oldest first, whether
// the inn has heard of them or not.
func (w *world) paid(a *account) []string {
	var out []string
	for _, p := range w.till.payments {
		if p.Code == a.code && p.State == "paid" {
			out = append(out, p.ID)
		}
	}
	return out
}

func (w *world) debit(a *account, clears bool) bool {
	for i := range w.till.payments {
		if p := &w.till.payments[i]; p.Code == a.code && p.State == "settling" {
			w.till.settleDebit(p, clears)
			return true
		}
	}
	return false
}

// look is the guest opening their booking, which shows what cancelling returns.
func (w *world) look(a *account) bool {
	rec := w.web(http.MethodGet, "/api/bookings/"+a.code+"/manage?t="+worldLinks.Sign(a.code, inAYear()), nil, nil)
	if rec.Code != http.StatusOK {
		w.fail("I9: the manage page of %s answered %d", a.name, rec.Code)
	}
	var page struct {
		Cancellable bool
		Refund      struct{ PaidCents, AlreadyRefundedCents, RetainedCents, RefundCents int64 }
	}
	w.must(json.Unmarshal(rec.Body.Bytes(), &page))
	can := a.status == "confirmed" && a.arrives > 0
	if page.Cancellable != can {
		w.fail("I5: %s can be cancelled: %v, and the page says %v", a.name, can, page.Cancellable)
	}
	if !can {
		return false
	}
	if want := w.books.cancelling(a); page.Refund.RefundCents != want {
		w.fail("I5: %s is shown %d back for cancelling, and the policy says %d", a.name, page.Refund.RefundCents, want)
	}
	// Money promised, and then given back by hand as well, is on the page twice
	// until the job that promised it finds out.
	twice := a.handed() > 0 && page.Refund.AlreadyRefundedCents > page.Refund.PaidCents
	if r := page.Refund; !twice && r.PaidCents-r.AlreadyRefundedCents-r.RetainedCents != r.RefundCents || r.PaidCents != a.gross() {
		w.fail("I5: the lines %s is shown do not add up: %+v", a.name, r)
	}
	a.quoted = page.Refund.RefundCents
	return true
}

// press is the cancel button under the figure they last saw. If the figure has
// moved since, nothing may happen.
func (w *world) press(a *account) bool {
	if a.quoted < 0 {
		return false
	}
	shown := a.quoted
	a.quoted = -1
	rec := w.web(http.MethodPost, "/api/bookings/"+a.code+"/cancel?t="+worldLinks.Sign(a.code, inAYear()),
		fmt.Appendf(nil, `{"refundCents":%d}`, shown), nil)
	want := http.StatusConflict
	if a.status == "confirmed" && a.arrives > 0 && w.books.cancelling(a) == shown {
		want = http.StatusOK
	}
	if rec.Code != want {
		w.fail("I5: cancelling %s after being shown %d answered %d %s, want %d", a.name, shown, rec.Code, rec.Body, want)
	}
	if want == http.StatusOK {
		w.books.cancel(a)
	}
	return true
}

// cancelAnyhow is a cancellation from inside another operation.
func (w *world) cancelAnyhow(a *account) {
	if w.look(a) {
		w.press(a)
	}
}

func (w *world) ownerCancels(a *account) bool {
	if a.status == "pending" {
		return false
	}
	shown := w.books.cancelling(a)
	_, err := w.desk().Cancel(w.ctx, a.code, civil.Today(), &shown)
	can := a.status == "confirmed" && a.arrives > 0
	if (err == nil) != can {
		w.fail("I5: the owner cancelling %s (%s, arriving in %d days) answered %v", a.name, a.status, a.arrives, err)
	}
	if can {
		w.books.cancel(a)
	}
	return can
}

// goodwill is the owner sending money back without cancelling: one cent, half
// of what is held, all of it, or a cent more than there is.
func (w *world) goodwill(who, n int) bool {
	a := w.books.stays[who]
	held := a.held()
	cents := [...]int64{1, held / 2, held, held + 1}[n]
	if held <= 0 || cents <= 0 {
		return false
	}
	w.givings++
	w.give.who, w.give.cents, w.give.shown = who, cents, held
	w.give.name = fmt.Sprintf("press-%s-%04d", a.name, w.givings)
	err := w.desk().RefundAsShown(w.ctx, a.code, cents, w.give.name, &held)
	if (err == nil) != (cents <= held) {
		w.fail("I3: the owner refunding %d of the %d held on %s answered %v", cents, held, a.name, err)
	}
	if err == nil {
		a.promise(promise{cents: cents, why: "goodwill", named: w.give.name})
	}
	return true
}

// giveByHand is the inn refunding one of a stay's payments in Stripe's own
// dashboard: a cent of it, half, or all there is left.
func (w *world) giveByHand(a *account, n int) bool {
	paid := w.paid(a)
	if n/3 >= len(paid) {
		return false
	}
	p := w.till.payment(paid[n/3])
	left := p.Cents - p.Returned
	cents := [...]int64{1, left / 2, left}[n%3]
	if cents <= 0 || left <= 0 || p.Disputed {
		return false
	}
	w.till.giveByHand(p, cents)
	return true
}

// meddle is somebody in Stripe's dashboard while a refund is on its way there:
// giving the same money back by hand, or thinking better of having done so.
func (w *world) meddle(c tillCall, bad trouble) {
	p := w.till.payment(c.From)
	switch bad {
	case handFirst, handHeard:
		if p.Cents <= p.Returned || p.Disputed {
			return
		}
		w.struck = true
		w.till.giveByHand(p, p.Cents-p.Returned)
		if bad == handHeard {
			w.midCall(w.postAll)
		}
	case undoneThenLost:
		for i := range w.till.refunds {
			if r := &w.till.refunds[i]; r.Payment == c.From && r.Request == "" && r.State == "sent" {
				w.till.undo(r)
				w.struck = true
			}
		}
	}
}

// goodwillAgain is the same press arriving twice, or a second tab still
// showing the old figure.
func (w *world) goodwillAgain() bool {
	if w.give.name == "" {
		return false
	}
	a := w.books.stays[w.give.who]
	// One that found all of its money already given back by hand sent nothing and
	// left nothing behind it, so there is nothing to know it by.
	if !slices.ContainsFunc(a.promises, func(p *promise) bool {
		return p.named == w.give.name && (!p.done || p.written > 0)
	}) {
		return false
	}
	// The same press: an answer that was lost, so the console sends it again.
	if err := w.desk().RefundAsShown(w.ctx, a.code, w.give.cents, w.give.name, &w.give.shown); err != nil {
		w.fail("I4: the same refund pressed twice was refused: %v", err)
	}
	// Another press from a screen that still shows the old figure.
	if a.held() != w.give.shown {
		if err := w.desk().RefundAsShown(w.ctx, a.code, w.give.cents, w.give.name+"-other", &w.give.shown); err == nil {
			w.fail("I4: a refund was taken from a screen showing %d left, when %d is", w.give.shown, a.held())
		}
	}
	return true
}

// waiting is the refunds queued and not finished, oldest first.
func (w *world) waiting() []*promise {
	var out []*promise
	for _, a := range w.books.stays {
		for _, p := range a.promises {
			if !p.done {
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(x, y *promise) int { return int(x.job - y.job) })
	return out
}

// refundJob is the runner taking the n-th refund in the queue.
func (w *world) refundJob(n int) bool {
	queue := w.waiting()
	if n >= len(queue) {
		return false
	}
	p := queue[n]
	w.till.during = func(c tillCall) {
		w.midCall(func() {
			r := w.till.refund(c.ID)
			if r != nil && r.State == "sent" {
				w.till.bank(r, false)
				w.postAll()
			}
		})
	}
	w.till.before = w.meddle
	_, err := w.db.Exec(w.ctx, `UPDATE jobs SET run_at = 'epoch' WHERE id = $1`, p.job)
	w.must(err)

	runner := jobs.New(db.New(store{w}))
	runner.Handle(payments.RefundJobKind, payments.RefundJob(store{w}, w.gateway))
	if _, err := runner.Once(w.ctx); err != nil && !w.dead {
		w.fail("I9: the job runner failed: %v", err)
	}
	for _, c := range w.till.calls {
		if p.request == "" {
			p.request = c.Request
		}
		if c.Request != p.request {
			w.fail("I4: one promise was sent as two requests, which nothing would stop being paid twice")
		}
	}

	var left int
	w.must(w.db.QueryRow(w.ctx, `SELECT count(*) FROM jobs WHERE id = $1`, p.job).Scan(&left))
	p.done = left == 0
	w.till.during, w.till.before = nil, nil
	w.recount()
	return true
}

// refundRows is what the ledger says of each refund on a booking.
func (w *world) refundRows(a *account) map[string]string {
	rows, err := w.db.Query(w.ctx, `SELECT p.stripe_id, p.status FROM payments p JOIN bookings b ON b.id = p.booking_id
		WHERE b.code = $1 AND p.kind = 'refund'`, a.code)
	w.must(err)
	out := map[string]string{}
	var id, status string
	_, err = pgx.ForEachRow(rows, []any{&id, &status}, func() error { out[id] = status; return nil })
	w.must(err)
	return out
}

// recount brings every promise up to date with what the processor did about
// it and what the inn knows of that, and holds it to I4.
func (w *world) recount() {
	for _, a := range w.books.stays {
		if !slices.ContainsFunc(a.promises, func(p *promise) bool { return p.request != "" }) {
			continue
		}
		rows := w.refundRows(a)
		for _, p := range a.promises {
			if p.request == "" {
				continue
			}
			var sent, live, written, cameBack int64
			for _, r := range w.till.refunds {
				if r.Request != p.request {
					continue
				}
				sent += r.Cents
				if r.State != "failed" {
					live += r.Cents
				}
				switch rows[r.ID] {
				case "succeeded":
					written += r.Cents
				case "failed":
					written += r.Cents
					cameBack += r.Cents
				}
			}
			if live > p.cents {
				w.fail("I4: %s was promised %d (%s) and %d has gone", a.name, p.cents, p.why, live)
			}
			// What the inn had given back by hand by then is no longer there to
			// send, and is the only thing that makes a refund come short.
			if short := p.cents - max(sent, live); p.done && short > w.till.everByHand(a.code) {
				w.fail("I4: %s was promised %d (%s); the job says it is done and %d went", a.name, p.cents, p.why, sent)
			}
			if p.done && written != sent {
				w.fail("I8: %d went back to %s and %d is written down", sent, a.name, written)
			}
			p.written, p.cameTo = written, written-cameBack
			if !p.letter && (written >= p.cents || p.done) {
				// The last of it is on the books: a refund no other letter
				// names is announced, with what of it still stands.
				p.letter = true
				if p.why == "goodwill" || p.why == "duplicate" {
					if p.cameTo > 0 {
						a.tell(letterSent, p.cameTo)
					}
				}
			}
		}
	}
}

// bank is what becomes of the n-th refund on its way: it reaches the guest, or
// comes back from their bank, or somebody at the inn undoes it.
func (w *world) bank(n int, what string) bool {
	for i := range w.till.refunds {
		if w.till.refunds[i].State != "sent" {
			continue
		}
		if n == 0 {
			if what == "refund undone" {
				w.till.undo(&w.till.refunds[i])
			} else {
				w.till.bank(&w.till.refunds[i], what == "refund arrives")
			}
			return true
		}
		n--
	}
	return false
}

// postAll delivers everything Stripe is waiting to deliver, trying again what
// was refused, until nothing more is taken.
func (w *world) postAll() {
	if w.deaf {
		w.read()
		return
	}
	for range 4 {
		waiting := false
		for i := 0; i < len(w.till.events); i++ {
			if e := w.till.events[i]; !e.Took && !e.Missed && !w.post(i) {
				waiting = true
			}
		}
		if !waiting {
			break
		}
	}
	w.missed()
}

// missed is the minute coming round for what Stripe has given up telling the
// inn, or cannot.
func (w *world) missed() {
	if slices.ContainsFunc(w.till.events, func(e tillEvent) bool { return !e.Took && (e.Missed || w.deaf) }) {
		w.read()
	}
}

// runAll is the job runner with nothing going wrong, until its queue is empty
// or every refund left in it is waiting for something else.
func (w *world) runAll() {
	for range 4 {
		n := len(w.waiting())
		for i := 0; i < n; i++ {
			if i < len(w.waiting()) {
				w.till.calls, w.till.trouble = nil, noTrouble
				was := len(w.waiting())
				w.refundJob(i)
				if len(w.waiting()) < was {
					i--
				}
			}
		}
		if len(w.waiting()) == 0 {
			return
		}
	}
}

// housekeeping is what the server does by itself all day. That it does is an
// assumption of this suite, and a stated one: a server, or Stripe, out of
// reach for more than a day after a power cut in the middle of a refund is the
// one way an idempotency key can lapse with the refund not written down.
func (w *world) housekeeping() {
	for i := range w.till.events {
		if e := w.till.events[i]; !w.deaf && !e.Took && !e.Missed && e.Age >= 3 {
			w.post(i)
		}
	}
	w.missed()
	w.matchJobs()
	w.runAll()
	w.till.calls, w.till.trouble = nil, noTrouble
	w.t7(w.till.saved)
	w.matchJobs()
	w.runAll()
	w.till.calls = nil
	w.sweep()
}

// days lets time pass, a day at a time once anything can happen in one.
func (w *world) days(n int) bool {
	if n <= 0 {
		return false
	}
	for n > 0 {
		w.housekeeping()
		jump := n
		for _, a := range w.books.stays {
			if a.arrives > 7 {
				jump = min(jump, a.arrives-7)
			} else if a.dueAtT7() {
				jump = 1
			}
		}
		if len(w.waiting()) > 0 || slices.ContainsFunc(w.till.events, func(e tillEvent) bool { return !e.Took }) {
			jump = 1
		}
		w.shift(jump)
		w.sweep()
		n -= jump
	}
	return true
}

// shift takes n days off every date the bookings hold. Occupancy goes out and
// back so that two stays moving together never pass through each other.
func (w *world) shift(n int) {
	codes := w.codes()
	for _, a := range w.books.stays {
		a.arrives -= n
		a.lapse()
	}
	for _, sql := range []string{
		`UPDATE bookings SET checkin = checkin - $2::int, checkout = checkout - $2::int,
			balance_charge_at = balance_charge_at - $2::int, created_at = created_at - $2::int * interval '1 day',
			payment_started_at = payment_started_at - $2::int * interval '1 day',
			balance_charge_failed_at = balance_charge_failed_at - $2::int * interval '1 day',
			balance_charge_settling_at = balance_charge_settling_at - $2::int * interval '1 day'
			WHERE code = ANY($1)`,
		`UPDATE booking_rooms SET checkin = checkin - $2::int, checkout = checkout - $2::int
			WHERE booking_id IN (SELECT id FROM bookings WHERE code = ANY($1))`,
		`UPDATE room_occupancy SET during = daterange(lower(during) + 9999, upper(during) + 9999, '[)'),
			expires_at = expires_at - $2::int * interval '1 day'
			WHERE booking_id IN (SELECT id FROM bookings WHERE code = ANY($1))`,
		`UPDATE room_occupancy SET during = daterange(lower(during) - 9999 - $2::int, upper(during) - 9999 - $2::int, '[)')
			WHERE booking_id IN (SELECT id FROM bookings WHERE code = ANY($1))`,
	} {
		_, err := w.db.Exec(w.ctx, sql, codes, n)
		w.must(err)
	}
	for range n {
		w.till.dayPasses()
	}
}

// ---------------------------------------------------------------------------
// Comparing the two
// ---------------------------------------------------------------------------

// matchJobs pairs each refund the inn queued with the promise the books say it
// made. One more or one fewer is money nobody decided on, or nobody will send.
func (w *world) matchJobs() {
	rows, err := w.db.Query(w.ctx, `SELECT id, payload->>'code' FROM jobs WHERE kind = $1 AND id > $2 ORDER BY id`,
		payments.RefundJobKind, w.lastJob)
	w.must(err)
	var id int64
	var code string
	queued := map[string][]int64{}
	_, err = pgx.ForEachRow(rows, []any{&id, &code}, func() error {
		if w.till.known[code] {
			queued[code] = append(queued[code], id)
		}
		w.lastJob = id
		return nil
	})
	w.must(err)
	for _, a := range w.books.stays {
		jobs := queued[a.code]
		for _, p := range a.promises {
			if p.job != 0 {
				continue
			}
			if len(jobs) == 0 {
				w.fail("I4: %s is owed %d (%s) and no refund is queued", a.name, p.cents, p.why)
			}
			p.job, jobs = jobs[0], jobs[1:]
		}
		if len(jobs) > 0 {
			w.fail("I4: %d refunds are queued for %s that nobody owes", len(jobs), a.name)
		}
	}
}

// compare holds the database to the books after every step. What a refund
// would be is worked out by the application afresh, so it is asked again only
// for a booking whose books have changed.
func (w *world) compare() {
	rows, err := w.db.Query(w.ctx, `
		SELECT b.code, b.status, b.amount_paid_cents, b.balance_charge_failed_at IS NOT NULL,
			count(o.id) FILTER (WHERE o.kind = 'booking'), count(o.id) FILTER (WHERE o.kind = 'hold')
		FROM bookings b LEFT JOIN room_occupancy o ON o.booking_id = b.id
		WHERE b.code = ANY($1) GROUP BY b.id`, w.codes())
	w.must(err)
	var code, status string
	var gross, booked, held int64
	var refused bool
	seen := 0
	_, err = pgx.ForEachRow(rows, []any{&code, &status, &gross, &refused, &booked, &held}, func() error {
		seen++
		a := w.books.byCode(code)
		if gross != a.gross() {
			w.fail("I8: %s shows %d collected, and has paid %d", a.name, gross, a.gross())
		}
		if status != a.status {
			rule := "I6"
			if status == "confirmed" {
				rule = "I2"
			}
			w.fail("%s: %s is %s with %d of the %d due at booking paid, and should be %s",
				rule, a.name, status, gross, a.dueAtBooking(), a.status)
		}
		if status == "confirmed" && gross < a.dueAtBooking() {
			w.fail("I2: %s is confirmed with %d paid of the %d due at booking", a.name, gross, a.dueAtBooking())
		}
		if status == "confirmed" && refused != a.refused {
			w.fail("I7: %s flagged as refused: %v, and should be %v", a.name, refused, a.refused)
		}
		wantBooked, wantHeld := int64(0), int64(0)
		if a.holds && a.status == "confirmed" {
			wantBooked = 1
		} else if a.holds {
			wantHeld = 1
		}
		if booked != wantBooked || held != wantHeld {
			w.fail("I2: %s (%s) has the room booked %d times and on hold %d", a.name, a.status, booked, held)
		}
		return nil
	})
	w.must(err)
	if seen != len(w.books.stays) {
		w.fail("I8: %d bookings were made and %d are there", len(w.books.stays), seen)
	}

	q := db.New(w.db)
	for _, a := range w.books.stays {
		line := a.dump() + fmt.Sprint(w.books.keeps)
		if w.compared[a.code] == line {
			continue
		}
		left, err := payments.Refundable(w.ctx, q, a.code)
		w.must(err)
		if left != a.held() {
			w.fail("I3: %s can be refunded %d more, and the inn holds %d of theirs", a.name, left, a.held())
		}
		if a.status == "confirmed" {
			quote, err := payments.RefundFor(w.ctx, q, a.code, civil.Today())
			w.must(err)
			if want := w.books.cancelling(a); quote.RefundCents != want {
				w.fail("I5: cancelling %s today would return %d, and the policy says %d", a.name, quote.RefundCents, want)
			}
		}
		w.compared[a.code] = line
	}
}

func (w *world) codes() []string {
	out := make([]string, 0, len(w.books.stays))
	for _, a := range w.books.stays {
		out = append(out, a.code)
	}
	return out
}

// snapshot is everything the database holds about the run's bookings.
func (w *world) snapshot() string {
	codes := w.codes()
	var out strings.Builder
	for _, sql := range []string{
		`SELECT (to_jsonb(b) - 'updated_at')::text FROM bookings b WHERE code = ANY($1) ORDER BY id`,
		`SELECT to_jsonb(p)::text FROM payments p JOIN bookings b ON b.id = p.booking_id WHERE b.code = ANY($1) ORDER BY p.id`,
		`SELECT to_jsonb(o)::text FROM room_occupancy o JOIN bookings b ON b.id = o.booking_id WHERE b.code = ANY($1) ORDER BY o.id`,
		`SELECT j.kind || ' ' || j.payload::text FROM jobs j WHERE EXISTS
			(SELECT 1 FROM unnest($1::text[]) c WHERE strpos(j.payload::text, c) > 0) ORDER BY j.id`,
	} {
		rows, err := w.db.Query(w.ctx, sql, codes)
		w.must(err)
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		w.must(err)
		out.WriteString(strings.Join(lines, "\n") + "\n")
	}
	return out.String()
}

// state is everything that decides what can happen next, so that two ways of
// getting to the same place are walked on from once.
func (w *world) state() string {
	names := map[string]string{}
	line := ""
	for _, a := range w.books.stays {
		names[a.code] = a.name
		for i, p := range a.promises {
			if p.request != "" {
				names[p.request] = fmt.Sprintf("%s-promise-%d", a.name, i)
			}
			if !p.done {
				line += fmt.Sprintf(" %s%d@%d", a.name, i, slices.Index(w.waiting(), p))
			}
		}
	}
	return w.books.dump() + w.till.dump(names) + line + fmt.Sprintf(" deaf %v", w.deaf) + fmt.Sprintf(" give %d %d %d", w.give.who, w.give.cents, w.give.shown)
}

// letters is every figure the guest's letters name as going back.
func (w *world) letters(a *account) []string {
	rows, err := w.db.Query(w.ctx, `SELECT payload FROM jobs WHERE kind = $1 AND strpos(payload::text, $2) > 0 ORDER BY id`,
		email.JobKind, a.code)
	w.must(err)
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	w.must(err)
	var out []string
	for _, raw := range bodies {
		var data struct{ Refunded string }
		env := email.Envelope{Data: &data}
		w.must(json.Unmarshal(raw, &env))
		if env.Template == letterCancelled || env.Template == letterSent {
			out = append(out, env.Template+" "+data.Refunded)
		}
	}
	return out
}

// settle lets everything outstanding finish, with nothing more going wrong,
// takes the stays past their arrival, and holds the result to every invariant
// that is about how things end.
func (w *world) settle() {
	w.trace = append(w.trace, step{verb: "everything settles", who: -1})
	if w.till.saved == cardSettlesLate {
		w.till.saved = cardPays
	}
	w.disputesWon()
	for _, a := range w.books.stays {
		w.debit(a, true)
	}
	w.quiet()
	for i := range w.till.refunds {
		if w.till.refunds[i].State == "sent" {
			w.till.refunds[i].State = "arrived"
		}
	}
	furthest := 0
	for _, a := range w.books.stays {
		furthest = max(furthest, a.arrives)
	}
	w.days(furthest + 1)
	w.quiet()
	w.compare()
	for _, a := range w.books.stays {
		w.settled(a)
	}

	// Everything Stripe ever said, again, newest first and then oldest first,
	// and every job of the server's own once more.
	before := w.snapshot()
	w.read()
	for i := len(w.till.events) - 1; i >= 0; i-- {
		w.post(i)
	}
	for i := range w.till.events {
		w.post(i)
	}
	w.till.calls, w.till.trouble = nil, noTrouble
	w.t7(cardPays)
	w.sweep()
	if after := w.snapshot(); after != before {
		w.fail("I9: hearing everything again changed something:\n%s\nis now\n%s", before, after)
	}
}

func (w *world) quiet() {
	w.dead, w.diesAt = false, 0
	for range 6 {
		w.till.calls, w.till.trouble = nil, noTrouble
		w.postAll()
		w.matchJobs()
		w.runAll()
		w.matchJobs()
		done := len(w.waiting()) == 0
		for _, e := range w.till.events {
			done = done && e.Took
		}
		if done {
			return
		}
		w.till.dayPasses()
	}
	w.fail("I9: with nothing going wrong any more, a refund or an event still never gets through")
}

// settled is one booking once there is nothing left to happen to it.
func (w *world) settled(a *account) {
	var took, live, cameBack int64
	returned, undone := 0, 0
	paid := map[string]int64{}
	offSession := 0
	for _, p := range w.till.payments {
		if p.Code != a.code || p.State != "paid" {
			continue
		}
		took += p.Cents
		paid[p.ID+" succeeded"] = p.Cents
		if p.OffSession {
			offSession++
		}
		if p.Returned > p.Cents {
			w.fail("I3: %d was paid on %s and %d went back", p.Cents, p.ID, p.Returned)
		}
	}
	back := map[string]int64{}
	for _, r := range w.till.refunds {
		if r.Code != a.code {
			continue
		}
		if r.State == "failed" {
			cameBack += r.Cents
			back[r.ID+" failed"] = r.Cents
			returned++
			if r.Undone {
				undone++
			}
		} else {
			live += r.Cents
			back[r.ID+" succeeded"] = r.Cents
		}
	}

	// I8: the ledger is the processor's own record.
	rows, err := w.db.Query(w.ctx, `SELECT p.kind = 'refund', p.stripe_id || ' ' || p.status, p.amount_cents
		FROM payments p JOIN bookings b ON b.id = p.booking_id
		WHERE b.code = $1 AND (p.kind = 'refund' OR p.status = 'succeeded')`, a.code)
	w.must(err)
	var isRefund bool
	var id string
	var cents int64
	_, err = pgx.ForEachRow(rows, []any{&isRefund, &id, &cents}, func() error {
		there := paid
		if isRefund {
			there = back
		}
		if there[id] != cents {
			w.fail("I8: the ledger of %s has %s at %d, and the processor %d", a.name, id, cents, there[id])
		}
		delete(there, id)
		return nil
	})
	w.must(err)
	for id := range paid {
		w.fail("I8: the processor took %s for %s and the ledger does not have it", id, a.name)
	}
	for id := range back {
		w.fail("I8: the processor has %s for %s and the ledger does not", id, a.name)
	}

	// A refund that came back is money somebody at the inn has to see to, so they
	// hear of each one, once: on their phones, and by letter unless it was they
	// who undid it.
	var pushes, notices int
	w.must(w.db.QueryRow(w.ctx, `SELECT count(*) FILTER (WHERE kind = $1 AND payload->>'tag' = $3 || '-refund-failed'),
		count(*) FILTER (WHERE kind = $2 AND payload->>'template' = $4 AND strpos(payload::text, $3) > 0) FROM jobs`,
		push.JobKind, email.JobKind, a.code, email.OwnerRefundFailed).Scan(&pushes, &notices))
	if pushes != returned || notices != returned-undone {
		w.fail("I4: %d refunds of %s came back, %d of them undone by hand, and the inn was told %d times on its phones and %d by letter",
			returned, a.name, undone, pushes, notices)
	}

	if live > took {
		w.fail("I3: %s paid %d and got %d back", a.name, took, live)
	}
	if offSession > 1 {
		w.fail("I7: the balance of %s was taken off the card %d times", a.name, offSession)
	}

	var promised int64
	for _, p := range a.promises {
		promised += p.cents
	}
	if live+cameBack < promised {
		w.fail("I4: %s was promised %d in all and only %d was ever sent", a.name, promised, live+cameBack)
	}

	switch {
	case a.status == "confirmed":
		if took-live > a.total {
			if cameBack == 0 {
				w.fail("I3: %s stays, and has paid %d for a stay of %d", a.name, took-live, a.total)
			}
		}
		if a.scheduled() && took < a.total && !a.refused {
			w.fail("I7: %s still owes %d after arriving, and nobody has been told", a.name, a.total-took)
		}
	case slices.ContainsFunc(a.promises, func(p *promise) bool { return p.why == "room lost" }):
		if live+cameBack < took {
			w.fail("I6: %s paid %d for a room they could not have, and %d came back", a.name, took, live)
		}
	case a.status == "expired" && took != 0:
		w.fail("I6: %s paid %d and their booking just expired", a.name, took)
	}

	// Which letter a refund that came short by what went back by hand gets, and
	// when, turns on how it was divided, which the books do not know.
	if slices.ContainsFunc(a.promises, func(p *promise) bool { return p.written < p.cents }) {
		return
	}
	told, want := w.letters(a), slices.Clone(a.told)
	slices.Sort(told)
	slices.Sort(want)
	if !slices.Equal(told, want) {
		w.fail("I4: %s has been told %v is coming back, and should have been told %v", a.name, told, want)
	}
}

// ---------------------------------------------------------------------------
// Running one
// ---------------------------------------------------------------------------

// attempt runs fn and turns a violation, and only that, into its text.
func attempt(fn func()) (what string) {
	defer func() {
		if p := recover(); p != nil {
			b, ok := p.(broken)
			if !ok {
				panic(p)
			}
			what = b.what
		}
	}()
	fn()
	return ""
}

// bare is a world on whatever it is given, starting from what is there.
func bare(ctx context.Context, on database) *world {
	w := &world{
		ctx: ctx, db: on, till: newTill(), books: &books{}, compared: map[string]string{},
	}
	w.gateway = w.till
	w.till.powerCut = func() { w.dead = true }
	return w
}

// roomSold and nextDoor are the rooms these bookings are in.
const (
	roomSold = "washington-room"
	nextDoor = "flume"
)

// newWorld is an inn with nothing booked, in a transaction of its own.
//
// It holds the settings, the prices and two rooms for as long as it lives, and
// other packages' tests hold the same things in whatever order they come to
// them. So it takes all of them at the start or none, and having them never
// waits for anybody else's again, which is what keeps it out of a deadlock.
func newWorld(t *testing.T, pool database) *world {
	t.Helper()
	ctx := context.Background()
	for range 3000 {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("beginning: %v", err)
		}
		var got int
		err = tx.QueryRow(ctx, `
			WITH s AS (SELECT 1 FROM settings FOR UPDATE SKIP LOCKED),
			     c AS (SELECT 1 FROM rate_calendar c JOIN rooms r ON r.id = c.room_id
			           WHERE r.slug IN ($1, $2) AND c.date >= $3::date AND c.date < $3::date + $4::int FOR UPDATE OF c SKIP LOCKED),
			     l AS (SELECT pg_try_advisory_xact_lock(4771, r.id::int) AS mine FROM rooms r WHERE r.slug IN ($1, $2))
			SELECT (SELECT count(*) FROM s) + (SELECT count(*) FROM c) + (SELECT count(*) FROM l WHERE mine)`,
			roomSold, nextDoor, civil.Today(), priced).Scan(&got)
		if err != nil {
			t.Fatalf("taking the settings, the prices and the rooms: %v", err)
		}
		if got != 1+2*priced+2 {
			_ = tx.Rollback(ctx)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		w := bare(ctx, tx)
		// Whatever a person has booked by hand on this database, it is not in here.
		_, err = tx.Exec(ctx, `DELETE FROM room_occupancy WHERE id IN (
			SELECT o.id FROM room_occupancy o JOIN rooms r ON r.id = o.room_id
			WHERE r.slug IN ($1, $2) FOR UPDATE OF o SKIP LOCKED)`, roomSold, nextDoor)
		w.must(err)
		w.must(tx.QueryRow(ctx, `SELECT coalesce(max(id), 0) FROM jobs`).Scan(&w.lastJob))
		return w
	}
	t.Fatal("half a minute without the settings, the prices and two rooms being free at once")
	return nil
}
