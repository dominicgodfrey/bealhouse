package httpx

import (
	"testing"

	"bealhouse/internal/payments"
)

// A refund Stripe took and whose answer never arrived is tried again. Between
// the two tries an earlier refund on the same stay comes back from the bank, so
// a payment that had nothing left to give has money on it once more. The second
// try has to be the first one again: divided afresh it would be other refunds,
// sent beside the first.
func TestARetriedRefundIsTheSameRefundWhateverCameBackMeanwhile(t *testing.T) {
	for _, c := range []struct {
		name          string
		first, second func(deposit int64) int64
	}{
		{"the first had used the deposit up",
			func(deposit int64) int64 { return deposit }, func(int64) int64 { return 10_000 }},
		{"the first had left some of the deposit",
			func(deposit int64) int64 { return deposit - 5000 }, func(int64) int64 { return 9000 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := newChaosRun(t)
			made, deposit, _ := paidInFull(run)
			first, second := c.first(deposit.Received), c.second(deposit.Received)

			ask := func(cents int64) {
				t.Helper()
				if err := payments.QueueManualRefund(run.ctx, run.q, made.Code, cents, ""); err != nil {
					t.Fatal(err)
				}
			}
			ask(first)
			if err := retryRefunds(run, made.Code); err != nil {
				t.Fatal(err)
			}
			if _, err := run.tx.Exec(run.ctx, `DELETE FROM jobs WHERE kind = $1`, payments.RefundJobKind); err != nil {
				t.Fatal(err)
			}

			ask(second)
			run.sim.loseAnswers = true
			_ = run.runRefunds(made.Code, 1)
			run.sim.loseAnswers = false
			run.sim.bounce(first)
			run.flush()

			if err := retryRefunds(run, made.Code); err != nil {
				t.Errorf("the refund is stuck: %v", err)
			}
			run.drain()
			if got, _ := sentBack(run, made.Code); got != second {
				t.Errorf("Stripe has sent the guest %d, want the %d asked for", got, second)
			}
			if got := run.read(made.Code); got.RefundedNet != second || got.FailedNet != first {
				t.Errorf("the ledger says %d went back and %d came back, want %d and %d",
					got.RefundedNet, got.FailedNet, second, first)
			}
			if got := run.read(made.Code).Mail[mRefundSent]; got != 2 {
				t.Errorf("told the guest of %d refunds, want 2", got)
			}
		})
	}
}

// Two refunds under way at once share out the money between them: what the
// first has planned and not managed to send is not there for the second.
func TestARefundHeldUpKeepsItsShare(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, balance := paidInFull(c)
	if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, deposit.Received, ""); err != nil {
		t.Fatal(err)
	}
	deposit.Disputed = true
	_ = c.runRefunds(made.Code, 1)
	if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, 5000, ""); err != nil {
		t.Fatal(err)
	}
	if err := retryRefunds(c, made.Code); err == nil {
		t.Error("the disputed payment was refunded")
	}
	if _, from := sentBack(c, made.Code); from[balance.ID] != 5000 {
		t.Errorf("sent %d from the balance, want the second refund's 5000", from[balance.ID])
	}
}
