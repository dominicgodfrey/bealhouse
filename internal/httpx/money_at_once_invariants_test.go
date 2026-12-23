package httpx

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/jobs"
	"bealhouse/internal/payments"
)

// The same invariants when several things happen at the same moment, on
// connections of their own, with real commits: what one transaction cannot
// show, and what the row locks are for.
//
// Nothing says which of them wins. So the reference is run in every order, and
// the booking has to end as one of those orders would have left it, to the
// cent; after which everything settles and is checked as it is everywhere
// else. A race that loses an update, or acts on something already changed, ends
// as no order does.

// happening is one of the things that happen at once: what the server is asked
// to do, and what it means to the books when its turn comes.
type happening struct {
	name string
	real func(w *world)

	// means may be more than one thing. The T-7 job decides to charge and then
	// charges, and what it decided on can change in between.
	means []func(b *books, a *account)
}

// lockedTill is the till with one request served at a time.
type lockedTill struct {
	mu *sync.Mutex
	payments.Gateway
}

func (l lockedTill) CreateIntent(ctx context.Context, in payments.IntentRequest) (payments.Intent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Gateway.CreateIntent(ctx, in)
}

func (l lockedTill) ChargeOffSession(ctx context.Context, in payments.OffSessionRequest) (payments.Intent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Gateway.ChargeOffSession(ctx, in)
}

func (l lockedTill) Refund(ctx context.Context, in payments.RefundRequest) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Gateway.Refund(ctx, in)
}

// crowd is one stay and the things that are about to happen to it together.
type crowd struct {
	name    string
	arrives int
	steps   []step
	at      func(w *world, a *account) []happening
}

func crowds() []crowd {
	deposit := []step{{verb: "open"}, {verb: "pay"}, {verb: "event", who: -1}}
	then := func(more ...step) []step { return append(slices.Clone(deposit), more...) }
	day := step{verb: "days pass", who: -1, n: 2}
	refused := step{verb: "T-7 job", who: -1, n: int(cardRefuses)}

	return []crowd{
		{"the guest and the owner cancel, and two refunds are sent back", 9, deposit, func(w *world, a *account) []happening {
			return []happening{cancels(w, a), cancels(w, a), sendsBack(w, a, a.held()/2), sendsBack(w, a, a.held())}
		}},
		{"the balance is charged as the guest cancels", 9, then(day), func(w *world, a *account) []happening {
			return []happening{charges(a), cancels(w, a), sendsBack(w, a, a.held()/3)}
		}},
		{"the balance is paid twice as the guest cancels", 9,
			then(day, refused, step{verb: "event", who: -1, n: 1}, step{verb: "open"}, step{verb: "key in"}, step{verb: "pay"}, step{verb: "pay"}),
			func(w *world, a *account) []happening {
				return []happening{hears(w, a, 2), hears(w, a, 3), hears(w, a, 2), cancels(w, a)}
			}},
		{"two servers read Stripe's list as the webhook comes and the guest cancels", 9,
			then(day, step{verb: "T-7 job", who: -1, n: int(cardSettlesLate)}, step{verb: "debit clears"}),
			func(w *world, a *account) []happening {
				return []happening{hears(w, a, 1), reads(w, a, 1), reads(w, a, 1), cancels(w, a)}
			}},
		{"a payment arrives three times as somebody else takes the room", 9,
			[]step{{verb: "open"}, {verb: "hold runs out mid-payment"}, {verb: "pay"}},
			func(w *world, a *account) []happening {
				return []happening{hears(w, a, 0), hears(w, a, 0), takesTheRoom(w, a), hears(w, a, 0)}
			}},
		{"a refund goes out as the guest cancels and another is asked for", 9,
			then(day, step{verb: "T-7 job", who: -1}, step{verb: "goodwill", n: 1}),
			func(w *world, a *account) []happening {
				return []happening{refundGoes(w, a.promises[0]), cancels(w, a), sendsBack(w, a, a.held())}
			}},
		{"two refunds of the same stay go out from two servers", 9,
			then(day, step{verb: "T-7 job", who: -1}, step{verb: "goodwill", n: 1}, step{verb: "goodwill", n: 1}),
			func(w *world, a *account) []happening {
				return []happening{refundGoes(w, a.promises[0]), refundGoes(w, a.promises[1])}
			}},
		{"two servers send a refund planned over money given back by hand, as that is heard of", 9,
			then(day, step{verb: "T-7 job", who: -1}, step{verb: "guest cancels"}, step{verb: "given by hand", n: 2},
				step{verb: "refund job", who: -1}),
			func(w *world, a *account) []happening {
				n := len(w.till.events) - 1 // the last thing Stripe said before our own refund
				for w.till.events[n].Type != evByHand || !w.till.byHand(w.till.events[n]) {
					n--
				}
				p := a.promises[0]
				return []happening{hearsByHand(w, n, false), hearsByHand(w, n, true), refundIsCut(w, p), refundIsCut(w, p)}
			}},
	}
}

