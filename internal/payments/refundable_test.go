package payments

import (
	"testing"

	"bealhouse/internal/booking"
)

// A payment that landed on a room already resold queues "everything back",
// which carries no amount because the job works it out from the ledger when it
// runs. What is left to refund on that booking is therefore nothing: the
// console offering the owner the whole deposit again, and accepting it, tells
// them a second refund is on its way when the job will find nothing to send
// (ADV-REFUND-3).
func TestAQueuedFullRefundLeavesNothingElseToRefund(t *testing.T) {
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
	got, err := RecordCharge(ctx, tx, deposit(made, "pi_too_late_"+made.Code))
	if err != nil {
		t.Fatalf("recording the payment: %v", err)
	}
	if got.Outcome != RefundDue {
		t.Fatalf("outcome %q, want %q", got.Outcome, RefundDue)
	}

	left, err := Refundable(ctx, q, made.Code)
	if err != nil {
		t.Fatalf("reading what is refundable: %v", err)
	}
	if left != 0 {
		t.Errorf("%d is offered for a manual refund while everything is already queued to go back", left)
	}

	// Once the job has run, the answer is the same and for the ordinary reason.
	if err := Refund(ctx, tx, &refunder{}, made.Code, "everything", 0); err != nil {
		t.Fatalf("refunding: %v", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM jobs WHERE kind = $1 AND payload->>'code' = $2",
		RefundJobKind, made.Code); err != nil {
		t.Fatalf("clearing the finished job: %v", err)
	}
	if left, err := Refundable(ctx, q, made.Code); err != nil || left != 0 {
		t.Errorf("after the refund ran: %d left (err %v), want 0", left, err)
	}
}
