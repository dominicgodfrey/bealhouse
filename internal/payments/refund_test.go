package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/email"
	"bealhouse/internal/pricing"
)

// refunder is a Gateway that returns money and remembers what it returned.
type refunder struct {
	seen []RefundRequest
	err  error
}

func (r *refunder) CreateIntent(context.Context, IntentRequest) (Intent, error) {
	return Intent{}, errors.New("not used here")
}

func (r *refunder) ChargeOffSession(context.Context, OffSessionRequest) (Intent, error) {
	return Intent{}, errors.New("not used here")
}

func (r *refunder) Refund(_ context.Context, in RefundRequest) (string, error) {
	r.seen = append(r.seen, in)
	if r.err != nil {
		return "", r.err
	}
	// Keyed the way the real adapter keys its idempotency, so a retry after a
	// partial failure produces the same id here too, and two separate requests
	// produce two refunds.
	return fmt.Sprintf("re_%s_%s_%d", in.Request, in.IntentID, in.AmountCents), nil
}

// The case decision #24 exists for. The guest did not change their mind — the
// inn could not honour the stay — so everything goes back, penalty-free.
func TestMoneyForAResoldRoomIsQueuedForRefund(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)

	// The hold lapses and the room is sold to somebody else while this guest is
	// still on the card form.
	sweepHold(t, ctx, q, tx, made.Code)
	if _, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          day(stayStart),
		Checkout:         day(stayEnd),
		Guests:           2,
		Guest:            booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		AcceptedPolicies: true,
	}); err != nil {
		t.Fatalf("selling the room to somebody else: %v", err)
	}

	got, err := RecordCharge(ctx, tx, deposit(made, "pi_too_late"))
	if err != nil {
		t.Fatalf("recording the payment: %v", err)
	}
	if got.Outcome != RefundDue {
		t.Fatalf("outcome %q, want %q", got.Outcome, RefundDue)
	}
	if got.RefundCents != made.Quote.DepositCents {
		t.Errorf("owed %d back, want the %d paid", got.RefundCents, made.Quote.DepositCents)
	}

	// The refund is a queued job, not a value the caller was trusted to act on.
	// RecordCharge is idempotent, so a caller that failed to issue it would get
	// AlreadyApplied on the redelivery and the money would never go back.
	if n := queuedRefunds(t, ctx, tx, made.Code); n != 1 {
		t.Fatalf("%d refunds queued, want 1", n)
	}

	// Now run it.
	gw := &refunder{}
	if err := Refund(ctx, tx, gw, made.Code, "test", 0); err != nil {
		t.Fatalf("refunding: %v", err)
	}

	if len(gw.seen) != 1 {
		t.Fatalf("%d refunds sent, want 1", len(gw.seen))
	}
	if gw.seen[0].AmountCents != made.Quote.DepositCents {
		t.Errorf("refunded %d, want the %d paid", gw.seen[0].AmountCents, made.Quote.DepositCents)
	}
	if gw.seen[0].IntentID != "pi_too_late" {
		t.Errorf("refunded against %q, want the intent that took the money", gw.seen[0].IntentID)
	}

	after := state(t, ctx, q, made.Code)
	if after.Status != booking.StatusCancelled {
		t.Errorf("status %q, want cancelled", after.Status)
	}

	// The gross only ever grows (decision #25). A refund is a row, never a
	// subtraction — reducing this would make a second cancellation compute a
	// smaller refund off an already-reduced figure.
	if after.AmountPaidCents != made.Quote.DepositCents {
		t.Errorf("amount_paid_cents is %d; a refund rewrote the gross", after.AmountPaidCents)
	}

	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 1 {
		t.Errorf("%d cancellation notices queued, want 1", len(got))
	}
}