func cancels(w *world, a *account) happening {
	shown := w.books.cancelling(a)
	return happening{
		name: "cancel",
		real: func(w *world) {
			w.web(http.MethodPost, "/api/bookings/"+a.code+"/cancel?t="+worldLinks.Sign(a.code, inAYear()),
				fmt.Appendf(nil, `{"refundCents":%d}`, shown), nil)
		},
		means: []func(*books, *account){func(b *books, a *account) {
			if a.status == "confirmed" && a.arrives > 0 && b.cancelling(a) == shown {
				b.cancel(a)
			}
		}},
	}
}

func sendsBack(_ *world, a *account, cents int64) happening {
	shown := a.held()
	return happening{
		name: fmt.Sprintf("refund %d", cents),
		real: func(w *world) {
			_ = w.desk().RefundAsShown(w.ctx, a.code, cents, fmt.Sprintf("at-once-%d", cents), &shown)
		},
		means: []func(*books, *account){func(_ *books, a *account) {
			if a.held() == shown && cents <= shown && cents > 0 {
				a.promise(promise{cents: cents, why: "goodwill"})
			}
		}},
	}
}

func hears(w *world, _ *account, n int) happening {
	e := w.till.events[n]
	p := *w.till.payment(e.Object)
	return happening{
		name:  "hear " + e.Type,
		real:  func(w *world) { w.deliver(e) },
		means: []func(*books, *account){func(b *books, a *account) { b.take(a, p.ID, p.Cents) }},
	}
}

// listed is Stripe's own list of what it reported.
type listed []tillEvent

