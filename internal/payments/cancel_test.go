package payments

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/email"
	"bealhouse/internal/pricing"
)

// confirmed is a paid-for stay at today+300, ready to be cancelled.
//
// The day the guest cancels is passed to Cancel rather than baked into the
// booking, so both sides of the seven-day boundary can be tested without moving
// a stay out of this package's stretch of calendar (CLAUDE.md).
func confirmed(t *testing.T, ctx context.Context, tx pgx.Tx) booking.Booking {
	t.Helper()

	made := held(t, ctx, tx)
	if _, err := RecordCharge(ctx, tx, deposit(made, "pi_deposit_"+made.Code)); err != nil {
		t.Fatalf("recording the deposit: %v", err)
	}
	return made
}

// The ordinary case: cancelled in good time, everything back except what the
// card processor kept (decisions #9 and #26).
func TestCancellingInTimeRefundsAllButTheProcessorsCut(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	if got.Late {
		t.Error("a cancellation a month out was treated as late")
	}

	// Three percent of what was collected, rounded up, and nothing more: the
	// inn is never short and the guest is never charged a penalty they did not
	// incur.
	paid := made.Quote.DepositCents
	fee := pricing.ProcessingFee(paid, pricing.Rate(3000))
	if got.RetainedCents != fee {
		t.Errorf("retained %d, want the %d processing fee", got.RetainedCents, fee)
	}
	if got.RefundCents != paid-fee {
		t.Errorf("refunded %d, want %d", got.RefundCents, paid-fee)
	}

	after := state(t, ctx, q, made.Code)
	if after.Status != booking.StatusCancelled {
		t.Errorf("status %q, want cancelled", after.Status)
	}

	// The gross only ever grows. Reducing it would make a second cancellation
	// compute a smaller refund off an already-reduced figure (decision #25).
	if after.AmountPaidCents != paid {
		t.Errorf("amount_paid_cents = %d, want the %d gross unchanged", after.AmountPaidCents, paid)
	}

	// And the room is back on sale, which is the part somebody else is waiting
	// for.
	if kinds := occupancyKinds(t, ctx, tx, after.ID); len(kinds) != 0 {
		t.Errorf("the room is still occupied by %v", kinds)
	}
}

// Inside seven days the deposit is forfeit, and a stay that has only paid its
// deposit therefore gets nothing back — zero rather than a negative the inn
// would try to collect.
func TestCancellingLateForfeitsTheDeposit(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-3))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	if !got.Late {
		t.Error("a cancellation three days out was not treated as late")
	}
	if got.RefundCents != 0 {
		t.Errorf("refunded %d, want nothing", got.RefundCents)
	}

	// Nothing to send, so nothing queued. A job to move zero dollars is one the
	// processor refuses for no reason.
	if n := queuedRefunds(t, ctx, tx, made.Code); n != 0 {
		t.Errorf("%d refunds queued for a refund of nothing", n)
	}

	// The guest is still told. A cancellation they made is one they are owed
	// confirmation of, whether or not money moves.
	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 1 {
		t.Errorf("%d cancellation emails queued, want 1", len(got))
	}

	if after := state(t, ctx, q, made.Code); after.Status != booking.StatusCancelled {
		t.Errorf("status %q, want cancelled", after.Status)
	}
}

// Exactly seven days out is in time. The boundary is on the guest's side, and
// it is the same T-7 the balance charge uses.
func TestSevenDaysOutIsStillInTime(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-pricing.BalanceLeadDays))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if got.Late {
		t.Error("cancelling exactly seven days out was treated as late")
	}
}

// The refund is a queued job carrying the amount, not a figure the caller was
// trusted to act on — and not one the job recomputes, because which side of T-7
// the guest cancelled on cannot be worked out again later.
func TestTheRefundIsQueuedForTheAmountDecidedAtCancellation(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if n := queuedRefunds(t, ctx, tx, made.Code); n != 1 {
		t.Fatalf("%d refunds queued, want 1", n)
	}

	gw := &refunder{}
	if err := Refund(ctx, tx, gw, made.Code, "test", got.RefundCents); err != nil {
		t.Fatalf("refunding: %v", err)
	}

	if len(gw.seen) != 1 {
		t.Fatalf("%d refunds sent, want 1", len(gw.seen))
	}
	if gw.seen[0].AmountCents != got.RefundCents {
		t.Errorf("sent %d, want the %d the guest was quoted", gw.seen[0].AmountCents, got.RefundCents)
	}

	// The processor's cut stays with the inn: less went back than came in.
	if gw.seen[0].AmountCents >= made.Quote.DepositCents {
		t.Errorf("refunded %d of the %d collected — the processing fee was given away",
			gw.seen[0].AmountCents, made.Quote.DepositCents)
	}
}