// The job is safe to run twice, which it has to be: the runner leases rather
// than deletes, so a process that dies mid-refund leaves work that comes back.
func TestRefundingTwiceReturnsTheMoneyOnce(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)

	sweepHold(t, ctx, q, tx, made.Code)
	if _, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          day(stayStart),
		Checkout:         day(stayEnd),
		Guests:           2,
		Guest:            booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		AcceptedPolicies: true,
	}); err != nil {
		t.Fatalf("selling the room to somebody else: %v", err)
	}
	if _, err := RecordCharge(ctx, tx, deposit(made, "pi_too_late")); err != nil {
		t.Fatalf("recording the payment: %v", err)
	}

	gw := &refunder{}
	for i := range 3 {
		if err := Refund(ctx, tx, gw, made.Code, "test", 0); err != nil {
			t.Fatalf("refund run %d: %v", i+1, err)
		}
	}

	var refunds int
	var total int64
	if err := tx.QueryRow(ctx, `
		SELECT count(*), coalesce(sum(p.amount_cents), 0)
		FROM payments p JOIN bookings b ON b.id = p.booking_id
		WHERE b.code = $1 AND p.kind = 'refund'`, made.Code,
	).Scan(&refunds, &total); err != nil {
		t.Fatalf("reading the ledger: %v", err)
	}
	if refunds != 1 {
		t.Errorf("%d refund rows, want 1", refunds)
	}
	if total != made.Quote.DepositCents {
		t.Errorf("refunded %d in total, want %d", total, made.Quote.DepositCents)
	}
	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 1 {
		t.Errorf("%d cancellation notices queued after three runs, want 1", len(got))
	}
}

// A processor that cannot be reached must fail the job so the runner retries.
// Losing this silently would leave a guest charged for a room they cannot have.
func TestAFailedRefundStaysOwed(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)

	sweepHold(t, ctx, q, tx, made.Code)
	if _, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          day(stayStart),
		Checkout:         day(stayEnd),
		Guests:           2,
		Guest:            booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		AcceptedPolicies: true,
	}); err != nil {
		t.Fatalf("selling the room to somebody else: %v", err)
	}
	if _, err := RecordCharge(ctx, tx, deposit(made, "pi_too_late")); err != nil {
		t.Fatalf("recording the payment: %v", err)
	}

	gw := &refunder{err: errors.New("stripe is unreachable")}
	if err := Refund(ctx, tx, gw, made.Code, "test", 0); err == nil {
		t.Fatal("an unreachable processor was reported as a completed refund")
	}

	// Nothing recorded: the money has not moved, so the ledger must not say it
	// has. The job stays queued and retries.
	var refunds int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM payments p JOIN bookings b ON b.id = p.booking_id
		WHERE b.code = $1 AND p.kind = 'refund'`, made.Code,
	).Scan(&refunds); err != nil {
		t.Fatalf("reading the ledger: %v", err)
	}
	if refunds != 0 {
		t.Errorf("%d refunds recorded for money that never moved", refunds)
	}

	// The guest has been told once, by the transaction that cancelled their
	// stay, and is not told again by each attempt to send the money.
	//
	// The message belongs to the cancellation rather than to the transfer: the
	// booking really is cancelled at that point whatever Stripe is doing, and a
	// guest whose room was resold hearing nothing until the processor recovers
	// is the worse silence. It also has to be one message — this used to be
	// queued per refunded intent, so a stay that paid a deposit and then a
	// balance told the guest twice, each time naming part of the money.
	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 1 {
		t.Errorf("%d cancellation emails queued, want exactly 1", len(got))
	}
}

// queuedRefunds counts the refund jobs waiting for one booking.
func queuedRefunds(t *testing.T, ctx context.Context, tx pgx.Tx, code string) int {
	t.Helper()

	var n int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'code' = $2",
		RefundJobKind, code,
	).Scan(&n); err != nil {
		t.Fatalf("counting queued refunds: %v", err)
	}
	return n
}

var _ Gateway = (*refunder)(nil)

// lastID is the id the last refund was given.
func (r *refunder) lastID() (string, bool) {
	if len(r.seen) == 0 {
		return "", false
	}
	in := r.seen[len(r.seen)-1]
	return fmt.Sprintf("re_%s_%s_%d", in.Request, in.IntentID, in.AmountCents), true
}

// The console's "Refund without cancelling" — a goodwill gesture, a no-show, a
// shortened stay — runs this job with an amount. It must send the money and
// leave the guest their room: a stay still to come that came back on sale
// would be sold to somebody else while its guest is still on the way.
func TestAPartialRefundLeavesAConfirmedStayBooked(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	gw := &refunder{}
	if err := Refund(ctx, tx, gw, made.Code, "test", 2000); err != nil {
		t.Fatalf("refunding $20: %v", err)
	}
	if len(gw.seen) != 1 || gw.seen[0].AmountCents != 2000 {
		t.Fatalf("sent %+v, want one refund of 2000", gw.seen)
	}

	after := state(t, ctx, q, made.Code)
	if after.Status != booking.StatusConfirmed {
		t.Errorf("status %q after a $20 refund, want the stay still confirmed", after.Status)
	}
	if kinds := occupancyKinds(t, ctx, tx, after.ID); len(kinds) != 1 || kinds[0] != "booking" {
		t.Errorf("occupancy %v after a $20 refund, want the room still the guest's", kinds)
	}
	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 0 {
		t.Errorf("%d cancellation emails for a stay nobody cancelled", len(got))
	}
}

// queuedRefundJobs reads back the refund requests waiting for one booking.
func queuedRefundJobs(t *testing.T, ctx context.Context, tx pgx.Tx, code string) []refundPayload {
	t.Helper()

	rows, err := tx.Query(ctx,
		"SELECT payload FROM jobs WHERE kind = $1 AND payload->>'code' = $2 ORDER BY id",
		RefundJobKind, code)
	if err != nil {
		t.Fatalf("reading queued refunds: %v", err)
	}
	defer rows.Close()

	var out []refundPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scanning a queued refund: %v", err)
		}
		var p refundPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("decoding a queued refund: %v", err)
		}
		out = append(out, p)
	}
	return out
}

// runQueuedRefunds runs every refund queued for a booking, as the runner would.
func runQueuedRefunds(t *testing.T, ctx context.Context, tx pgx.Tx, gw Gateway, code string) {
	t.Helper()

	for _, p := range queuedRefundJobs(t, ctx, tx, code) {
		payload, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("encoding: %v", err)
		}
		if err := RefundJob(tx, gw)(ctx, payload); err != nil {
			t.Fatalf("running the refund for %+v: %v", p, err)
		}
	}
}

// refundedTotal is what the ledger says has gone back on a booking.
func refundedTotal(t *testing.T, ctx context.Context, tx pgx.Tx, code string) int64 {
	t.Helper()

	var total int64
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(sum(p.amount_cents), 0)
		FROM payments p JOIN bookings b ON b.id = p.booking_id
		WHERE b.code = $1 AND p.kind = 'refund' AND p.status = 'succeeded'`, code,
	).Scan(&total); err != nil {
		t.Fatalf("reading the ledger: %v", err)
	}
	return total
}

