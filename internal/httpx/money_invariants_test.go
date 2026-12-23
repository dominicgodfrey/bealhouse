package httpx

import (
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/civil"
	"bealhouse/internal/testdb"
)

// The money invariants: what has to be true of every booking whatever its
// guest, the owner, Stripe and the server's own jobs do, in whatever order.
//
//	I1  The deposit and the balance make the total, always, and a payment is
//	    only ever opened for exactly what is owed.
//	I2  A stay is confirmed only when what was due at booking has arrived, and
//	    a confirmed stay has its room.
//	I3  No more goes back than was paid, for each card payment and for each
//	    stay; and a stay that goes ahead ends up having cost its guest no more
//	    than its total.
//	I4  Every refund decided on is sent, once, for exactly the figure decided,
//	    and the figures in the guest's letters are those figures, whatever
//	    crashes, repeats or gets lost on the way.
//	I5  Cancelling returns what the policy says on the day the button is
//	    pressed, less what already went back, and leaves the inn at least the
//	    processor's cut. The figure shown is the figure returned: if it has
//	    changed since, nothing happens.
//	I6  Every cent collected for a stay the inn cannot honour goes back.
//	I7  A balance is taken once, when due and to the cent; and one that cannot
//	    be taken is flagged for somebody to collect.
//	I8  The ledger is the processor's own record, payment for payment and
//	    refund for refund, and the total on the booking is its sum.
//	I9  Hearing anything twice, late, or in another order changes nothing, and
//	    everything gets through in the end.
//
// A1 to A5, the arithmetic, are in internal/pricing/pricing_invariants_test.go.
//
// Three ways of looking for a violation, all through the real entry points
// (money_world_invariants_test.go) against a reference that shares no code
// with the application (money_model_invariants_test.go): every sequence of a
// few steps from each place a booking can be; long random walks over several
// bookings; and everything at once on separate connections, for the locks. A
// violation is reported with the shortest sequence of steps that shows it.
//
// The ordinary run takes a few seconds. For a long one:
//
//	BEALHOUSE_INVARIANTS=30        minutes to spend walking, and as many again
//	                               at most on every sequence
//	BEALHOUSE_INVARIANTS_DEPTH=5   steps in every sequence (4 when long, 1 when not)
//	BEALHOUSE_INVARIANTS_SEED=1    the first walk's seed
//
// What this assumes: the server and Stripe are not both unable to reach each
// other for more than a day after a power cut in the middle of a refund
// (housekeeping), and a pay link in a guest's browser is not opened again more
// than a day after the hold (its token has expired by then). A dispute is won in
// the end; a refund of a payment lost to one is refused for ever.
//
// Not here: two transactions inside one another's way, which one transaction
// cannot show, except in TestMoneyInvariantsAtOnce.

type invariantsRun struct {
	budget time.Duration // zero for the ordinary run
	depth  int
	seed   uint64
}

func invariantsSetting() invariantsRun {
	number := func(name string, otherwise int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return otherwise
	}
	run := invariantsRun{
		budget: time.Duration(number("BEALHOUSE_INVARIANTS", 0)) * time.Minute,
		seed:   uint64(number("BEALHOUSE_INVARIANTS_SEED", 1)),
	}
	usual := 1
	if run.budget > 0 {
		usual = 4
	}
	run.depth = number("BEALHOUSE_INVARIANTS_DEPTH", usual)
	return run
}

// invariantsDB is the test database for as long as the test runs, with the
// application's log off: most of what these tests do is make it complain.
func invariantsDB(t *testing.T) *pgxpool.Pool {
	pool := testdb.Connect(t)
	// The sweeper and the T-7 job read the whole table, and these stays are in
	// the calendar's first weeks.
	testdb.Exclusive(t, pool)
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(was) })
	return pool
}

// opening is a place a booking can be, to try everything from.
type opening struct {
	name           string
	arrives        int
	phone          bool
	nightly        int64
	taxRate, keeps int64
	steps          []step

	two bool // another guest in the room next door, for the same nights
}