// Running the job twice must not send the money twice. The second run finds the
// refund already in the ledger and does nothing.
func TestARetriedRefundJobDoesNotPayTwice(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	gw := &refunder{}
	for range 3 {
		if err := Refund(ctx, tx, gw, made.Code, "test", got.RefundCents); err != nil {
			t.Fatalf("refunding: %v", err)
		}
	}

	if len(gw.seen) != 1 {
		t.Errorf("%d refunds sent over three runs, want 1", len(gw.seen))
	}
}

// A stay that was never paid for has no refund to compute and no room to hand
// back — its hold lapses on its own.
func TestAnUnpaidHoldIsNotCancellableThisWay(t *testing.T) {
	ctx, _, tx := setup(t)
	made := held(t, ctx, tx)

	if _, err := Cancel(ctx, tx, made.Code, day(stayStart-30)); !errors.Is(err, ErrNotCancellable) {
		t.Errorf("cancelling a pending hold gave %v, want ErrNotCancellable", err)
	}
}

func TestCancellingTwiceIsRefused(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if _, err := Cancel(ctx, tx, made.Code, day(stayStart-30)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	// Not merely idempotent: a second cancellation must not queue a second
	// refund off the gross, which has not been reduced (decision #25).
	if _, err := Cancel(ctx, tx, made.Code, day(stayStart-30)); !errors.Is(err, ErrNotCancellable) {
		t.Errorf("cancelling twice gave %v, want ErrNotCancellable", err)
	}
	if n := queuedRefunds(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d refunds queued after two cancellations, want 1", n)
	}
}

// Once the guest has arrived, decision #9's arithmetic no longer describes
// anything: it would call this late and hand back half the money for a stay
// that is being consumed. That is a conversation with the owner.
func TestAStayThatHasBegunIsRefused(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if _, err := Cancel(ctx, tx, made.Code, day(stayStart)); !errors.Is(err, ErrStayUnderway) {
		t.Errorf("cancelling on the arrival day gave %v, want ErrStayUnderway", err)
	}
	if _, err := Cancel(ctx, tx, made.Code, day(stayStart+1)); !errors.Is(err, ErrStayUnderway) {
		t.Errorf("cancelling mid-stay gave %v, want ErrStayUnderway", err)
	}
}

func TestCancellingAnUnknownBookingIsNotFound(t *testing.T) {
	ctx, _, tx := setup(t)

	if _, err := Cancel(ctx, tx, "BH-NOSUCH", day(0)); !errors.Is(err, ErrBookingNotFound) {
		t.Errorf("cancelling nothing gave %v, want ErrBookingNotFound", err)
	}
}

// A goodwill refund the owner already sent does not let a cancellation return
// the processor's cut as well (decision #26). The policy's refund is capped at
// what the booking still holds, and what it holds has to keep that cut back:
// capping at the gross less the goodwill alone returned every cent collected,
// and the inn paid the card fee on a stay it never hosted.
func TestAGoodwillRefundThenACancellationStillKeepsTheProcessorsCut(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)
	paid := made.Quote.DepositCents
	fee := pricing.ProcessingFee(paid, pricing.Rate(3000))

	// A goodwill gesture bigger than the fee, already sent.
	goodwill := fee * 4
	if err := Refund(ctx, tx, &refunder{}, made.Code, "goodwill", goodwill); err != nil {
		t.Fatalf("sending the goodwill refund: %v", err)
	}

	quoted, err := RefundFor(ctx, q, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("quoting: %v", err)
	}
	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if want := paid - fee - goodwill; got.RefundCents != want {
		t.Errorf("refunded %d on top of the %d goodwill, want %d so the inn keeps the %d fee",
			got.RefundCents, goodwill, want, fee)
	}
	if quoted.RefundCents != got.RefundCents {
		t.Errorf("quoted %d and cancelled for %d; the guest is told the first", quoted.RefundCents, got.RefundCents)
	}

}

