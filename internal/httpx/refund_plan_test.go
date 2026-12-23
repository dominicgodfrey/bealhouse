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

// A refund over two payments is half sent, and that half comes back from the bank
// while the other is still held up. The inn has been told to pay it back some
// other way, so the retries for the other half must not send it again, even once
// Stripe no longer knows the first request.
func TestARefundsReturnedHalfIsNotSentAgainWithTheOther(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, balance := paidInFull(c)
	if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, deposit.Received+5000, ""); err != nil {
		t.Fatal(err)
	}
	balance.Disputed = true
	_ = c.runRefunds(made.Code, 1)
	c.sim.bounce(deposit.Received)
	c.flush()

	clear(c.sim.keys)
	balance.Disputed = false
	if err := retryRefunds(c, made.Code); err != nil {
		t.Errorf("the rest could not be sent: %v", err)
	}
	if _, from := sentBack(c, made.Code); from[deposit.ID] != 0 || from[balance.ID] != 5000 {
		t.Errorf("sent %d of the deposit and %d of the balance, want 0 and 5000", from[deposit.ID], from[balance.ID])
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

// The inn gives money back in Stripe's dashboard and cancels the stay before the
// site has heard of it. The refund is divided as if that money were still there,
// and Stripe refuses the part it no longer covers. Once the site hears, it has
// to send what is left of it, and not ask for the same impossible sum for ever.
func TestARefundPlannedBeforeADashboardRefundWasHeardOfSendsWhatIsLeft(t *testing.T) {
	for _, c := range []struct {
		name string
		by   func(deposit int64) int64
	}{
		{"part of the payment", func(int64) int64 { return 5000 }},
		{"all of the payment", func(deposit int64) int64 { return deposit }},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := newChaosRun(t)
			made, deposit, balance := paidInFull(run)
			run.sim.dashboardRefund(deposit.ID, c.by(deposit.Received))
			unheard := run.sim.take()

			cancelled := cancelNow(run, made.Code)
			balance.Disputed = true // so that part is held up too, for its own reason
			_ = run.runRefunds(made.Code, 1)
			run.deliverAll(unheard)
			_ = run.runRefunds(made.Code, 1)
			balance.Disputed = false
			clear(run.sim.keys)

			if err := retryRefunds(run, made.Code); err != nil {
				t.Errorf("the refund is stuck: %v", err)
			}
			if _, from := sentBack(run, made.Code); from[deposit.ID] != deposit.Received {
				t.Errorf("%d of the %d deposit has gone back", from[deposit.ID], deposit.Received)
			}
			run.drain()
			if got := run.read(made.Code); got.RefundedNet != cancelled.RefundCents {
				t.Errorf("the guest was told %d and has had %d back in all", cancelled.RefundCents, got.RefundedNet)
			}
		})
	}
}

// The same, for a refund the guest hears of only once it has all gone: part of
// it went, and the rest turns out to have been given back by hand. What went is
// then the whole of it, and the guest is told that, once.
func TestARefundCutShortIsStillAnnounced(t *testing.T) {
	run := newChaosRun(t)
	made, deposit, _ := paidInFull(run)
	run.sim.dashboardRefund(deposit.ID, deposit.Received)
	unheard := run.sim.take()
	if err := payments.QueueManualRefund(run.ctx, run.q, made.Code, deposit.Received+1000, ""); err != nil {
		t.Fatal(err)
	}
	_ = run.runRefunds(made.Code, 1)
	if got := run.read(made.Code).Mail[mRefundSent]; got != 0 {
		t.Errorf("told the guest %d times of a refund that is not all sent", got)
	}
	run.deliverAll(unheard)
	if err := retryRefunds(run, made.Code); err != nil {
		t.Errorf("the refund is stuck: %v", err)
	}
	if got := run.read(made.Code).Mail[mRefundSent]; got != 1 {
		t.Errorf("told the guest %d times, want once", got)
	}
}

// A refund goes through at Stripe and its answer is lost. The site has heard
// that some of the same payment was given back by hand, and not yet that it was
// undone, so by its own ledger the refund could never have fitted. No answer is
// not a refusal: a smaller refund in its place would be sent beside the first.
func TestARefundWhoseAnswerWasLostIsNotCutAndSentAgain(t *testing.T) {
	c := newChaosRun(t)
	made := payDeposit(c, "4242")
	deposit := c.sim.succeededIntents(made.Code)[0]
	if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, 6000, ""); err != nil {
		t.Fatal(err)
	}
	deposit.Disputed = true // so it is planned and not sent
	_ = c.runRefunds(made.Code, 1)
	deposit.Disputed = false
	clear(c.sim.keys)

	c.sim.dashboardRefund(deposit.ID, deposit.Received-4000)
	c.flush()
	c.sim.cancelRefunds()

	c.sim.loseAnswers = true
	_ = c.runRefunds(made.Code, 1)
	c.sim.loseAnswers = false
	c.flush()

	if err := retryRefunds(c, made.Code); err != nil {
		t.Errorf("the refund is stuck: %v", err)
	}
	if got, _ := sentBack(c, made.Code); got != 6000 {
		t.Errorf("Stripe has sent the guest %d, want the 6000 asked for", got)
	}
	if got := c.read(made.Code).RefundedNet; got != 6000 {
		t.Errorf("the ledger says %d went back, want 6000", got)
	}
}
