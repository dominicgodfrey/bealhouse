package httpx

import (
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	email "bealhouse/internal/email"
	"bealhouse/internal/payments"
)

// The money paths, each as a script and where it should leave every booking
// it touched. The cards are Stripe's documented test cards (pocket.pay), and
// the off-session outcomes are what Stripe's 4000002760003184 (needs the guest
// to authenticate) and 4000000000009995 (insufficient funds) do at T-7.

// Messages a stay earns, by template.
const (
	mConfirmation = email.BookingConfirmation
	mOwner        = email.OwnerNotification
	mReceipt      = email.BalanceReceipt
	mRefused      = email.BalanceFailed
	mOwnerRefused = email.OwnerBalanceFailed
	mCancelled    = email.CancellationRefund
	mRefundSent   = email.RefundSent
	mRefundFailed = email.OwnerRefundFailed
)

// deposited is a website booking whose deposit landed: confirmed, the card
// saved for T-7, the guest and the inn told once.
func deposited(made booking.Booking) expect {
	return expect{
		status: booking.StatusConfirmed,
		paid:   made.Quote.DepositCents,
		mail:   map[string]int{mConfirmation: 1, mOwner: 1},
		push:   map[string]int{"new": 1},
		card:   true,
	}
}

// payDeposit books a room, opens its payment and pays it, delivering
// everything Stripe sends about that before going on.
func payDeposit(c *chaosRun, card string) booking.Booking {
	made := c.book("rose-chamber", "Ada Lovelace")
	opened := c.open(made.Code)
	c.flush()
	c.sim.pay(opened.IntentID, card)
	c.flush()
	return made
}

func cancelNow(c *chaosRun, code string) payments.Cancellation {
	c.t.Helper()
	got, err := payments.Cancel(c.ctx, c.tx, code, civil.Today())
	if err != nil {
		c.t.Fatalf("cancelling %s: %v", code, err)
	}
	return got
}

// raceTheCaller has Stripe's events delivered while the gateway call that
// caused them is still in flight, on odd runs: the webhook getting there
// before the job that is about to record the same thing.
func raceTheCaller(c *chaosRun) {
	if c.run%2 == 1 {
		c.sim.during = func() {
			c.sim.during = nil
			c.flush()
		}
	}
}

