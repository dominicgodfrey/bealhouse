package dates_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/availability"
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/occupancy"
	"bealhouse/internal/payments"
)

// One room over a handful of nights, and everything that can take it or give it
// back, in every order.
//
// What must be true after every step, whatever came before:
//
//  1. A night in a room has at most one holder: a guest's hold, a booking, or
//     the owner's block.
//  2. A checkout day is never a night: a stay from the 3rd to the 5th has the
//     3rd and the 4th, and somebody else can arrive on the 5th.
//  3. A confirmed stay has all of its nights and a held booking all of its; a
//     cancelled or an expired one has none.
//  4. A claim succeeds when every night of it is free and the rules for whoever
//     is asking allow it, and only then; a refused one changes nothing.
//  5. A hold ends or becomes a booking: paid in time it is the stay, and left
//     alone it is swept, from any state the room can be in.
//  6. A stay that is cancelled, or expires, gives its nights back at once. An
//     expired one can only come back by being paid for while every night of it
//     is still free; a cancelled one never.
//  7. Blocking and unblocking touch blocks and nothing else.

// taken is one stay, or one block, as the reference sees it.
type taken struct {
	what     string // "guest", "phone" or "block"
	from, to int    // nights into the world, half-open

	status  string // a stay's
	has     string // what it has the nights as: "", "hold", "booking", "block"
	lapsed  bool   // a hold whose fifteen minutes are up and is not swept yet
	paying  bool   // a payment has been opened
	overdue bool   // ...so long ago that the sweeper stops waiting for it
	full    bool   // all due at booking, the arrival being under eight days off
	paid    int    // payments landed: a guest's deposit then balance; or everything at once, as two

	code string // a booking's
	id   int64  // a block's
}

func (x taken) overlaps(from, to int) bool { return x.has != "" && x.from < to && from < x.to }

func (x taken) key() string {
	return fmt.Sprintf("%s %d-%d %s %s %t %t %t %t %d", x.what, x.from, x.to, x.status, x.has, x.lapsed, x.paying, x.overdue, x.full, x.paid)
}

// ledger is the whole reference state of the room.
type ledger []taken

func (l ledger) key() string {
	keys := make([]string, len(l))
	for i, x := range l {
		keys[i] = x.key()
	}
	slices.Sort(keys)
	return strings.Join(keys, "|")
}

func (l ledger) free(from, to, except int) bool {
	for i, x := range l {
		if i != except && x.overlaps(from, to) {
			return false
		}
	}
	return true
}

func (l ledger) anyLapsed() bool {
	return slices.ContainsFunc(l, func(x taken) bool { return x.lapsed })
}

func (l ledger) swept() ledger {
	out := slices.Clone(l)
	for i := range out {
		x := &out[i]
		if x.lapsed {
			x.has, x.lapsed = "", false
		}
		if x.status == "pending" && x.has == "" && (!x.paying || x.overdue) {
			x.status = "expired"
		}
	}
	return out
}

// step is one thing somebody does. who indexes the ledger, for the ones done to
// something already there.
type step struct {
	does     string
	from, to int
	who      int
}

func (s step) String() string {
	switch s.does {
	case "hold", "phone", "block":
		return fmt.Sprintf("%s nights %d to %d", s.does, s.from, s.to)
	case "sweep":
		return s.does
	}
	return fmt.Sprintf("%s #%d", s.does, s.who+1)
}

// The answers a step can get.
const (
	done     = "done"
	refused  = "refused"  // an ordinary refusal
	refunded = "refunded" // a payment taken and sent back
)

// minStay is the shortest stay sold on the website arriving on a night: two,
// and three on night 2, so a stay passing through night 2 differs from one
// that starts there.
func minStay(arriving int) int {
	if arriving == 2 {
		return 3
	}
	return 2
}