// A second refund for a booking whose first is still queued is a second
// refund. It used to share the first one's unique key and was dropped without
// a word, while the guest was told it was coming.
func TestASecondRefundIsQueuedBesideTheFirst(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	// The owner's goodwill refund, not yet run...
	if err := QueueRefund(ctx, q, made.Code, 1000); err != nil {
		t.Fatalf("queueing the goodwill refund: %v", err)
	}
	// ...and then the guest cancels in good time.
	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	queued := queuedRefundJobs(t, ctx, tx, made.Code)
	if len(queued) != 2 {
		t.Fatalf("%d refunds queued, want the goodwill one and the cancellation's", len(queued))
	}
	if queued[0].AmountCents != 1000 || queued[1].AmountCents != got.RefundCents {
		t.Errorf("queued %+v, want 1000 then %d", queued, got.RefundCents)
	}
	if queued[0].Request == "" || queued[0].Request == queued[1].Request {
		t.Errorf("requests %q and %q, want two distinct names", queued[0].Request, queued[1].Request)
	}

	mail := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d cancellation emails, want 1", len(mail))
	}
	if told := field(t, mail[0], "Refunded"); told != email.Money(got.RefundCents) {
		t.Errorf("guest told %s, want the %s queued", told, email.Money(got.RefundCents))
	}

	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	if total := refundedTotal(t, ctx, tx, made.Code); total != 1000+got.RefundCents {
		t.Errorf("refunded %d in all, want %d", total, 1000+got.RefundCents)
	}
}

