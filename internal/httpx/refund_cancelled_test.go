package httpx

import (
	"testing"

	"bealhouse/internal/payments"
)

// The owner sends the wrong guest $20 from the console and undoes it in
// Stripe's dashboard, which allows that for half an hour. Stripe reports the
// refund as canceled: the money never left, so it is the inn's to refund again,
// and a cancellation later owes the guest all of it.
func TestARefundCancelledInTheStripeDashboardNoLongerCountsAsReturned(t *testing.T) {
	c := newChaosRun(t)
	made := payDeposit(c, "4242")
	before, err := payments.Refundable(c.ctx, c.q, made.Code)
	if err != nil {
		t.Fatal(err)
	}
	if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	if err := retryRefunds(c, made.Code); err != nil {
		t.Fatalf("sending the refund: %v", err)
	}
	if _, err := c.tx.Exec(c.ctx, `DELETE FROM jobs WHERE kind = $1 AND payload->>'code' = $2`,
		payments.RefundJobKind, made.Code); err != nil {
		t.Fatalf("finishing the job: %v", err)
	}
	c.sim.cancelRefunds()
	c.flush()

	if after, _ := payments.Refundable(c.ctx, c.q, made.Code); after != before {
		t.Errorf("%d left to refund after the refund was undone, want %d", after, before)
	}
	if s := c.read(made.Code); s.RefundedNet != 0 {
		t.Errorf("the ledger still counts %d as returned to the guest", s.RefundedNet)
	}
}