// then is the reference's own account of a step taken on a day: what the room
// looks like afterwards and what whoever did it is told.
func (l ledger) then(s step, today int) (ledger, string) {
	out := slices.Clone(l)
	switch s.does {
	case "hold":
		if s.from < today || s.to-s.from < minStay(s.from) || !l.free(s.from, s.to, -1) {
			return out, refused
		}
		return append(out, taken{what: "guest", from: s.from, to: s.to, status: "pending", has: "hold", full: s.from-today < 8}), done
	case "phone":
		if s.from < today || !l.free(s.from, s.to, -1) {
			return out, refused
		}
		return append(out, taken{what: "phone", from: s.from, to: s.to, status: "confirmed", has: "booking"}), done
	case "block":
		if !l.free(s.from, s.to, -1) {
			return out, refused
		}
		return append(out, taken{what: "block", from: s.from, to: s.to, has: "block"}), done
	case "sweep":
		return l.swept(), done
	}

	x := &out[s.who]
	switch s.does {
	case "unblock":
		if x.what != "block" || x.has == "" {
			return out, refused
		}
		x.has = ""
	case "open the payment for":
		switch {
		case x.has == "" && x.from < today:
			// The first of its nights is over, and the hold went with it.
			return out, refused
		case x.status == "pending" && l.free(x.from, x.to, s.who):
			x.paying, x.overdue = true, false
		case x.what == "phone" && x.status == "confirmed" && x.paid == 0:
		default:
			return out, refused
		}
	case "pay for":
		x.paid++
		if x.full {
			x.paid = 2
		}
		switch {
		case x.status == "cancelled":
			return out, refunded
		case x.has == "" && (x.from < today || !l.free(x.from, x.to, s.who)):
			// Nobody can be given a night somebody else has, or one that is over.
			x.status, x.lapsed = "cancelled", false
			return out, refunded
		}
		x.status, x.has, x.lapsed = "confirmed", "booking", false
	case "cancel":
		if x.status != "confirmed" || x.from <= today {
			return out, refused
		}
		x.status, x.has = "cancelled", ""
	case "run out":
		x.lapsed = true
	case "give up waiting for":
		x.overdue = true
	}
	return out, done
}

// steps is everything that can happen next. A payment is offered to every
// booking that has one left to make, whatever state it is in, because a slow
// bank decides when it lands and not the inn; cancelling is offered to every
// booking, and unblocking to everything.
func (l ledger) steps(nights, most, today int) []step {
	var out []step
	if len(l) < most {
		for from := range nights {
			for to := from + 1; to <= nights; to++ {
				for _, does := range []string{"hold", "phone", "block"} {
					out = append(out, step{does: does, from: from, to: to})
				}
			}
		}
	}
	for i, x := range l {
		if x.what == "block" {
			if x.has != "" {
				out = append(out, step{does: "unblock", who: i})
			}
			continue
		}
		out = append(out, step{does: "cancel", who: i})
		out = append(out, step{does: "open the payment for", who: i})
		if x.has != "" {
			out = append(out, step{does: "unblock", who: i})
		}
		if x.what == "guest" && x.paid < 2 || x.what == "phone" && x.paid < 1 {
			out = append(out, step{does: "pay for", who: i})
		}
		if x.has == "hold" && !x.lapsed {
			out = append(out, step{does: "run out", who: i})
		}
		if x.status == "pending" && x.paying && !x.overdue {
			out = append(out, step{does: "give up waiting for", who: i})
		}
	}
	return append(out, step{does: "sweep"})
}

// innWorld is the real room the reference is compared with.
type innWorld struct {
	t      *testing.T
	ctx    context.Context
	room   room
	start  night // night 0
	nights int
	most   int // how many stays and blocks a history may contain
	today  int // which night it is: before the first is negative

	trail   []string
	checked map[string]bool // states whose slower checks have been done
	visited map[string]bool // closure only
	steps   int
	charges int
	budget  int       // steps left in this transaction
	later   []journey // and where to go on from in another
}

func (w *innWorld) night(n int) night { return w.start + night(n) }

func (w *innWorld) fail(format string, a ...any) {
	w.t.Helper()
	w.t.Fatalf("%s\nafter:\n  %s", fmt.Sprintf(format, a...), strings.Join(w.trail, "\n  "))
}