func openings() []opening {
	deposit := []step{{verb: "open"}, {verb: "pay"}, {verb: "event"}}
	then := func(more ...step) []step { return append(slices.Clone(deposit), more...) }
	return []opening{
		{name: "holding a room", arrives: 9, nightly: 10_001, taxRate: 8500, keeps: 3000},
		{name: "holding a room for next week", arrives: 5, nightly: 9_999, taxRate: 8500, keeps: 3000,
			steps: []step{{verb: "open"}}},
		{name: "deposit paid", arrives: 9, nightly: 10_001, taxRate: 8500, keeps: 3000, steps: deposit},
		{name: "balance due today", arrives: 8, nightly: 12_345, taxRate: 9000, keeps: 2900,
			steps: then(step{verb: "days pass", n: 1})},
		{name: "balance refused, link and card form both open", arrives: 8, nightly: 10_001, taxRate: 8500, keeps: 3000,
			steps: then(step{verb: "days pass", n: 1}, step{verb: "T-7 job", n: int(cardRefuses)},
				step{verb: "open"}, step{verb: "key in"})},
		{name: "paid in full", arrives: 8, nightly: 10_001, taxRate: 8500, keeps: 3000,
			steps: then(step{verb: "days pass", n: 1}, step{verb: "T-7 job"})},
		{name: "cancelled, a refund of two payments queued", arrives: 8, nightly: 10_001, taxRate: 8500, keeps: 3000,
			steps: then(step{verb: "days pass", n: 1}, step{verb: "T-7 job"}, step{verb: "guest cancels"})},
		{name: "a refund planned, and then half of it given back by hand", arrives: 8, nightly: 10_001, taxRate: 8500, keeps: 3000,
			steps: then(step{verb: "days pass", n: 1}, step{verb: "T-7 job"}, step{verb: "guest cancels"},
				step{verb: "refund job", bad: requestLost}, step{verb: "given by hand", n: 1}, step{verb: "event", n: 2})},
		{name: "a refund written down, its job cut off", arrives: 9, nightly: 10_001, taxRate: 8500, keeps: 3000,
			steps: then(step{verb: "goodwill", n: 1}, step{verb: "refund job", bad: diesAfterCommit})},
		{name: "two balances due today", arrives: 8, nightly: 10_001, taxRate: 8500, keeps: 3000, two: true,
			steps: then(step{verb: "open", who: 1}, step{verb: "pay", who: 1}, step{verb: "event", n: 1}, step{verb: "days pass", n: 1})},
		{name: "phone booking", arrives: 6, phone: true, nightly: 10_001, taxRate: 8500, keeps: 3000},
		{name: "tonight's hold run out, and midnight past", arrives: 0, nightly: 10_001, taxRate: 8500, keeps: 3000,
			steps: []step{{verb: "open"}, {verb: "hold runs out mid-payment"}, {verb: "days pass", n: 1}}},
		{name: "a cent a night", arrives: 9, nightly: 1, taxRate: 0, keeps: 3000, steps: deposit},
	}
}

// start is a world at one opening.
func start(t *testing.T, pool *pgxpool.Pool, o opening) *world {
	w := newWorld(t, pool)
	ready := false
	defer func() {
		if !ready {
			w.rollback() // or closing the pool waits for it for ever
		}
	}()
	w.sell(o.nightly, o.taxRate, o.keeps)
	if what := attempt(func() {
		w.book(roomSold, o.arrives, 2, o.phone)
		if o.two {
			w.book(nextDoor, o.arrives, 2, false)
		}
		w.compare()
		for _, s := range o.steps {
			if !w.do(s) {
				t.Fatalf("%s: %s is not possible", o.name, s)
			}
		}
	}); what != "" {
		t.Fatalf("%s: %s\nafter %s", o.name, what, traced(w.trace))
	}
	ready = true
	return w
}