// Two refunds of the same amount are two refunds. Matching earlier refunds by
// amount used to make the second look already done, so nothing was sent and
// the owner was told it had been.
func TestTheSameAmountRefundedTwiceIsSentTwice(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	gw := &refunder{}
	if err := Refund(ctx, tx, gw, made.Code, "first", 1500); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := Refund(ctx, tx, gw, made.Code, "second", 1500); err != nil {
		t.Fatalf("second: %v", err)
	}
	if len(gw.seen) != 2 {
		t.Fatalf("%d refunds sent, want 2", len(gw.seen))
	}
	if total := refundedTotal(t, ctx, tx, made.Code); total != 3000 {
		t.Errorf("refunded %d, want 3000", total)
	}

	// And each request is still idempotent on its own.
	if err := Refund(ctx, tx, gw, made.Code, "second", 1500); err != nil {
		t.Fatalf("second, again: %v", err)
	}
	if len(gw.seen) != 2 {
		t.Errorf("a retried request sent again: %d refunds", len(gw.seen))
	}
}

// A second partial refund comes out of what the intent still has. It used to
// re-fill from the top and ask the deposit's intent for more than was left,
// which Stripe refuses — and the job then retried forever, holding up every
// later refund for the booking.
func TestASecondPartialRefundNeverAsksForMoreThanIsLeft(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)
	dep := made.Quote.DepositCents

	gw := &refunder{}
	first := dep * 3 / 4
	if err := Refund(ctx, tx, gw, made.Code, "first", first); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := Refund(ctx, tx, gw, made.Code, "second", dep/2); err != nil {
		t.Fatalf("a refund bigger than what is left must send what is left, not fail: %v", err)
	}

	var asked int64
	for _, r := range gw.seen {
		asked += r.AmountCents
	}
	if asked != dep {
		t.Errorf("asked the deposit's intent for %d in all, want exactly the %d it collected", asked, dep)
	}
}

// A request that got halfway — the deposit's slice sent, the balance's not —
// sends only the rest when it runs again.
func TestARetriedRefundSendsOnlyWhatItHasNotAlready(t *testing.T) {
	ctx, q, tx := setup(t)
	code, balance, total := dueForCharge(t, ctx, tx)
	if _, err := ChargeBalances(ctx, q, tx, &offSession{}, day(0)); err != nil {
		t.Fatalf("charging the balance: %v", err)
	}
	dep := total - balance

	// More than the deposit, so it has to touch both intents.
	target := dep + 500

	flaky := &failSecond{}
	if err := Refund(ctx, tx, flaky, code, "goodwill", target); err == nil {
		t.Fatal("the second slice failed and the job reported success")
	}
	if total := refundedTotal(t, ctx, tx, code); total != dep {
		t.Fatalf("after the failure %d is recorded, want the deposit's %d", total, dep)
	}

	gw := &refunder{}
	if err := Refund(ctx, tx, gw, code, "goodwill", target); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if len(gw.seen) != 1 || gw.seen[0].AmountCents != 500 || gw.seen[0].IntentID != "pi_balance_"+code {
		t.Errorf("the retry sent %+v, want 500 against the balance's intent and nothing else", gw.seen)
	}
	if got := refundedTotal(t, ctx, tx, code); got != target {
		t.Errorf("refunded %d in all, want %d", got, target)
	}
}

// failSecond refunds once and then fails, the way a processor outage halfway
// through a two-intent refund looks.
type failSecond struct{ calls int }

func (f *failSecond) CreateIntent(context.Context, IntentRequest) (Intent, error) {
	return Intent{}, errors.New("not used here")
}

func (f *failSecond) ChargeOffSession(context.Context, OffSessionRequest) (Intent, error) {
	return Intent{}, errors.New("not used here")
}

func (f *failSecond) Refund(_ context.Context, in RefundRequest) (string, error) {
	f.calls++
	if f.calls > 1 {
		return "", errors.New("stripe is unreachable")
	}
	return fmt.Sprintf("re_%s_%s_%d", in.Request, in.IntentID, in.AmountCents), nil
}