// do runs a step against the application, and answers what it said.
func (w *innWorld) do(tx pgx.Tx, l ledger, s step) (string, taken) {
	w.t.Helper()
	ctx, q := w.ctx, db.New(tx)
	ops := ownersConsole(tx)
	var got taken
	var bad console.BadRequest

	answer := func(err error, ordinary ...error) string {
		if err == nil {
			return done
		}
		if errors.As(err, &bad) {
			return refused
		}
		for _, o := range ordinary {
			if errors.Is(err, o) {
				return refused
			}
		}
		w.fail("%s broke: %v", s, err)
		return ""
	}

	switch s.does {
	case "hold":
		made, err := booking.Create(ctx, tx, hold(w.room.slug, w.night(s.from), w.night(s.to), 1))
		got.code = made.Code
		return answer(err, booking.ErrRoomUnavailable, occupancy.ErrRoomTaken, availability.ErrCheckinInPast), got
	case "phone":
		made, err := ops.CreateBooking(ctx, manual(w.room.slug, w.night(s.from), w.night(s.to), 1))
		got.code = made.Code
		return answer(err), got
	case "block":
		// One statement on its own connection in real life, so a refusal takes
		// nothing else down with it; here that takes a savepoint.
		sp, err := tx.Begin(ctx)
		if err != nil {
			w.fail("a savepoint: %v", err)
		}
		got.id, err = ownersConsole(sp).Block(ctx, console.NewBlock{
			RoomID: w.room.id, From: w.night(s.from).String(), To: w.night(s.to).String(),
		})
		if err != nil {
			_ = sp.Rollback(ctx)
		} else if err := sp.Commit(ctx); err != nil {
			w.fail("releasing the savepoint: %v", err)
		}
		return answer(err), got
	case "sweep":
		_, _, err := booking.Sweep(ctx, q)
		return answer(err), got
	}

	x := l[s.who]
	switch s.does {
	case "unblock":
		id := x.id
		if x.what != "block" {
			// The owner's button, given the row a stay has the room by.
			if err := tx.QueryRow(ctx, `
				SELECT o.id FROM room_occupancy o JOIN bookings b ON b.id = o.booking_id
				WHERE b.code = $1`, x.code).Scan(&id); err != nil {
				w.fail("finding what %s has the room by: %v", x.code, err)
			}
		}
		return answer(ops.Unblock(ctx, id), console.ErrNotFound), got
	case "open the payment for":
		_, err := payments.Open(ctx, q, cards{}, x.code)
		return answer(err, payments.ErrNotPayable, payments.ErrNothingToPay), got
	case "cancel":
		_, err := payments.Cancel(ctx, tx, x.code, civil.Today())
		return answer(err, payments.ErrNotCancellable, payments.ErrStayUnderway), got
	case "pay for":
		b, err := booking.Get(ctx, q, x.code)
		if err != nil {
			w.fail("reading %s: %v", x.code, err)
		}
		w.charges++
		in := payments.Charge{
			BookingCode: x.code, StripeID: fmt.Sprintf("pi_invariant_%d", w.charges),
			Kind: payments.KindDeposit, AmountCents: b.ChargeNowCents,
		}
		if x.full {
			in.Kind = payments.KindFull
		}
		if x.what == "phone" || x.paid > 0 {
			in.Kind, in.AmountCents = payments.KindBalance, b.Quote.TotalCents-b.PaidCents
		}
		res, err := payments.RecordCharge(ctx, tx, in)
		if err == nil && res.Outcome == payments.RefundDue {
			return refunded, got
		}
		if err == nil && res.Outcome != payments.Confirmed {
			w.fail("%s: the payment came out %q", s, res.Outcome)
		}
		return answer(err), got
	case "run out":
		mustExec(w.t, ctx, tx, `
			UPDATE room_occupancy SET expires_at = now() - interval '1 second'
			WHERE kind = 'hold' AND booking_id = (SELECT id FROM bookings WHERE code = $1)`, x.code)
	case "give up waiting for":
		mustExec(w.t, ctx, tx, "UPDATE bookings SET payment_started_at = now() - interval '1 day' WHERE code = $1", x.code)
	}
	return done, got
}