// nextSteps is everything that could happen next. Some of it turns out not to
// be possible, which do says.
func (w *world) nextSteps() []step {
	var out []step
	add := func(verb string, who, n int) { out = append(out, step{verb: verb, who: who, n: n}) }

	for i, a := range w.books.stays {
		add("open", i, 0)
		add("key in", i, 0)
		for n := range w.forms(a) {
			add("pay", i, n)
			add("refuse", i, n)
			add("form is cancelled in Stripe", i, n)
		}
		add("hold runs out", i, 0)
		add("hold runs out mid-payment", i, 0)
		add("guest cancels", i, 0)
		add("guest looks", i, 0)
		add("guest presses", i, 0)
		add("owner cancels", i, 0)
		for n := range 4 {
			if w.givings < 5 {
				add("goodwill", i, n)
			}
		}
		if w.till.timesByHand(a.code) < 2 {
			for n := range 3 * len(w.paid(a)) {
				add("given by hand", i, n)
			}
		}
		for n := range w.paid(a) {
			add("dispute", i, n)
		}
		add("debit clears", i, 0)
		add("debit bounces", i, 0)
		add("debit is cancelled in Stripe", i, 0)
		if i > 0 {
			if a.arrives > 7 {
				add("days pass", -1, a.arrives-7)
			}
			continue
		}
		add("phone booking", i, 0)
		for _, day := range [...]int{7, 6, 0, -1} {
			if a.arrives > day {
				add("days pass", -1, a.arrives-day)
			}
		}
	}

	for n, e := range w.till.events {
		if e.Took {
			add("event again", -1, n)
			add("event twin", -1, n)
		} else {
			add("event", -1, n)
		}
	}

	add("Stripe's list is read", -1, 0)
	add("the webhook goes dead", -1, 0)
	add("dispute won", -1, 0)

	bad := func(verb string, n int, troubles ...trouble) {
		for _, b := range troubles {
			for at := range 2 {
				out = append(out, step{verb: verb, who: -1, n: n, bad: b, at: at})
			}
		}
	}
	if slices.ContainsFunc(w.books.stays, (*account).dueAtT7) {
		add("T-7 job", -1, int(cardPays))
		add("T-7 job", -1, int(cardRefuses))
		bad("T-7 job", int(cardPays), requestLost, answerLost, diesAfterCall, eventFirst, cancelFirst, othersCancel, diesAfterCommit)
		bad("T-7 job", int(cardRefuses), answerLost, diesAfterCall, eventFirst, cancelFirst, othersCancel, diesAfterCommit)
		add("T-7 job", -1, int(cardSettlesLate))
		bad("T-7 job", int(cardSettlesLate), answerLost, diesAfterCall, cancelFirst)
	}
	for n := range w.waiting() {
		add("refund job", -1, n)
		bad("refund job", n, requestLost, answerLost, diesAfterCall, bankFirst, handFirst, handHeard, undoneThenLost, diesAfterCommit)
		for at := 2; at < 5; at++ {
			out = append(out, step{verb: "refund job", who: -1, n: n, bad: diesAfterCommit, at: at})
		}
	}
	sent := 0
	for _, r := range w.till.refunds {
		if r.State == "sent" {
			add("refund comes back", -1, sent)
			add("refund undone", -1, sent)
			sent++
		}
	}
	add("goodwill again", -1, 0)
	if !w.books.repriced {
		add("prices change", -1, 7_777)
	}
	return out
}

// everySequence walks every sequence of depth steps from w, and after each
// one lets everything settle and looks at how it ended. A state already
// walked on from, with as many steps still to go, is not walked again.
type everySequence struct {
	seen          map[string]int
	until         time.Time
	tried, states int
	cut           bool
	found         map[string]string // rule and wording → shortest trace seen
}

func (x *everySequence) from(w *world, depth int) {
	for _, s := range w.nextSteps() {
		if !x.until.IsZero() && time.Now().After(x.until) {
			x.cut = true
			return
		}
		child := w.fork()
		did := false
		what := attempt(func() { did = child.do(s) })
		x.tried++
		if what == "" && did {
			state := child.state()
			left, seen := x.seen[state]
			if !seen {
				x.states++
				end := child.fork()
				what = attempt(end.settle)
				if what != "" {
					child.trace = end.trace
				}
				end.rollback()
			}
			if what == "" && (!seen || left < depth-1) {
				x.seen[state] = depth - 1
				if depth > 1 {
					x.from(child, depth-1)
				}
			}
		}
		if what != "" {
			x.report(what, child.trace)
		}
		child.rollback()
	}
}

