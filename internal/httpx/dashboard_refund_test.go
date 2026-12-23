package httpx

import (
	"net/http"
	"testing"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/payments"
)

// paidInFull is a website stay whose deposit and T-7 balance both landed, and
// the two payments Stripe took for it.
func paidInFull(c *chaosRun) (made booking.Booking, deposit, balance *pIntent) {
	c.t.Helper()
	made = payDeposit(c, "4242")
	c.chargeDay()
	c.flush()
	for _, pi := range c.sim.succeededIntents(made.Code) {
		if pi.Kind == payments.KindBalance {
			balance = pi
		} else {
			deposit = pi
		}
	}
	if deposit == nil || balance == nil {
		c.t.Fatalf("want a deposit and a balance at Stripe, have %v", c.sim.succeededIntents(made.Code))
	}
	return made, deposit, balance
}

// runRefunds is the runner trying each of a booking's queued refunds, so many
// times over, and reports what the last attempt said.
func (c *chaosRun) runRefunds(code string, times int) error {
	c.t.Helper()
	handler := payments.RefundJob(c.tx, c.sim)
	rows, err := c.tx.Query(c.ctx, `SELECT payload FROM jobs WHERE kind = $1 AND payload->>'code' = $2 ORDER BY id`,
		payments.RefundJobKind, code)
	if err != nil {
		c.t.Fatalf("listing refund jobs: %v", err)
	}
	var payloads [][]byte
	for rows.Next() {
		var p []byte
		if err := rows.Scan(&p); err != nil {
			c.t.Fatalf("reading a refund job: %v", err)
		}
		payloads = append(payloads, p)
	}
	rows.Close()
	var last error
	for range times {
		last = nil
		for _, p := range payloads {
			if err := handler(c.ctx, p); err != nil {
				last = err
			}
		}
		c.flush()
	}
	return last
}

// retryRefunds is the runner trying again and again, as it does every hour.
func retryRefunds(c *chaosRun, code string) error {
	c.t.Helper()
	return c.runRefunds(code, 5)
}

// sentBack is what Stripe has returned to the guest through this site.
func sentBack(c *chaosRun, code string) (total int64, from map[string]int64) {
	for _, r := range c.sim.refunds {
		if r.Code == code && r.Status != "failed" && r.Status != "canceled" {
			total += r.Amount
		}
	}
	return total, c.sim.held(code).refundedByFrom
}

// The inn gives a guest a dollar back from Stripe's own dashboard, and later
// the guest cancels. They are told a figure in writing, and that figure has to
// reach them, all of it.
func TestACancellationIsRefundedAfterARefundMadeInTheStripeDashboard(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, _ := paidInFull(c)
	c.sim.dashboardRefund(deposit.ID, 100)
	c.flush()

	cancelled := cancelNow(c, made.Code)
	last := retryRefunds(c, made.Code)

	if got, _ := sentBack(c, made.Code); got != cancelled.RefundCents {
		t.Errorf("told %d is on its way back and sent %d; the refund job still says: %v",
			cancelled.RefundCents, got, last)
	}
}

// Money that went back from the dashboard is money the site no longer holds, so
// it is neither offered on the console nor promised to a guest who cancels.
func TestARefundMadeInTheStripeDashboardCountsAsReturned(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, _ := paidInFull(c)
	before, err := payments.Refundable(c.ctx, c.q, made.Code)
	if err != nil {
		t.Fatal(err)
	}
	c.sim.dashboardRefund(deposit.ID, 5000)
	c.flush()

	if after, _ := payments.Refundable(c.ctx, c.q, made.Code); after != before-5000 {
		t.Errorf("the console offers %d to refund, want %d", after, before-5000)
	}
	quote, err := payments.RefundFor(c.ctx, c.q, made.Code, civil.Today())
	if err != nil {
		t.Fatal(err)
	}
	if held := made.Quote.TotalCents - 5000; quote.RefundCents > held {
		t.Errorf("cancelling promises %d and Stripe holds %d", quote.RefundCents, held)
	}
	if quote.AlreadyRefundedCents != 5000 {
		t.Errorf("the quote says %d has gone back already, want 5000", quote.AlreadyRefundedCents)
	}
}

// Of a refund made by hand and sent back by the bank, the site may only ever hear
// the second half. It is written down as come back, and nothing is owed by it.
func TestADashboardRefundHeardOfOnlyWhenItFails(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, _ := paidInFull(c)
	before, err := payments.Refundable(c.ctx, c.q, made.Code)
	if err != nil {
		t.Fatal(err)
	}
	c.sim.dashboardRefund(deposit.ID, 5000)
	created := c.sim.take()
	c.sim.bounce(5000)
	for _, ev := range c.sim.take() {
		if code := c.deliver(ev); code != http.StatusOK {
			t.Errorf("%s was answered %d, which Stripe retries for days", ev.Type, code)
		}
	}
	if got := c.read(made.Code); got.FailedNet != 5000 || got.RefundedNet != 0 {
		t.Errorf("the ledger has %d back and %d come back, want 0 and 5000", got.RefundedNet, got.FailedNet)
	}
	c.deliverAll(created)
	if after, _ := payments.Refundable(c.ctx, c.q, made.Code); after != before {
		t.Errorf("the console offers %d, want %d", after, before)
	}
}

// Stripe refuses any refund of a payment under dispute. The stay's other
// payment is not disputed, and what is owed from it is still owed.
func TestADisputeOnOnePaymentDoesNotHoldBackTheOthersRefund(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, balance := paidInFull(c)
	cancelled := cancelNow(c, made.Code)
	deposit.Disputed = true
	last := retryRefunds(c, made.Code)

	want := cancelled.RefundCents - deposit.Received
	if _, from := sentBack(c, made.Code); from[balance.ID] != want {
		t.Errorf("sent %d from the undisputed payment, want %d; the refund job still says: %v",
			from[balance.ID], want, last)
	}
}

// The guest's "a refund is on its way" names the whole refund, so it waits until
// the whole of it has gone, and goes once.
func TestAPartlyRefusedRefundIsAnnouncedOnceAllOfItIsSent(t *testing.T) {
	c := newChaosRun(t)
	made, deposit, balance := paidInFull(c)
	if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, deposit.Received+1000, ""); err != nil {
		t.Fatal(err)
	}
	deposit.Disputed = true
	if err := retryRefunds(c, made.Code); err == nil {
		t.Error("a refund with money still to send reported itself finished")
	}
	if _, from := sentBack(c, made.Code); from[balance.ID] != 1000 {
		t.Errorf("sent %d from the undisputed payment, want 1000", from[balance.ID])
	}
	if got := c.read(made.Code).Mail[mRefundSent]; got != 0 {
		t.Errorf("told the guest %d times of a refund that is not all sent", got)
	}

	deposit.Disputed = false // won, and refundable again a day later,
	clear(c.sim.keys)        // when Stripe no longer repeats its refusal
	if err := retryRefunds(c, made.Code); err != nil {
		t.Errorf("the rest could not be sent: %v", err)
	}
	if got, _ := sentBack(c, made.Code); got != deposit.Received+1000 {
		t.Errorf("sent %d in all, want %d", got, deposit.Received+1000)
	}
	if got := c.read(made.Code).Mail[mRefundSent]; got != 1 {
		t.Errorf("told the guest %d times, want once", got)
	}
}