// difference reads the room back and compares it with a ledger: every holder of
// every night, and every booking's status. Empty when they agree.
func (w *innWorld) difference(tx pgx.Tx, l ledger) string {
	w.t.Helper()
	rows, err := tx.Query(w.ctx, `
		SELECT coalesce(b.code, 'block ' || o.id), o.kind,
		       lower(o.during) - $2::date, upper(o.during) - $2::date,
		       coalesce(o.expires_at <= now(), false)
		FROM room_occupancy o LEFT JOIN bookings b ON b.id = o.booking_id
		WHERE o.room_id = $1
		ORDER BY 1`, w.room.id, w.start.civil())
	if err != nil {
		w.fail("reading the room: %v", err)
	}
	holder := make([]string, w.nights)
	var real []string
	var who, kind string
	var from, to int
	var lapsed bool
	if _, err := pgx.ForEachRow(rows, []any{&who, &kind, &from, &to, &lapsed}, func() error {
		real = append(real, fmt.Sprintf("%s: %s of nights %d to %d, lapsed %t", who, kind, from, to, lapsed))
		// Invariant 1, straight from the rows: no night twice.
		for n := max(from, 0); n < min(to, w.nights); n++ {
			if holder[n] != "" {
				w.fail("night %d belongs to both %s and %s", n, holder[n], who)
			}
			holder[n] = who
		}
		return nil
	}); err != nil {
		w.fail("reading the room: %v", err)
	}

	var want, wantStatus, codes []string
	for _, x := range l {
		who := x.code
		if x.what == "block" {
			who = fmt.Sprintf("block %d", x.id)
		} else {
			codes = append(codes, x.code)
			wantStatus = append(wantStatus, x.code+" "+x.status)
		}
		if x.has != "" {
			want = append(want, fmt.Sprintf("%s: %s of nights %d to %d, lapsed %t", who, x.has, x.from, x.to, x.lapsed))
		}
	}
	slices.Sort(want)
	slices.Sort(real)
	if !slices.Equal(want, real) {
		return fmt.Sprintf("the room is held by\n    %s\n  and should be by\n    %s", strings.Join(real, "\n    "), strings.Join(want, "\n    "))
	}

	rows, err = tx.Query(w.ctx, "SELECT code || ' ' || status FROM bookings WHERE code = ANY($1)", codes)
	if err != nil {
		w.fail("reading the bookings: %v", err)
	}
	status, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.fail("reading the bookings: %v", err)
	}
	slices.Sort(status)
	slices.Sort(wantStatus)
	if !slices.Equal(status, wantStatus) {
		return fmt.Sprintf("the bookings are %q and should be %q", status, wantStatus)
	}
	return ""
}

// take does one step on both sides and checks they still agree, answering the
// ledger as it now stands.
//
// A hold that has run out and is not swept yet is the one place two answers are
// right: whoever asks next may find it still there, or may be the one who
// clears it away. Everything after that is as strict as ever.
func (w *innWorld) take(tx pgx.Tx, l ledger, s step) ledger {
	w.t.Helper()
	w.trail = append(w.trail, s.String())
	said, made := w.do(tx, l, s)
	w.trail[len(w.trail)-1] = fmt.Sprintf("%s: %s", s, said)

	var why string
	for i, before := range []ledger{l, l.swept()} {
		if i == 1 && !l.anyLapsed() {
			break
		}
		next, want := before.then(s, w.today)
		if len(next) > len(l) {
			next[len(next)-1].code, next[len(next)-1].id = made.code, made.id
		}
		if said != want {
			why = cmpNonEmpty(why, fmt.Sprintf("the answer was %q and should have been %q", said, want))
			continue
		}
		if diff := w.difference(tx, next); diff != "" {
			why = cmpNonEmpty(why, diff)
			continue
		}
		return next
	}
	w.fail("%s", why)
	return nil
}

func cmpNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// look is the slower half of the checks, once per distinct state: what is on
// sale, what each booking says of itself, what the owner's calendar shows, and
// that left alone every hold here comes to an end.
func (w *innWorld) look(tx pgx.Tx, l ledger) {
	w.t.Helper()
	state := fmt.Sprint(w.today, " ", l.key())
	if w.checked[state] {
		return
	}
	w.checked[state] = true
	ctx, q := w.ctx, db.New(tx)

	w.onSale(q, l)

	for _, x := range l {
		if x.what == "block" {
			continue
		}
		b, err := booking.Get(ctx, q, x.code)
		if err != nil {
			w.fail("reading %s: %v", x.code, err)
		}
		if (b.HoldExpiresAt != nil) != (x.has == "hold") {
			w.fail("%s says its hold runs out at %v, and it has the room as %q", x.code, b.HoldExpiresAt, x.has)
		}
		if b.Status != x.status || b.Checkin != w.night(x.from).String() || b.Checkout != w.night(x.to).String() {
			w.fail("%s reads as %s, %s to %s", x.code, b.Status, b.Checkin, b.Checkout)
		}
	}

	grid, err := ownersConsole(tx).Grid(ctx, w.night(-1).civil(), w.night(w.nights+1).civil())
	if err != nil {
		w.fail("the owner's calendar: %v", err)
	}
	for _, r := range grid.Rooms {
		if r.ID != w.room.id {
			continue
		}
		var shown, want []string
		for _, o := range r.Occupancy {
			shown = append(shown, fmt.Sprintf("%s %s %s", o.Kind, o.StartsOn, o.EndsOn))
		}
		for _, x := range l {
			if x.has != "" {
				want = append(want, fmt.Sprintf("%s %s %s", x.has, w.night(x.from), w.night(x.to)))
			}
		}
		slices.Sort(shown)
		slices.Sort(want)
		if !slices.Equal(shown, want) {
			w.fail("the owner's calendar shows %q, and the room is held as %q", shown, want)
		}
	}

	// The front desk's board for the day: a stay arrives on its first night, is
	// in the house on the others, and leaves on the day it is no longer one.
	board, err := ownersConsole(tx).Today(ctx, w.night(w.today).civil())
	if err != nil {
		w.fail("today's board: %v", err)
	}
	var expected, listed []string
	for _, x := range l {
		if x.status != "confirmed" {
			continue
		}
		switch {
		case x.from == w.today:
			expected = append(expected, x.code+" arrives")
		case x.to == w.today:
			expected = append(expected, x.code+" leaves")
		case x.from < w.today && w.today < x.to:
			expected = append(expected, x.code+" is here")
		}
	}
	for says, stays := range map[string][]console.Stay{" arrives": board.Arrivals, " leaves": board.Departures, " is here": board.InHouse} {
		for _, s := range stays {
			listed = append(listed, s.Code+says)
		}
	}
	slices.Sort(expected)
	slices.Sort(listed)
	if !slices.Equal(expected, listed) {
		w.fail("today's board on night %d says %q, and should say %q", w.today, listed, expected)
	}

	// Left alone: every hold runs out, nobody finishes paying, the sweeper
	// comes round. Nothing is still held or pending.
	sp, err := tx.Begin(ctx)
	if err != nil {
		w.fail("a savepoint: %v", err)
	}
	after := l
	for i, x := range l {
		if x.status == "pending" {
			w.do(sp, l, step{does: "run out", who: i})
			w.do(sp, l, step{does: "give up waiting for", who: i})
			after = slices.Clone(after)
			after[i].status, after[i].has, after[i].lapsed = "expired", "", false
		}
	}
	w.trail = append(w.trail, "everything runs out and is swept")
	if _, _, err := booking.Sweep(ctx, db.New(sp)); err != nil {
		w.fail("sweeping: %v", err)
	}
	if diff := w.difference(sp, after); diff != "" {
		w.fail("%s", diff)
	}
	w.trail = w.trail[:len(w.trail)-1]
	if err := sp.Rollback(ctx); err != nil {
		w.fail("rolling back: %v", err)
	}
}

// onSale checks every stay from a night before the world to a night after it:
// on sale exactly when it is priced, free, and long enough. Nothing outside the
// world has a price. Once for each set of nights taken, since who has them is
// nothing to do with it.
func (w *innWorld) onSale(q *db.Queries, l ledger) {
	w.t.Helper()
	day := w.today
	if !deep() {
		day = max(day, 0) // every day before the first night sells the same
	}
	pattern := fmt.Sprint(day, " nights ")
	for n := range w.nights {
		pattern += fmt.Sprintf("%t %t,", l.free(n, n+1, -1), l.swept().free(n, n+1, -1))
	}
	if w.checked[pattern] {
		return
	}
	w.checked[pattern] = true

	for from := -1; from <= w.nights; from++ {
		for to := from + 1; to <= w.nights+1; to++ {
			for _, owner := range []bool{false, true} {
				res, err := availability.Search(w.ctx, q, availability.Request{
					Checkin: w.night(from).civil(), Checkout: w.night(to).civil(), Guests: 1, Owner: owner,
				})
				if from < w.today && errors.Is(err, availability.ErrCheckinInPast) {
					continue
				}
				if err != nil {
					w.fail("searching nights %d to %d: %v", from, to, err)
				}
				offered := slices.ContainsFunc(res.Rooms, func(r availability.Room) bool { return r.ID == w.room.id })
				sold := func(l ledger) bool {
					return from >= max(0, w.today) && to <= w.nights && l.free(from, to, -1) && (owner || to-from >= minStay(from))
				}
				if offered != sold(l) && offered != sold(l.swept()) {
					w.fail("nights %d to %d (owner %t): on sale is %t, and should be %t", from, to, owner, offered, sold(l))
				}
			}
		}
	}
}