func (l listed) Events(context.Context, time.Time) ([]gateway.Event, error) {
	out := make([]gateway.Event, len(l))
	for i, e := range l {
		var err error
		if out[i], err = gateway.ReadEvent(e.body); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// reads is a server's minute coming round: it reads the whole list, and event n
// is the one in it nobody has brought yet.
func reads(w *world, a *account, n int) happening {
	h, events := hears(w, a, n), listed(slices.Clone(w.till.events))
	h.name = "read the list"
	h.real = func(w *world) {
		w.must(NewMissedEvents(db.New(store{w}), store{w}, events, worldOwner, nil, "").CatchUp(w.ctx))
	}
	return h
}

func charges(a *account) happening {
	owed := a.total - a.gross()
	paid := func(b *books, a *account) { b.take(a, "the balance", owed) }
	return happening{
		name: "T-7 job",
		real: func(w *world) {
			_, _ = payments.ChargeBalances(w.ctx, db.New(store{w}), store{w}, w.gateway, civil.Today())
		},
		means: []func(*books, *account){paid, func(b *books, a *account) {
			if a.dueAtT7() {
				paid(b, a)
			}
		}},
	}
}

func takesTheRoom(_ *world, a *account) happening {
	return happening{
		name: "phone booking",
		real: func(w *world) { w.book(a.room, a.arrives, a.nights, true) },
		means: []func(*books, *account){func(b *books, a *account) {
			if !b.roomGone(&account{room: a.room, arrives: a.arrives, nights: a.nights}) {
				b.stays = append(b.stays, &account{room: a.room, arrives: a.arrives, nights: a.nights, phone: true, status: "confirmed", holds: true, quoted: -1})
			}
		}},
	}
}

// refundGoes is the runner taking one refund from the queue. It moves money
// the books have already promised, so it means nothing new to them.
func refundGoes(w *world, p *promise) happening {
	job := p.job
	w.must(w.db.QueryRow(w.ctx, `SELECT payload->>'request' FROM jobs WHERE id = $1`, job).Scan(&p.request))
	return happening{
		name: "refund job",
		real: func(w *world) {
			_, _ = w.db.Exec(w.ctx, `UPDATE jobs SET run_at = 'epoch' WHERE id = $1`, job)
			runner := jobs.New(db.New(store{w}))
			runner.Handle(payments.RefundJobKind, payments.RefundJob(store{w}, w.gateway))
			_, _ = runner.Once(w.ctx)
		},
		means: []func(*books, *account){func(*books, *account) {}},
	}
}

// hearsByHand is the inn hearing that money was given back by hand, from the
// webhook or from Stripe's list.
func hearsByHand(w *world, n int, fromList bool) happening {
	e, events := w.till.events[n], listed(slices.Clone(w.till.events))
	r := *w.till.refund(e.Object)
	h := happening{
		name:  "hear of a refund by hand",
		real:  func(w *world) { w.deliver(e) },
		means: []func(*books, *account){func(_ *books, a *account) { a.heardByHand(r.ID, r.Cents) }},
	}
	if fromList {
		h.real = func(w *world) {
			w.must(NewMissedEvents(db.New(store{w}), store{w}, events, worldOwner, nil, "").CatchUp(w.ctx))
		}
	}
	return h
}

// refundIsCut is refundGoes for a refund Stripe refuses while the money given
// back by hand has not been heard of. It ends either way: still waiting, or
// done, and short by that much.
func refundIsCut(w *world, p *promise) happening {
	h, job := refundGoes(w, p), p.job
	h.means = append(h.means, func(_ *books, a *account) {
		for _, p := range a.promises {
			if p.job == job && !p.done && a.handed() > 0 {
				p.done, p.cameTo = true, p.cents-a.handed()
			}
		}
	})
	return h
}

// ends is where a booking can have been left, in every order of what happened.
func ends(b *books, code string, left []happening, out *[]*books) {
	if len(left) == 0 {
		*out = append(*out, b)
		return
	}
	for i, h := range left {
		rest := slices.Delete(slices.Clone(left), i, i+1)
		for _, means := range h.means {
			next := b.clone()
			means(next, next.byCode(code))
			ends(next, code, rest, out)
		}
	}
}

func TestMoneyInvariantsAtOnce(t *testing.T) {
	pool := invariantsDB(t)
	run := invariantsSetting()
	rounds := 2
	if run.budget > 0 {
		rounds = 1 << 30
	}

	if err := forget(context.Background(), pool); err != nil {
		t.Fatal(err)
	}

	// These bookings are committed, and so is what the T-7 job does, which reads
	// every booking there is. On a database somebody also uses by hand it would
	// flag their stays, and the room may be theirs.
	var due, booked int
	if err := pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM bookings WHERE status = 'confirmed' AND balance_charge_at <= $1
			AND amount_paid_cents < total_cents AND balance_charge_failed_at IS NULL),
		(SELECT count(*) FROM room_occupancy o JOIN rooms r ON r.id = o.room_id
			WHERE r.slug = $2 AND o.during && daterange($1, $1 + 20))`,
		civil.Today(), roomSold).Scan(&due, &booked); err != nil {
		t.Fatal(err)
	}
	if due > 0 || booked > 0 {
		t.Skipf("this database has %d other stays due their balance and %d in the room these need", due, booked)
	}

	began, done := time.Now(), 0
	for round := range rounds {
		if run.budget > 0 && time.Since(began) > run.budget/2 {
			break
		}
		for _, c := range crowds() {
			day := civil.Today()
			what := together(t, pool, c)
			if civil.Today() != day {
				continue
			}
			if what != "" {
				t.Fatalf("round %d, %s: %s", round+1, c.name, what)
			}
			done++
		}
	}
	t.Logf("%d crowds, %s", done, time.Since(began).Round(time.Millisecond))
}

// forget deletes everything these tests have committed, by the guests' addresses:
// a booking made in a race may be one the books never heard of, and a run that
// was killed left its own behind.
func forget(ctx context.Context, pool database) error {
	for _, sql := range []string{
		`DELETE FROM jobs j USING bookings b JOIN guests g ON g.id = b.guest_id
			WHERE g.email LIKE '%@invariants.example' AND strpos(j.payload::text, b.code) > 0`,
		`DELETE FROM stripe_events WHERE EXISTS (SELECT 1 FROM bookings b JOIN guests g ON g.id = b.guest_id
			WHERE g.email LIKE '%@invariants.example' AND strpos(stripe_events.id, b.code) > 0)`,
		`DELETE FROM bookings b USING guests g WHERE g.id = b.guest_id AND g.email LIKE '%@invariants.example'`,
		`DELETE FROM guests WHERE email LIKE '%@invariants.example'`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

// together runs one crowd and answers what is wrong with how it ended.
func together(t *testing.T, pool database, c crowd) (what string) {
	w := bare(context.Background(), pool)
	w.must(pool.QueryRow(w.ctx, `SELECT coalesce(max(id), 0) FROM jobs`).Scan(&w.lastJob))
	w.must(pool.QueryRow(w.ctx, `SELECT (refund_processing_rate * 100000)::bigint FROM settings`).Scan(&w.books.keeps))
	defer func() { w.must(forget(w.ctx, pool)) }()

	return attempt(func() {
		a := w.book(roomSold, c.arrives, 3, false)
		for _, s := range c.steps {
			if !w.do(s) {
				t.Fatalf("%s: %s is not possible", c.name, s)
			}
		}
		all := c.at(w, a)

		var mu sync.Mutex
		var wg sync.WaitGroup
		gate := make(chan struct{})
		for _, h := range all {
			// Each has a server of its own, and shares the database and Stripe.
			own := bare(w.ctx, pool)
			own.till, own.books = w.till.clone(), w.books.clone()
			own.gateway = lockedTill{&mu, w.till}
			wg.Go(func() {
				<-gate
				_ = attempt(func() { h.real(own) })
			})
		}
		w.till.calls, w.till.trouble, w.till.saved = nil, noTrouble, cardPays
		close(gate)
		wg.Wait()

		// Which order was it?
		var status string
		var gross, held int64
		var stays int
		w.must(pool.QueryRow(w.ctx, `SELECT status, amount_paid_cents FROM bookings WHERE code = $1`, a.code).Scan(&status, &gross))
		w.must(pool.QueryRow(w.ctx, `SELECT count(*) FROM bookings b JOIN guests g ON g.id = b.guest_id
			WHERE g.email LIKE '%@invariants.example'`).Scan(&stays))
		held, err := payments.Refundable(w.ctx, db.New(pool), a.code)
		w.must(err)

		var could []*books
		ends(w.books, a.code, all, &could)
		var tried []string
		found := false
		for _, b := range could {
			e := b.byCode(a.code)
			if e.status == status && e.gross() == gross && e.held() == held && len(b.stays) == stays {
				w.books, found = b, true
				break
			}
			tried = append(tried, fmt.Sprintf("%s paid %d held %d of %d stays", e.status, e.gross(), e.held(), len(b.stays)))
		}
		if !found {
			slices.Sort(tried)
			names := make([]string, len(all))
			for i, h := range all {
				names[i] = h.name
			}
			w.fail("I9: %s at once left %s paid %d held %d of %d stays, and one after another they leave only:\n  %s",
				strings.Join(names, ", "), status, gross, held, stays, strings.Join(slices.Compact(tried), "\n  "))
		}
		w.adopt(a.code)

		// From here on one thing at a time.
		w.matchJobs()
		w.recount()
		w.settle()
	})
}

// adopt fills in what the order that matched could not know: the code of a
// phone booking made meanwhile, the balance's payment, what became of the
// refund already going, and which events have been heard.
func (w *world) adopt(code string) {
	for _, a := range w.books.stays {
		if a.code == "" {
			w.must(w.db.QueryRow(w.ctx, `SELECT b.code, b.total_cents FROM bookings b JOIN guests g ON g.id = b.guest_id
				WHERE g.email LIKE '%@invariants.example' AND b.code <> $1`, code).Scan(&a.code, &a.total))
			a.name, a.deposit = "B", (a.total+1)/2
			w.till.known[a.code] = true
		}
		for i := range a.taken {
			for _, p := range w.till.payments {
				if a.taken[i].payment == "the balance" && p.OffSession && p.State == "paid" {
					a.taken[i].payment = p.ID
				}
			}
		}
		for _, p := range a.promises {
			if p.job == 0 {
				continue
			}
			var left int
			w.must(w.db.QueryRow(w.ctx, `SELECT count(*) FROM jobs WHERE id = $1`, p.job).Scan(&left))
			p.done = left == 0
		}
	}
}