func chaosPaths() []path {
	return []path{
		{"deposit succeeds (4242)", func(c *chaosRun) map[string]expect {
			made := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(made.Code)
			c.sim.pay(opened.IntentID, "4242")
			return map[string]expect{made.Code: deposited(made)}
		}},

		{"deposit after 3-D Secure (3155)", func(c *chaosRun) map[string]expect {
			made := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(made.Code)
			c.sim.pay(opened.IntentID, "3155")
			return map[string]expect{made.Code: deposited(made)}
		}},

		{"deposit declined (0002)", func(c *chaosRun) map[string]expect {
			made := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(made.Code)
			c.sim.pay(opened.IntentID, "0002")
			return map[string]expect{made.Code: {status: booking.StatusPending}}
		}},

		// Decision #28: one intent, two failures and then a success, so the
		// failures' events can arrive after the success's.
		{"3-D Secure failed, declined, then paid on the same intent", func(c *chaosRun) map[string]expect {
			made := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(made.Code)
			c.sim.pay(opened.IntentID, "3ds-fail")
			c.sim.pay(opened.IntentID, "0002")
			c.sim.pay(opened.IntentID, "4242")
			return map[string]expect{made.Code: deposited(made)}
		}},

		{"balance taken off-session at T-7", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			raceTheCaller(c)
			c.chargeDay()

			want := deposited(made)
			want.paid = made.Quote.TotalCents
			want.mail[mReceipt] = 1
			return map[string]expect{made.Code: want}
		}},

		{"balance needs the guest to authenticate (3184 off-session)", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.offSession = "authentication_required"
			raceTheCaller(c)
			c.chargeDay()

			want := deposited(made)
			want.flagged = true
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.push["balance"] = 1
			return map[string]expect{made.Code: want}
		}},

		// A saved bank debit: accepted at T-7, answered by the bank days later.
		{"balance by bank debit, which settles", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.offSession = "processing"
			raceTheCaller(c)
			c.chargeDay()
			c.flush()
			c.sim.settleDebit("succeeded")

			want := deposited(made)
			want.paid = made.Quote.TotalCents
			want.mail[mReceipt] = 1
			return map[string]expect{made.Code: want}
		}},

		{"balance by bank debit, which bounces, then paid by link", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.offSession = "processing"
			raceTheCaller(c)
			c.chargeDay()
			c.flush()
			c.sim.settleDebit("failed")
			c.flush()

			link := c.open(made.Code)
			c.flush()
			c.sim.pay(link.IntentID, "4242")

			want := deposited(made)
			want.paid = made.Quote.TotalCents
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.mail[mReceipt] = 1
			want.push["balance"] = 1
			return map[string]expect{made.Code: want}
		}},

		{"balance declined (9995), then paid by link", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.offSession = "insufficient_funds"
			raceTheCaller(c)
			c.chargeDay()
			c.flush()

			link := c.open(made.Code)
			c.flush()
			c.sim.pay(link.IntentID, "3155")

			want := deposited(made)
			want.paid = made.Quote.TotalCents
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.mail[mReceipt] = 1
			want.push["balance"] = 1
			return map[string]expect{made.Code: want}
		}},

		// Decision #30: the owner keys a card in while the guest pays the
		// emailed link, and both go through.
		{"balance paid twice: keyed-in card and emailed link", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.offSession = "insufficient_funds"
			c.chargeDay()
			c.flush()

			link := c.open(made.Code)
			keyed, err := payments.OpenKeyedIn(c.ctx, c.q, c.sim, made.Code)
			if err != nil {
				c.t.Fatalf("opening the keyed-in card: %v", err)
			}
			c.flush()
			c.sim.pay(keyed.IntentID, "4242")
			c.sim.pay(link.IntentID, "4242")
			c.flush()
			c.runJobs()
			c.flush()
			c.sim.settle()

			balance := made.Quote.TotalCents - made.Quote.DepositCents
			want := deposited(made)
			want.paid = made.Quote.TotalCents + balance
			want.refunded = balance
			want.refundJobs = 1
			want.mail[mRefused] = 1
			want.mail[mOwnerRefused] = 1
			want.mail[mReceipt] = 1
			want.mail[mRefundSent] = 1
			want.push["balance"] = 1
			want.push["overpaid"] = 1
			return map[string]expect{made.Code: want}
		}},

		{"guest cancels, refund arrives (refund.updated → succeeded)", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			cancelled := cancelNow(c, made.Code)
			raceTheCaller(c)
			c.runJobs()
			c.flush()
			c.sim.settle()

			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.DepositCents,
				refunded:   cancelled.RefundCents,
				refundJobs: 1,
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 1},
				push:       map[string]int{"new": 1},
				card:       true,
			}}
		}},

		{"goodwill refund from the console", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, 2000, ""); err != nil {
				c.t.Fatalf("queueing the refund: %v", err)
			}
			raceTheCaller(c)
			c.runJobs()
			c.flush()
			c.sim.settle()

			want := deposited(made)
			want.refunded = 2000
			want.refundJobs = 1
			want.mail[mRefundSent] = 1
			return map[string]expect{made.Code: want}
		}},

		// ADV-REFUND-2: accepted, then sent back by the bank days later. On odd
		// runs refund.failed reaches the webhook before the job has written
		// the refund down, and has to wait for it.
		{"refund fails after it was sent (refund.failed)", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, 2000, ""); err != nil {
				c.t.Fatalf("queueing the refund: %v", err)
			}
			c.sim.refundsFail = true
			if c.run%2 == 1 {
				c.sim.during = func() {
					c.sim.during = nil
					c.sim.settle()
					c.flush()
				}
			}
			c.runJobs()
			c.flush()
			c.sim.settle()

			want := deposited(made)
			want.refundFailed = 2000
			want.refundJobs = 1
			want.mail[mRefundSent] = 1
			want.mail[mRefundFailed] = 1
			want.push["refund-failed"] = 1
			return map[string]expect{made.Code: want}
		}},

		{"cancellation refund fails", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			cancelled := cancelNow(c, made.Code)
			c.sim.refundsFail = true
			c.runJobs()
			c.flush()
			c.sim.settle()

			return map[string]expect{made.Code: {
				status:       booking.StatusCancelled,
				paid:         made.Quote.DepositCents,
				refundFailed: cancelled.RefundCents,
				refundJobs:   1,
				mail:         map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 1, mRefundFailed: 1},
				push:         map[string]int{"new": 1, "refund-failed": 1},
				card:         true,
			}}
		}},

		// The inn undoes a refund in Stripe's dashboard, minutes after sending it
		// from the console: the money never left.
		{"goodwill refund undone in the dashboard", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			if err := payments.QueueManualRefund(c.ctx, c.q, made.Code, 2000, ""); err != nil {
				c.t.Fatalf("queueing the refund: %v", err)
			}
			c.runJobs()
			c.sim.cancelRefunds()

			want := deposited(made)
			want.refundFailed = 2000
			want.refundJobs = 1
			want.mail[mRefundSent] = 1
			want.push["refund-failed"] = 1
			return map[string]expect{made.Code: want}
		}},

		// Money given back from Stripe's own dashboard, which this site hears of
		// only by event, and then the guest cancels.
		{"refunded in the dashboard, then cancelled", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.dashboardRefund(c.sim.succeededIntents(made.Code)[0].ID, 5000)
			c.flush()
			cancelled := cancelNow(c, made.Code)
			c.runJobs()
			c.flush()
			c.sim.settle()

			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.DepositCents,
				refunded:   5000 + cancelled.RefundCents,
				refundJobs: 1,
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 1},
				push:       map[string]int{"new": 1},
				card:       true,
			}}
		}},

		// The same, and the bank sends it back. Made and failed can arrive in
		// either order, and either way the inn holds the money again.
		{"refunded in the dashboard, which fails", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.dashboardRefund(c.sim.succeededIntents(made.Code)[0].ID, 5000)
			c.sim.refundsFail = true
			c.sim.settle()

			want := deposited(made)
			want.refundFailed = 5000
			want.mail[mRefundFailed] = 1
			want.push["refund-failed"] = 1
			return map[string]expect{made.Code: want}
		}},

		// Decision #24, the room still free: the late payment takes it back.
		{"paid after the hold lapsed, room still free", func(c *chaosRun) map[string]expect {
			made := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(made.Code)
			c.flush()
			c.lapse(made.Code)
			c.sim.pay(opened.IntentID, "3155")
			return map[string]expect{made.Code: deposited(made)}
		}},

		// Decision #24, the room resold: the guest gets everything back and
		// the guest now holding the room keeps it.
		{"paid after the hold lapsed, room resold", func(c *chaosRun) map[string]expect {
			late := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(late.Code)
			c.flush()
			c.lapse(late.Code)
			next := c.book("rose-chamber", "Mary Somerville")
			c.sim.pay(opened.IntentID, "4242")
			c.flush()
			c.runJobs()
			c.flush()
			c.sim.settle()

			return map[string]expect{
				late.Code: {
					status:     booking.StatusCancelled,
					paid:       late.Quote.DepositCents,
					refunded:   late.Quote.DepositCents,
					refundJobs: 1,
					mail:       map[string]int{mCancelled: 1},
					card:       true,
				},
				next.Code: {status: booking.StatusPending},
			}
		}},

		// The T-7 charge racing the guest's own cancellation: the job decided
		// to charge, the guest cancelled, and then the money landed.
		{"balance lands after the guest cancelled", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			var cancelled payments.Cancellation
			c.sim.beforeCharge = func() { cancelled = cancelNow(c, made.Code) }
			raceTheCaller(c)
			c.chargeDay()
			c.flush()
			c.runJobs()
			c.flush()
			c.sim.settle()

			balance := made.Quote.TotalCents - made.Quote.DepositCents
			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.TotalCents,
				refunded:   cancelled.RefundCents + balance,
				refundJobs: 2,
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mCancelled: 2},
				push:       map[string]int{"new": 1},
				card:       true,
			}}
		}},

		// The emailed link after a refused T-7 charge, paid once the guest has
		// already cancelled: the money goes straight back.
		{"balance link paid after the guest cancelled", func(c *chaosRun) map[string]expect {
			made := payDeposit(c, "4242")
			c.sim.offSession = "insufficient_funds"
			c.chargeDay()
			c.flush()
			link := c.open(made.Code)
			c.flush()
			cancelled := cancelNow(c, made.Code)
			raceTheCaller(c)
			c.sim.pay(link.IntentID, "4242")
			c.flush()
			c.runJobs()
			c.flush()
			c.sim.settle()

			balance := made.Quote.TotalCents - made.Quote.DepositCents
			return map[string]expect{made.Code: {
				status:     booking.StatusCancelled,
				paid:       made.Quote.TotalCents,
				refunded:   cancelled.RefundCents + balance,
				refundJobs: 2,
				mail:       map[string]int{mConfirmation: 1, mOwner: 1, mRefused: 1, mOwnerRefused: 1, mCancelled: 2},
				push:       map[string]int{"new": 1, "balance": 1},
				card:       true,
			}}
		}},

		// A booking taken on the telephone and paid by a card the owner keys
		// in while the guest reads it out.
		{"phone booking paid by keyed-in card (MOTO)", func(c *chaosRun) map[string]expect {
			made := c.phoneBooking("rose-chamber")
			keyed, err := payments.OpenKeyedIn(c.ctx, c.q, c.sim, made.Code)
			if err != nil {
				c.t.Fatalf("opening the keyed-in card: %v", err)
			}
			c.flush()
			c.sim.pay(keyed.IntentID, "4242")

			return map[string]expect{made.Code: {
				status: booking.StatusConfirmed,
				paid:   made.Quote.TotalCents,
				mail:   map[string]int{mConfirmation: 1, mOwner: 1, mReceipt: 1},
				push:   map[string]int{"new": 1},
			}}
		}},
	}
}