// report keeps the shortest way to each kind of violation.
func (x *everySequence) report(what string, trace []step) {
	kind := digits.Replace(what)
	if was, ok := x.found[kind]; !ok || len(traced(trace)) < len(was) {
		x.found[kind] = what + "\n  after: " + traced(trace)
	}
}

var digits = strings.NewReplacer("0", "", "1", "", "2", "", "3", "", "4", "", "5", "", "6", "", "7", "", "8", "", "9", "")

func TestMoneyInvariantsEverySequence(t *testing.T) {
	pool := invariantsDB(t)
	run := invariantsSetting()
	places := openings()
	total := time.Now()
	for i, o := range places {
		t.Run(o.name, func(t *testing.T) {
			x := &everySequence{seen: map[string]int{}, found: map[string]string{}}
			if run.budget > 0 {
				// What is left, shared out over the places still to come.
				left := run.budget - time.Since(total)
				x.until = time.Now().Add(left / time.Duration(len(places)-i))
			}
			began, day := time.Now(), civil.Today()
			w := start(t, pool, o)
			defer w.rollback()
			// Shortest first, so what is found is found by its shortest way and
			// a run cut short has still done every sequence up to some length.
			done := 0
			for depth := 1; depth <= run.depth && !x.cut && len(x.found) == 0; depth++ {
				x.from(w, depth)
				if !x.cut {
					done = depth
				}
			}
			if civil.Today() != day {
				t.Skip("midnight passed at the inn, and every date here moved")
			}
			t.Logf("every sequence of %d steps: %d steps tried, %d different states settled, %s",
				done, x.tried, x.states, time.Since(began).Round(time.Millisecond))
			for _, f := range x.found {
				t.Errorf("%s: %s", o.name, f)
			}
		})
	}
}

// I2 at its narrowest. Every payment this site opens is for exactly what is due
// (I1), so no sequence above ever brings less; this one does, a cent less and
// all but a cent less, and the stay has to wait for the rest.
func TestMoneyInvariantAShortPaymentConfirmsNothing(t *testing.T) {
	pool := invariantsDB(t)
	short := func(o opening, by int64) {
		w := newWorld(t, pool)
		defer w.rollback()
		w.sell(o.nightly, o.taxRate, o.keeps)
		if what := attempt(func() {
			a := w.book(roomSold, o.arrives, 2, false)
			w.do(step{verb: "open"})
			w.till.payments[0].Cents -= by
			w.do(step{verb: "pay"})
			w.do(step{verb: "event"})
			if a.status != "pending" || a.gross() != a.dueAtBooking()-by {
				t.Fatalf("the books themselves are wrong: %s", a.dump())
			}
			if !w.do(step{verb: "open"}) || !w.do(step{verb: "pay"}) || !w.do(step{verb: "event", n: 1}) {
				t.Fatalf("the rest cannot be paid: %s", a.dump())
			}
			if a.status != "confirmed" {
				t.Fatalf("paid in two parts and still %s", a.status)
			}
			w.settle()
		}); what != "" {
			t.Errorf("%s, %d short: %s\nafter: %s", o.name, by, what, traced(w.trace))
		}
	}
	for _, o := range openings()[:2] {
		short(o, 1)
		short(o, 5_000)
	}
}

// ---------------------------------------------------------------------------
// Walks
// ---------------------------------------------------------------------------

// walk is a world drawn at random, and the steps taken in it.
type walk struct {
	nightly, taxRate, keeps int64
	stays                   []stayDrawn
	steps                   []step
}

type stayDrawn struct {
	room            string
	arrives, nights int
	phone           bool
}