// The race the noon charge opens: the job reads the stay as confirmed and calls
// the processor, the guest cancels meanwhile, and the balance lands on a stay
// that is already cancelled. The cancellation refunded the deposit it could
// see; the balance has to go back whole, and the guest must be told that figure
// and not one that counts the deposit twice.
func TestABalanceLandingAfterTheGuestCancelledIsRefundedWhole(t *testing.T) {
	ctx, _, tx := setup(t)
	code, balance, _ := dueForCharge(t, ctx, tx)

	cancelled, err := Cancel(ctx, tx, code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	res, err := RecordCharge(ctx, tx, Charge{
		BookingCode: code,
		StripeID:    "pi_balance_" + code,
		Kind:        KindBalance,
		AmountCents: balance,
	})
	if err != nil {
		t.Fatalf("recording the balance: %v", err)
	}
	if res.Outcome != RefundDue || res.RefundCents != balance {
		t.Errorf("outcome %q owing %d, want %q owing the %d balance", res.Outcome, res.RefundCents, RefundDue, balance)
	}

	queued := queuedRefundJobs(t, ctx, tx, code)
	if len(queued) != 2 || queued[0].AmountCents != cancelled.RefundCents || queued[1].AmountCents != balance {
		t.Fatalf("queued %+v, want the cancellation's %d and the balance's %d", queued, cancelled.RefundCents, balance)
	}

	mail := queuedMail(t, ctx, tx, email.CancellationRefund, code)
	if len(mail) != 2 {
		t.Fatalf("%d cancellation emails, want the cancellation's and the balance's", len(mail))
	}
	if told := field(t, mail[1], "Refunded"); told != email.Money(balance) {
		t.Errorf("second message says %s, want the %s balance", told, email.Money(balance))
	}

	runQueuedRefunds(t, ctx, tx, &refunder{}, code)
	if total := refundedTotal(t, ctx, tx, code); total != cancelled.RefundCents+balance {
		t.Errorf("refunded %d in all, want %d", total, cancelled.RefundCents+balance)
	}
}

// What has already gone back comes off what a cancellation can promise. The
// policy works from the gross, which a refund never reduces, so without this a
// guest the owner had already refunded in part was told — and sent — money
// that was no longer there. What is left is net of the processor's cut, which
// the inn keeps on any cancellation (decision #26).
func TestACancellationAfterARefundPromisesOnlyWhatIsLeft(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)
	dep := made.Quote.DepositCents
	fee := pricing.ProcessingFee(dep, pricing.Rate(3000))

	if err := Refund(ctx, tx, &refunder{}, made.Code, "goodwill", dep-fee-100); err != nil {
		t.Fatalf("the earlier refund: %v", err)
	}

	quote, err := RefundFor(ctx, q, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("quoting: %v", err)
	}
	if quote.RefundCents != 100 {
		t.Errorf("quoted %d, want the 100 still held", quote.RefundCents)
	}

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if got.RefundCents != 100 {
		t.Errorf("cancellation refunds %d, want the 100 still held", got.RefundCents)
	}
	mail := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code)
	if len(mail) != 1 || field(t, mail[0], "Refunded") != email.Money(100) {
		t.Errorf("guest told %v, want %s", mail, email.Money(100))
	}
}

// A balance that lands on a stay the guest cancelled while the T-7 charge was
// in flight goes back whole, and to the card that paid it, the way decision
// #30 sends a duplicate back. Filled in ledger order it was taken partly from
// the deposit instead — the share of the deposit the cancellation kept — so the
// balance payment was left short of being refunded and the deposit, which the
// policy partly keeps, was refunded in full.
func TestABalanceLandingOnACancelledStayGoesBackToItsOwnCard(t *testing.T) {
	ctx, _, tx := setup(t)
	code, balance, _ := dueForCharge(t, ctx, tx)

	if _, err := Cancel(ctx, tx, code, day(stayStart-30)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	balanceIntent := "pi_balance_" + code
	if _, err := RecordCharge(ctx, tx, Charge{
		BookingCode: code,
		StripeID:    balanceIntent,
		Kind:        KindBalance,
		AmountCents: balance,
	}); err != nil {
		t.Fatalf("recording the balance: %v", err)
	}

	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, code)

	var fromBalance int64
	for _, r := range gw.seen {
		if r.IntentID == balanceIntent {
			fromBalance += r.AmountCents
		}
	}
	if fromBalance != balance {
		t.Errorf("%d of the %d balance went back to the card that paid it; the rest came off the deposit",
			fromBalance, balance)
	}
}
