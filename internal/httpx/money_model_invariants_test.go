package httpx

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The reference the real code is compared with: what each booking should be,
// worked out from the inn's rules as an owner would state them. It shares no
// code with the application and never reads its database, so the two agree only
// if both are right, or both wrong in the same way.
//
// It knows money by what the inn has been told of it. A payment counts from
// the moment the inn records it, and a refund from the moment it is promised.

// books is every booking of one run.
type books struct {
	stays []*account

	// keeps is the processor's cut kept back from refunds, in hundred-
	// thousandths, as the owner's settings hold it.
	keeps int64

	repriced bool // the owner has changed the prices and the tax
}

// account is one booking.
type account struct {
	name, code, room string

	total, deposit int64

	// atArrival is a stay that owes everything at booking: under eight days'
	// notice. phone is one the owner wrote down, with nothing charged by itself.
	allAtBooking, phone bool

	arrives, nights int // days from today

	status string // pending, confirmed, cancelled, expired
	holds  bool   // the room is off sale for this booking
	opened bool   // a payment was opened, which buys a lapsed hold some grace

	taken   []taken
	refused bool // T-7 refused, waiting for somebody to pay
	debit   bool // T-7 accepted and not settled

	promises []*promise

	// byHand is what the inn has heard of its own refunds in Stripe's dashboard,
	// by refund; zero for one that came back.
	byHand map[string]int64

	// quoted is the refund on the guest's screen since they last looked, or -1.
	quoted int64

	// told is every figure a letter has named as going back.
	told []string
}

type taken struct {
	payment string
	cents   int64
}

// promise is one refund the inn has decided on: the figure, and what became
// of it.
type promise struct {
	cents int64
	why   string // cancelled, duplicate, goodwill, too late, room lost

	// everything is a refund of all that is held, whatever that is by the time
	// it goes.
	everything bool

	job     int64  // the queued job carrying it
	request string // what the processor hears it called
	done    bool
	written int64 // what of it the ledger has
	cameTo  int64 // that, less what is known to have come back
	named   string
	letter  bool // the "refund sent" letter has been written
}

const (
	letterCancelled = "cancellation_refund"
	letterSent      = "refund_sent"
)

func (b *books) clone() *books {
	out := &books{keeps: b.keeps, repriced: b.repriced}
	for _, a := range b.stays {
		c := *a
		c.taken = slices.Clone(a.taken)
		c.told = slices.Clone(a.told)
		c.byHand = maps.Clone(a.byHand)
		c.promises = nil
		for _, p := range a.promises {
			q := *p
			c.promises = append(c.promises, &q)
		}
		out.stays = append(out.stays, &c)
	}
	return out
}

func (b *books) byCode(code string) *account {
	for _, a := range b.stays {
		if a.code == code {
			return a
		}
	}
	return nil
}

// gross is everything ever taken for a stay.
func (a *account) gross() int64 {
	var sum int64
	for _, t := range a.taken {
		sum += t.cents
	}
	return sum
}

// handed is what is known to have gone back from Stripe's dashboard.
func (a *account) handed() int64 {
	var sum int64
	for _, cents := range a.byHand {
		sum += cents
	}
	return sum
}

// held is what the inn still has and has not promised to anybody. Given back by
// hand as well as promised, the same money can be counted twice over.
func (a *account) held() int64 {
	left := a.gross() - a.handed()
	for _, p := range a.promises {
		switch {
		case p.done:
			left -= p.cameTo
		case p.everything:
			return 0
		default:
			left -= p.cents
		}
	}
	return max(left, 0)
}

// dueAtBooking is what has to arrive before the stay is confirmed.
func (a *account) dueAtBooking() int64 {
	switch {
	case a.phone:
		return 0
	case a.allAtBooking:
		return a.total
	}
	return a.deposit
}

// scheduled is a stay whose balance comes off the card by itself at T-7.
func (a *account) scheduled() bool { return !a.phone && !a.allAtBooking }

// dueAtT7 is a balance the T-7 job should take today.
func (a *account) dueAtT7() bool {
	return a.status == "confirmed" && a.scheduled() && a.arrives <= 7 &&
		a.gross() < a.total && !a.refused && !a.debit
}

// toPay is what a payment opened now is for, or zero when none may be.
func (b *books) toPay(a *account) int64 {
	switch {
	case a.status == "pending" && !b.roomGone(a):
		return a.dueAtBooking() - a.gross()
	case a.status == "confirmed" && (!a.scheduled() || a.refused):
		return max(a.total-a.gross(), 0)
	}
	return 0
}