func drawWalk(r *rand.Rand) walk {
	pick := func(of ...int64) int64 { return of[r.IntN(len(of))] }
	out := walk{
		nightly: pick(1, 2, 3, 99, 10_001, 12_500, 1+r.Int64N(100), 1+r.Int64N(80_000), 1+r.Int64N(80_000)),
		taxRate: pick(0, 8500, 8500, 9000, r.Int64N(25_001)),
		keeps:   pick(0, 2900, 3000, 3000, r.Int64N(100_000)),
	}
	for range 1 + r.IntN(3) {
		out.stays = append(out.stays, stayDrawn{
			room:    []string{roomSold, roomSold, nextDoor}[r.IntN(3)],
			arrives: []int{1, 3, 7, 8, 8, 9, 9, 10, 14}[r.IntN(9)],
			nights:  1 + r.IntN(3),
			phone:   r.IntN(5) == 0,
		})
	}
	// Most guests simply pay; what is interesting comes after.
	heard := 0
	for i, s := range out.stays {
		if s.phone || r.IntN(4) == 0 {
			continue
		}
		out.steps = append(out.steps, step{verb: "open", who: i}, step{verb: "pay", who: i}, step{verb: "event", who: -1, n: heard})
		heard++
	}
	if r.IntN(2) == 0 {
		next := 0
		for _, s := range out.stays {
			if s.arrives > 7 && (next == 0 || s.arrives-7 < next) {
				next = s.arrives - 7
			}
		}
		if next > 0 {
			out.steps = append(out.steps, step{verb: "days pass", who: -1, n: next})
		}
	}
	return out
}

// begin builds the walk's world.
func (k walk) begin(t *testing.T, pool *pgxpool.Pool) (*world, string) {
	w := newWorld(t, pool)
	w.sell(k.nightly, k.taxRate, k.keeps)
	what := attempt(func() {
		for _, s := range k.stays {
			w.book(s.room, s.arrives, s.nights, s.phone)
		}
		w.matchJobs()
		w.compare()
	})
	return w, what
}

// take is one step of a walk: on a savepoint, kept only if the step was one.
func (w *world) take(s step) (did bool, what string) {
	child := w.fork()
	what = attempt(func() { did = child.do(s) })
	if what == "" && !did {
		child.rollback()
		return false, ""
	}
	if what == "" {
		child.keep()
	}
	w.till, w.gateway, w.books, w.lastJob = child.till, child.till, child.books, child.lastJob
	w.compared = child.compared
	w.trace, w.give, w.givings, w.deaf = child.trace, child.give, child.givings, child.deaf
	w.till.powerCut = func() { w.dead = true }
	return true, what
}

// weights is how often a walk does each thing, when it can: mostly what moves
// the money on, so that a walk gets somewhere, and the rest now and then.
var weights = map[string]int{
	"open": 6, "key in": 3, "pay": 10, "refuse": 2, "event": 12, "event again": 1, "event twin": 1,
	"hold runs out": 1, "hold runs out mid-payment": 2, "phone booking": 1, "days pass": 3,
	"T-7 job": 14, "debit clears": 4, "debit bounces": 4, "refund job": 12, "refund comes back": 3,
	"guest cancels": 2, "guest looks": 2, "guest presses": 2, "owner cancels": 1,
	"goodwill": 3, "goodwill again": 1, "given by hand": 3, "prices change": 1,
	"refund undone": 2, "dispute": 1, "dispute won": 2, "form is cancelled in Stripe": 1, "debit is cancelled in Stripe": 1,
	"Stripe's list is read": 3, "the webhook goes dead": 1,
}