// explore takes every step possible from here, and every one after those, to a
// depth; or, with visited set, until no state is new. Out of budget, it leaves
// the rest of the way from here for another transaction to walk.
func (w *innWorld) explore(tx pgx.Tx, l ledger, path []step, depth int) {
	w.look(tx, l)
	if depth == 0 {
		return
	}
	if w.budget <= 0 {
		w.later = append(w.later, journey{slices.Clone(path), depth})
		return
	}
	for _, s := range l.steps(w.nights, w.most, w.today) {
		sp, err := tx.Begin(w.ctx)
		if err != nil {
			w.fail("a savepoint: %v", err)
		}
		next, on := w.take(sp, l, s), true
		w.steps++
		w.budget--
		if w.visited != nil {
			k := next.key()
			on = !w.visited[k]
			w.visited[k] = true
		}
		if on {
			w.explore(sp, next, append(path, s), depth-1)
		}
		w.trail = w.trail[:len(w.trail)-1]
		if err := sp.Rollback(w.ctx); err != nil {
			w.fail("rolling back: %v", err)
		}
	}
}

// journey is a way into the world that has yet to be explored from.
type journey struct {
	path  []step
	depth int
}

// walk explores a world from its beginning, a fresh transaction for every so
// many steps: Postgres cannot clear up after the undone ones until the
// transaction they were in has ended, and slows to a crawl.
func walk(t *testing.T, pool *pgxpool.Pool, nights, most, depth int, w *innWorld) {
	t.Helper()
	w.later = []journey{{nil, depth}}
	for len(w.later) > 0 {
		from := w.later[len(w.later)-1]
		w.later = w.later[:len(w.later)-1]
		atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			setClock(t, someday.at(10))
			fresh := aWorld(t, ctx, tx, someday+48, nights, most)
			w.t, w.ctx, w.room, w.start, w.nights, w.most, w.today = t, ctx, fresh.room, fresh.start, nights, most, fresh.today
			w.trail, w.budget = nil, 4000
			var l ledger
			for _, s := range from.path {
				l = w.take(tx, l, s)
			}
			w.explore(tx, l, from.path, from.depth)
		})
		if w.steps > 4000 {
			tidy(t, pool)
		}
	}
}

// someday is today in these worlds, and their nights are the last of a February
// with 29 days. Far in the future because the database's clock stays real: a
// hold made here has years left on it, and runs out only when a step says so.
var someday = dayOf(2040, 1, 10)

// aWorld prices one room's nights and nothing else in the inn's calendar.
func aWorld(t *testing.T, ctx context.Context, tx pgx.Tx, start night, nights, most int) *innWorld {
	t.Helper()
	rooms := allRooms(t, ctx, tx)
	w := &innWorld{t: t, ctx: ctx, room: rooms[3%len(rooms)], start: start, today: -48, nights: nights, most: most, checked: map[string]bool{}}
	mustExec(t, ctx, tx, "DELETE FROM jobs")
	mustExec(t, ctx, tx, "DELETE FROM bookings")
	mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
	priceEveryNight(t, ctx, tx, start, start+night(nights), 2)
	for n := range nights {
		mustExec(t, ctx, tx, "UPDATE rate_calendar SET min_stay = $1 WHERE date = $2", minStay(n), w.night(n).civil())
	}
	return w
}

// Every sequence of steps up to a length, shortest first, so the first failure
// is also a shortest one.
func TestEveryShortHistoryOfARoomKeepsItsNightsStraight(t *testing.T) {
	pool := ownHouse(t)
	nights := setting(t, "INVARIANTS_NIGHTS", pick(3, 6))
	longest := setting(t, "INVARIANTS_LENGTH", pick(2, 3))
	w := &innWorld{checked: map[string]bool{}}
	for depth := 1; depth <= longest; depth++ {
		w.steps = 0
		walk(t, pool, nights, longest, depth, w)
		t.Logf("%d nights, every sequence of %d: %d steps, %d distinct states and sets of free nights", nights, depth, w.steps, len(w.checked))
	}
}