// roomGone reports whether another booking has any of the nights.
func (b *books) roomGone(a *account) bool {
	for _, o := range b.stays {
		if o != a && o.holds && o.room == a.room &&
			o.arrives < a.arrives+a.nights && a.arrives < o.arrives+o.nights {
			return true
		}
	}
	return false
}

// cancelling is what a guest gets back by cancelling today: everything they
// paid less the processor's cut; or in the last seven days, no more than what
// they paid past half the total. What has already gone back to them, or is on
// its way, comes off, and the inn is never left holding less than the cut.
func (b *books) cancelling(a *account) int64 {
	paid := min(a.gross(), a.total) // a duplicate payment has its own promise
	back := paid * (100_000 - b.keeps) / 100_000
	cut := paid - back
	if a.arrives < 7 {
		back = min(back, paid-(a.total+1)/2)
	}
	return max(min(back, a.held()-cut), 0)
}

// heardByHand is Stripe's word on a refund made in its dashboard: how much of it
// still stands.
func (a *account) heardByHand(refund string, cents int64) {
	if a.byHand == nil {
		a.byHand = map[string]int64{}
	}
	a.byHand[refund] = cents
}

func (a *account) promise(p promise) {
	a.promises = append(a.promises, &p)
}

// tell writes down a letter naming a figure.
func (a *account) tell(letter string, cents int64) {
	a.told = append(a.told, fmt.Sprintf("%s %s", letter, inDollars(cents)))
}

func inDollars(cents int64) string {
	whole := fmt.Sprint(cents / 100)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return fmt.Sprintf("$%s.%02d", whole, cents%100)
}

// cancel is the guest, or the owner for them, cancelling a confirmed stay.
func (b *books) cancel(a *account) {
	back := b.cancelling(a)
	a.status, a.holds = "cancelled", false
	if back > 0 {
		a.promise(promise{cents: back, why: "cancelled"})
	}
	a.tell(letterCancelled, back)
}

// take is a payment the inn has just learned of.
func (b *books) take(a *account, payment string, cents int64) {
	for _, t := range a.taken {
		if t.payment == payment {
			return // heard already
		}
	}
	before := a.gross()
	a.taken = append(a.taken, taken{payment, cents})
	if a.gross() >= a.total {
		a.refused = false
	}
	a.debit = false

	switch {
	case a.status == "cancelled":
		// Nothing to pay for any more: straight back, all of it.
		a.promise(promise{cents: cents, why: "too late"})
		a.tell(letterCancelled, cents)
		return
	case a.gross() < a.dueAtBooking():
		return
	case a.status == "confirmed":
	case !a.holds && (a.arrives < 0 || b.roomGone(a)):
		// The room is somebody else's, or the arrival has gone by. The inn
		// cannot give them the stay, so it keeps nothing.
		a.status = "cancelled"
		a.promise(promise{cents: a.held(), why: "room lost", everything: true})
		a.tell(letterCancelled, a.gross())
		return
	default:
		a.status, a.holds = "confirmed", true
	}

	// Paid past the total: the part that is too much goes back.
	if over := a.gross() - max(a.total, before); over > 0 {
		a.promise(promise{cents: over, why: "duplicate"})
	}
}

// lapse is a hold run out with nobody at the card form any more.
func (a *account) lapse() {
	if a.status == "pending" {
		a.status, a.holds = "expired", false
	}
}

// dump is the books as text, for a failure and for telling states apart.
func (b *books) dump() string {
	out := fmt.Sprintf("keeps %d repriced %v\n", b.keeps, b.repriced)
	for _, a := range b.stays {
		out += a.dump() + "\n"
	}
	return out
}

func (a *account) dump() string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s %s total %d deposit %d all %v phone %v arrives %d+%d %s holds %v opened %v refused %v debit %v quoted %d taken",
		a.name, a.room, a.total, a.deposit, a.allAtBooking, a.phone, a.arrives, a.nights, a.status, a.holds,
		a.opened, a.refused, a.debit, a.quoted)
	for _, t := range a.taken {
		fmt.Fprintf(&out, " %s:%d", strings.ReplaceAll(t.payment, a.code, a.name), t.cents)
	}
	fmt.Fprintf(&out, " | by hand %d of %d", a.handed(), len(a.byHand))
	for i, p := range a.promises {
		fmt.Fprintf(&out, " | promise %d: %d %s all %v done %v written %d came to %d letter %v",
			i, p.cents, p.why, p.everything, p.done, p.written, p.cameTo, p.letter)
	}
	return out.String()
}