// weigh draws what to do, then which of the ways to do it.
func weigh(r *rand.Rand, steps []step) step {
	ways := map[string][]step{}
	var verbs []string
	total := 0
	for _, s := range steps {
		if ways[s.verb] == nil {
			verbs = append(verbs, s.verb)
			total += weights[s.verb]
		}
		ways[s.verb] = append(ways[s.verb], s)
	}
	n := r.IntN(total)
	for _, v := range verbs {
		if n -= weights[v]; n < 0 {
			of := ways[v]
			// Half the time nothing goes wrong with it.
			if plain := slices.DeleteFunc(slices.Clone(of), func(s step) bool { return s.bad != noTrouble }); len(plain) > 0 && r.IntN(2) == 0 {
				of = plain
			}
			if v == "days pass" && r.IntN(4) > 0 {
				// As far as the next thing the calendar brings, mostly.
				return slices.MinFunc(of, func(x, y step) int { return x.n - y.n })
			}
			return of[r.IntN(len(of))]
		}
	}
	return steps[0]
}

// random takes the steps the walk was drawn with and up to n more, writing down
// each one taken.
func (k *walk) random(w *world, r *rand.Rand, n int) string {
	drawn := k.steps
	k.steps = nil
	for _, s := range drawn {
		did, what := w.take(s)
		if did {
			k.steps = append(k.steps, s)
		}
		if what != "" {
			return what
		}
	}
	n += len(k.steps)
	for tries := 0; len(k.steps) < n && tries < 4*n; tries++ {
		s := weigh(r, w.nextSteps())
		did, what := w.take(s)
		if did {
			k.steps = append(k.steps, s)
		}
		if what != "" {
			return what
		}
	}
	return attempt(w.settle)
}

// again walks the same steps, leaving out any that are no longer possible.
func (k walk) again(t *testing.T, pool *pgxpool.Pool) string {
	w, what := k.begin(t, pool)
	defer w.rollback()
	for i := 0; what == "" && i < len(k.steps); i++ {
		_, what = w.take(k.steps[i])
	}
	if what == "" {
		what = attempt(w.settle)
	}
	return what
}

// shortest leaves out every step and every booking the violation does not need.
func (k walk) shortest(t *testing.T, pool *pgxpool.Pool, what string) (walk, string) {
	rule := what[:2]
	same := func(try walk) bool {
		if got := try.again(t, pool); strings.HasPrefix(got, rule) {
			k, what = try, got
			return true
		}
		return false
	}
	for size := max(len(k.steps)/2, 1); size > 0; size /= 2 {
		for at := 0; at < len(k.steps); {
			try := k
			try.steps = slices.Delete(slices.Clone(k.steps), at, min(at+size, len(k.steps)))
			if !same(try) {
				at += size
			}
		}
	}
	for len(k.stays) > 1 {
		try := k
		try.stays = k.stays[:len(k.stays)-1]
		if !same(try) {
			break
		}
	}
	return k, what
}

func (k walk) String() string {
	return fmt.Sprintf("%d a night, tax %d, keeps %d, stays %+v\n  steps: %s", k.nightly, k.taxRate, k.keeps, k.stays, traced(k.steps))
}

func TestMoneyInvariantsRandomWalks(t *testing.T) {
	pool := invariantsDB(t)
	run := invariantsSetting()

	walks, length := 15, 25
	if run.budget > 0 {
		walks, length = 1<<30, 35
	}
	began := time.Now()
	steps, done := 0, 0
	verbs := map[string]int{}
	for i := range walks {
		if run.budget > 0 && time.Since(began) > run.budget {
			break
		}
		seed := run.seed + uint64(i)
		day := civil.Today()
		r := rand.New(rand.NewPCG(seed, 2027))
		k := drawWalk(r)
		w, what := k.begin(t, pool)
		if what == "" {
			what = k.random(w, r, length)
		}
		w.rollback()
		if civil.Today() != day {
			continue
		}
		done++
		steps += len(k.steps)
		for _, s := range k.steps {
			verbs[s.verb]++
		}
		if what != "" {
			short, why := k.shortest(t, pool, what)
			t.Errorf("walk %d: %s\nat its shortest: %s\n  %s", seed, what, why, short)
			if run.budget == 0 {
				return
			}
		}
	}
	t.Logf("%d walks from seed %d, %d steps, %s: %v", done, run.seed, steps, time.Since(began).Round(time.Millisecond), verbs)
}