// Every state the room can get into with so many stays and blocks in its
// history, and every step out of each of them: not to a length, but until there
// is nothing new.
func TestEveryStateARoomCanReachKeepsItsNightsStraight(t *testing.T) {
	pool := ownHouse(t)
	nights := setting(t, "INVARIANTS_NIGHTS", pick(2, 3))
	most := setting(t, "INVARIANTS_STAYS", pick(1, 3))
	w := &innWorld{checked: map[string]bool{}, visited: map[string]bool{ledger(nil).key(): true}}
	walk(t, pool, nights, most, 1<<30, w)
	t.Logf("%d nights, up to %d stays and blocks: %d states, %d steps", nights, most, len(w.visited), w.steps)
}

// Long random histories, with a crowd: more stays and more steps than either
// test above can enumerate.
func TestLongHistoriesOfARoomKeepItsNightsStraight(t *testing.T) {
	pool := ownHouse(t)
	first := seed(t)
	histories := setting(t, "INVARIANTS_HISTORIES", pick(3, 400))
	length := pick(40, 150)
	steps, states := 0, 0
	for h := range uint64(histories) {
		atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			setClock(t, someday.at(10))
			r := rand.New(rand.NewPCG(first+h, 1))
			w := aWorld(t, ctx, tx, someday+48, 6, length)
			w.trail = []string{fmt.Sprintf("(seed %d)", first+h)}
			var l ledger
			for range length {
				var s step
				// Half claims, half things done to what is there.
				all := l.steps(w.nights, w.most, w.today)
				claims := 3 * w.nights * (w.nights + 1) / 2
				if r.IntN(2) == 0 {
					s = all[r.IntN(claims)]
				} else {
					s = all[claims+r.IntN(len(all)-claims)]
				}
				l = w.take(tx, l, s)
				w.look(tx, l)
			}
			steps, states = steps+length, states+len(w.checked)
		})
		if h%20 == 19 {
			tidy(t, pool)
		}
	}
	t.Logf("%d histories from seed %d, %d steps, %d states", histories, first, steps, states)
}

// The same with the calendar moving: random histories in which the days go by,
// from a fortnight before the first night until after the last. Stays booked a
// week ahead and on the day, holds that outlive midnight, payments that arrive
// after the nights they were for.
func TestWeeksGoByAndTheRoomStaysStraight(t *testing.T) {
	pool := ownHouse(t)
	first := seed(t)
	histories := setting(t, "INVARIANTS_HISTORIES", pick(2, 400))
	steps := 0
	for h := range uint64(histories) {
		atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			r := rand.New(rand.NewPCG(first+h, 4))
			start := someday + 48 + night(37*h)
			w := aWorld(t, ctx, tx, start, 6, 60)
			w.trail = []string{fmt.Sprintf("(seed %d, night 0 is %s)", first+h, start)}
			var l ledger
			for w.today = -13; w.today <= w.nights; w.today++ {
				setClock(t, w.night(w.today).at(0).Add(time.Duration(r.IntN(3))*11*time.Hour))
				w.trail = append(w.trail, fmt.Sprintf("-- %s, night %d", w.night(w.today), w.today))
				w.look(tx, l)
				for range r.IntN(5) {
					all := l.steps(w.nights, w.most, w.today)
					claims := 3 * w.nights * (w.nights + 1) / 2
					s := all[claims+r.IntN(len(all)-claims)]
					if r.IntN(3) == 0 {
						s = all[r.IntN(claims)]
					}
					l = w.take(tx, l, s)
					w.look(tx, l)
					steps++
				}
				// The last instant of the day.
				setClock(t, w.night(w.today+1).at(0).Add(-1))
				if len(l) > 0 {
					all := l.steps(w.nights, w.most, w.today)
					l = w.take(tx, l, all[r.IntN(len(all))])
					steps++
				}
			}
		})
		if h%20 == 19 {
			tidy(t, pool)
		}
	}
	t.Logf("%d histories of three weeks from seed %d, %d steps", histories, first, steps)
}