// ...and never below zero: a goodwill refund of nearly everything leaves a
// cancellation nothing to send rather than a debt.
func TestAGoodwillRefundOfNearlyEverythingLeavesACancellationNothing(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := Refund(ctx, tx, &refunder{}, made.Code, "goodwill", made.Quote.DepositCents-1); err != nil {
		t.Fatalf("sending the goodwill refund: %v", err)
	}
	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if got.RefundCents != 0 {
		t.Errorf("refunded %d after a goodwill refund of all but a cent, want 0", got.RefundCents)
	}
}

// ADV-REFUND-5. The breakdown above the cancel button adds up: what was paid,
// less what has already gone back, less what the inn keeps, is the refund. A
// goodwill refund used to appear nowhere in it, so "paid $162.75, we keep
// $4.89, refund $147.86" left the guest looking for ten dollars. Checked on
// both sides of T-7, on the quote and on what the cancellation reports.
func TestTheCancellationBreakdownAddsUpAfterAGoodwillRefund(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   int
	}{
		{"in time", stayStart - 30},
		{"late", stayStart - 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, q, tx := setup(t)
			made := confirmed(t, ctx, tx)
			paid := made.Quote.DepositCents
			goodwill := int64(1000)

			if err := Refund(ctx, tx, &refunder{}, made.Code, "goodwill", goodwill); err != nil {
				t.Fatalf("sending the goodwill refund: %v", err)
			}

			quoted, err := RefundFor(ctx, q, made.Code, day(tc.on))
			if err != nil {
				t.Fatalf("quoting: %v", err)
			}
			done, err := Cancel(ctx, tx, made.Code, day(tc.on))
			if err != nil {
				t.Fatalf("cancelling: %v", err)
			}

			for _, rows := range []struct {
				what                            string
				paid, already, retained, refund int64
			}{
				{"quote", quoted.PaidCents, quoted.AlreadyRefundedCents, quoted.RetainedCents, quoted.RefundCents},
				{"cancellation", done.PaidCents, done.AlreadyRefundedCents, done.RetainedCents, done.RefundCents},
			} {
				if rows.paid != paid {
					t.Errorf("%s: paid %d, want %d", rows.what, rows.paid, paid)
				}
				if rows.already != goodwill {
					t.Errorf("%s: already refunded %d, want the %d goodwill", rows.what, rows.already, goodwill)
				}
				if rows.paid-rows.already-rows.retained != rows.refund {
					t.Errorf("%s: %d paid - %d already refunded - %d kept = %d, but the refund is %d",
						rows.what, rows.paid, rows.already, rows.retained,
						rows.paid-rows.already-rows.retained, rows.refund)
				}
			}
		})
	}
}

// ...and on a stay nothing has gone back on, the row is zero and what the inn
// keeps is exactly the policy's figure, as it always was.
func TestTheCancellationBreakdownIsThePolicysWithNoEarlierRefund(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)
	paid := made.Quote.DepositCents
	rate := pricing.Rate(3000)

	quoted, err := RefundFor(ctx, q, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("quoting: %v", err)
	}
	if quoted.AlreadyRefundedCents != 0 {
		t.Errorf("already refunded %d on a stay nothing has gone back on", quoted.AlreadyRefundedCents)
	}
	quote := pricing.Quote{TotalCents: made.Quote.TotalCents, DepositCents: made.Quote.DepositCents, BalanceCents: made.Quote.BalanceCents}
	if want := quote.Retained(paid, false, rate); quoted.RetainedCents != want {
		t.Errorf("keeps %d, want the policy's %d", quoted.RetainedCents, want)
	}
	if quoted.PaidCents-quoted.RetainedCents != quoted.RefundCents {
		t.Errorf("%d paid - %d kept != %d refund", quoted.PaidCents, quoted.RetainedCents, quoted.RefundCents)
	}
}
