package httpx

import (
	"testing"

	"bealhouse/internal/payments"
)

// A balance taken by bank debit answers "processing" at T-7 and settles days
// later. When it does not settle, nobody was at a form to see it: the stay has
// to be flagged, the guest and the inn told, and the money made collectable,
// exactly as for a card the bank refused on the spot. However the news comes.
func TestASettlingDebitThatDoesNotSettleIsARefusedBalance(t *testing.T) {
	refused := func(c *chaosRun, code string, want expect) {
		c.t.Helper()
		want.flagged = true
		want.mail[mRefused] = 1
		want.mail[mOwnerRefused] = 1
		want.push["balance"] = 1
		c.check(code, want)
		if _, err := payments.Open(c.ctx, c.q, c.sim, code); err != nil {
			c.t.Errorf("the balance cannot be asked for another way: %v", err)
		}
	}

	for _, how := range []string{"failed", "canceled"} {
		t.Run(how+" days later", func(t *testing.T) {
			c := newChaosRun(t)
			made := payDeposit(c, "4242")
			c.sim.offSession = "processing"
			c.chargeDay()
			c.flush()
			c.sim.settleDebit(how)
			c.flush()
			refused(c, made.Code, deposited(made))
		})

		// The event overtaking the job: delivered after Stripe answered
		// "processing" and before the job wrote the stay down as settling.
		t.Run(how+" before the job marks it settling", func(t *testing.T) {
			c := newChaosRun(t)
			made := payDeposit(c, "4242")
			c.sim.offSession = "processing"
			c.sim.during = func() {
				c.sim.during = nil
				c.sim.settleDebit(how)
				c.flush()
			}
			c.chargeDay()
			refused(c, made.Code, deposited(made))
		})
	}
}

// The other ends of the same debit, which are right today and have to stay so.
func TestASettlingDebitThatLandsOrIsCancelledUnder(t *testing.T) {
	t.Run("lands", func(t *testing.T) {
		c := newChaosRun(t)
		made := payDeposit(c, "4242")
		c.sim.offSession = "processing"
		c.chargeDay()
		c.sim.settleDebit("succeeded")
		c.flush()
		want := deposited(made)
		want.paid = made.Quote.TotalCents
		want.mail[mReceipt] = 1
		c.check(made.Code, want)
	})
	t.Run("fails after the guest cancelled", func(t *testing.T) {
		c := newChaosRun(t)
		made := payDeposit(c, "4242")
		c.sim.offSession = "processing"
		c.chargeDay()
		cancelNow(c, made.Code)
		c.sim.settleDebit("failed")
		c.flush()
		if got := c.read(made.Code); got.Flagged || got.Mail[mRefused] != 0 || got.Push["balance"] != 0 {
			t.Errorf("a cancelled stay was told its balance was refused: %+v", got)
		}
	})
}
