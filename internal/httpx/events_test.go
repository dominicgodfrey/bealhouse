package httpx

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
)

// sweepJob is the hold sweep as the server runs it, every minute.
func sweepJob(c *chaosRun) {
	c.t.Helper()
	if err := missedEvents(c).Before(booking.SweepJob(c.q))(c.ctx, nil); err != nil {
		c.t.Fatalf("the sweep failed: %v", err)
	}
}

// lapseHold runs a booking's hold out, and with grace also the longer time a
// payment under way is given.
func lapseHold(c *chaosRun, code string, grace bool) {
	c.t.Helper()
	if _, err := c.tx.Exec(c.ctx, `
		UPDATE room_occupancy SET expires_at = now() - interval '1 second'
		WHERE booking_id = (SELECT id FROM bookings WHERE code = $1)`, code); err != nil {
		c.t.Fatal(err)
	}
	if !grace {
		return
	}
	if _, err := c.tx.Exec(c.ctx,
		`UPDATE bookings SET payment_started_at = now() - interval '1 day' WHERE code = $1`, code); err != nil {
		c.t.Fatal(err)
	}
}

// A guest pays and Stripe's webhook does not get through: the endpoint is
// still registered on the old domain, or its signing secret is wrong. Stripe
// holds the money and says so to anybody who asks. The room has to stay theirs.
func TestAPaidDepositWhoseWebhookNeverComesDoesNotLoseTheRoom(t *testing.T) {
	for name, grace := range map[string]bool{
		"the hold runs out":                 false,
		"the payment grace period runs out": true,
	} {
		t.Run(name, func(t *testing.T) {
			c := newChaosRun(t)
			made := c.book("rose-chamber", "Ada Lovelace")
			opened := c.open(made.Code)
			c.sim.pay(opened.IntentID, "4242")
			late := c.sim.take() // and nothing arrives

			lapseHold(c, made.Code, grace)
			sweepJob(c)

			if _, err := booking.Create(c.ctx, c.tx, booking.Request{
				RoomSlug: "rose-chamber",
				Checkin:  civil.AddDays(civil.Today(), chaosIn),
				Checkout: civil.AddDays(civil.Today(), chaosOut),
				Guests:   2, AcceptedPolicies: true,
				Guest: booking.Guest{Name: "Mary Somerville", Email: "mary@example.com", Phone: "603-555-0102"},
			}); err == nil {
				t.Error("the room a guest has paid for was sold to somebody else")
			}
			c.check(made.Code, deposited(made))

			// And the webhook turns up after all, days late, with the job
			// reading the same events again on either side of it.
			before := c.read(made.Code)
			sweepJob(c)
			c.deliverAll(late)
			sweepJob(c)
			if after := c.read(made.Code); !reflect.DeepEqual(after, before) {
				t.Errorf("the late webhook changed the booking:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}

// Stripe answering nothing is no reason to keep a room nobody paid for.
func TestAbandonedHoldsAreSweptWhileStripeIsDown(t *testing.T) {
	c := newChaosRun(t)
	made := c.book("rose-chamber", "Ada Lovelace")
	c.sim.down = true
	lapseHold(c, made.Code, false)
	sweepJob(c)
	if got := c.read(made.Code); got.Occupancy != 0 {
		t.Errorf("an abandoned hold still has %d nights with Stripe down", got.Occupancy)
	}
}

// stripeSays is a Stripe whose list is whatever the test makes of it.
type stripeSays func(context.Context) ([]gateway.Event, error)

func (f stripeSays) Events(ctx context.Context, _ time.Time) ([]gateway.Event, error) { return f(ctx) }

// One event that cannot be read, however badly, costs itself: the payment
// behind it is recorded.
func TestAnEventThatPanicsDoesNotHoldUpTheRest(t *testing.T) {
	c := newChaosRun(t)
	made := c.book("rose-chamber", "Ada Lovelace")
	c.sim.pay(c.open(made.Code).IntentID, "4242")
	source := stripeSays(func(ctx context.Context) ([]gateway.Event, error) {
		rest, err := c.sim.Events(ctx, time.Time{})
		return append([]gateway.Event{{ID: "evt_hollow", Type: "payment_intent.succeeded"}}, rest...), err
	})
	err := NewMissedEvents(c.q, c.tx, source, chaosOwner, nil, "").CatchUp(c.ctx)
	if err == nil || !strings.Contains(err.Error(), "evt_hollow") {
		t.Errorf("want the broken event reported, got: %v", err)
	}
	c.check(made.Code, deposited(made))
}

// A Stripe that takes the call and never answers holds the sweep up for less
// than the minute it comes round in.
func TestAStripeThatNeverAnswersHoldsTheSweepUpForSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := stripeSays(func(ctx context.Context) ([]gateway.Event, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		began, swept := time.Now(), false
		job := NewMissedEvents(nil, nil, silent, "", nil, "").Before(func(ctx context.Context, _ []byte) error {
			swept = ctx.Err() == nil
			return nil
		})
		if err := job(t.Context(), nil); err != nil || !swept {
			t.Errorf("the sweep did not run: %v", err)
		}
		if took := time.Since(began); took > 30*time.Second {
			t.Errorf("held up for %s", took)
		}
	})
}

// A key that may not read events fails every minute for as long as it is there.
// Somebody has to hear of it, and go on hearing of everything else too.
func TestStripeRefusingItsEventsIsReportedOnceAnHour(t *testing.T) {
	c := newChaosRun(t)
	c.sim.down = true
	missed := missedEvents(c)
	job := missed.Before(func(context.Context, []byte) error { return nil })

	logged := captureLog(t)
	minutes := func(n int) (errors int) {
		logged.Reset()
		for range n {
			if err := job(c.ctx, nil); err != nil {
				t.Fatal(err)
			}
		}
		if all := strings.Count(logged.String(), "could not catch up"); all != n {
			t.Errorf("%d of %d failures are in the log", all, n)
		}
		return strings.Count(logged.String(), "level=ERROR")
	}
	if got := minutes(5); got != 1 {
		t.Errorf("reported %d times in five minutes, want once", got)
	}
	missed.reported = missed.reported.Add(-eventsReported)
	if got := minutes(5); got != 1 {
		t.Errorf("reported %d times once an hour had passed, want once more", got)
	}
}

// The server charged the balance and died before writing it down, no webhook
// came, and by the next scan Stripe has forgotten the request's idempotency
// key. Charging again would take the balance twice.
func TestABalanceTakenButNeverRecordedIsNotTakenAgain(t *testing.T) {
	c := newChaosRun(t)
	made := payDeposit(c, "4242")

	b, err := c.q.GetBookingForPayment(c.ctx, made.Code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.sim.ChargeOffSession(c.ctx, payments.OffSessionRequest{
		BookingCode: made.Code, AmountCents: b.TotalCents - b.AmountPaidCents,
		CustomerID: "cus", PaymentMethodID: "pm",
	}); err != nil {
		t.Fatal(err)
	}
	c.sim.take()
	clear(c.sim.keys)

	if _, err := c.tx.Exec(c.ctx, `UPDATE bookings SET balance_charge_at = $2 WHERE code = $1`,
		made.Code, civil.AddDays(civil.Today(), -1)); err != nil {
		t.Fatal(err)
	}
	err = missedEvents(c).Before(payments.ChargeJob(c.q, c.tx, c.sim, chaosOwner))(c.ctx, nil)
	if err != nil && strings.Contains(err.Error(), made.Code) {
		t.Fatal(err)
	}

	want := deposited(made)
	want.paid = made.Quote.TotalCents
	want.mail[mReceipt] = 1
	c.check(made.Code, want)
}

// The list holds other people's payments too, and bookings this database has
// never had. Each is passed over once and for good, and none of them stops the
// payment behind it.
func TestEventsThatAreNotOursDoNotHoldUpTheRest(t *testing.T) {
	c := newChaosRun(t)
	stranger := &pIntent{ID: "pi_stranger", Amount: 500, Received: 500, Status: "succeeded"}
	c.sim.emit("payment_intent.succeeded", c.sim.intentObject(stranger), nil, "")
	missing := &pIntent{ID: "pi_missing", Code: "BH-NOSUCH", Kind: payments.KindDeposit, Amount: 500, Received: 500, Status: "succeeded"}
	c.sim.emit("payment_intent.succeeded", c.sim.intentObject(missing), nil, "")
	broken := &pIntent{ID: "pi_broken", Code: "BH-NOSUCH", Kind: "nonsense", Amount: 500, Received: 500, Status: "succeeded"}
	c.sim.emit("payment_intent.succeeded", c.sim.intentObject(broken), nil, "")

	// And money given back for a payment the site never took.
	c.sim.intents["pi_stranger"] = stranger
	c.sim.dashboardRefund("pi_stranger", 100)
	c.sim.refundsFail = true
	c.sim.settle()

	made := c.book("rose-chamber", "Ada Lovelace")
	c.sim.pay(c.open(made.Code).IntentID, "4242")
	for _, ev := range c.sim.take() {
		// The webhook answers 200 to all of them but the unreadable one, which
		// is the job's to carry on past below.
		if !strings.Contains(string(ev.Body), "pi_broken") && !strings.Contains(string(ev.Body), made.Code) {
			c.deliverAll([]pEvent{ev})
		}
	}
	if len(c.backlog) > 0 {
		t.Errorf("Stripe is asked to send %d events again that will never be ours", len(c.backlog))
	}

	logged := captureLog(t)
	missed := missedEvents(c)
	for range 3 {
		err := missed.CatchUp(c.ctx)
		// The unreadable one is reported every time, and it alone.
		if err == nil || strings.Count(err.Error(), "evt_") != 1 {
			t.Errorf("want the one broken event reported, got: %v", err)
		}
	}
	c.check(made.Code, deposited(made))
	if n := strings.Count(logged.String(), "BH-NOSUCH"); n != 1 {
		t.Errorf("the missing booking was logged %d times, want once:\n%s", n, logged)
	}
}

// After the database is put back from last night's backup, Stripe reports a
// payment for a booking made since, which is not there. Somebody types the
// stay in again and gives it its old code, and the payment has to find it,
// whether the site reads it again or "Resend" is pressed in the dashboard.
func TestAPaymentFindsABookingThatIsPutBackLater(t *testing.T) {
	for name, resent := range map[string]bool{"at the next reading": false, "when it is resent": true} {
		t.Run(name, func(t *testing.T) {
			c := newChaosRun(t)
			made := c.book("rose-chamber", "Ada Lovelace")
			c.sim.pay(c.open(made.Code).IntentID, "4242")
			paid := c.sim.take()
			rename := func(from, to string) {
				if _, err := c.tx.Exec(c.ctx, `UPDATE bookings SET code = $2 WHERE code = $1`, from, to); err != nil {
					t.Fatal(err)
				}
			}

			rename(made.Code, "BH-ELSEWHERE")
			missed := missedEvents(c)
			for range 2 {
				if err := missed.CatchUp(c.ctx); err != nil {
					t.Fatal(err)
				}
			}
			rename("BH-ELSEWHERE", made.Code)

			if resent {
				c.deliverAll(paid)
			} else if err := missed.CatchUp(c.ctx); err != nil {
				t.Fatal(err)
			}
			c.check(made.Code, deposited(made))
		})
	}
}

// captureLog collects what is logged until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// A genuine delivery that does not verify means the endpoint's secret is wrong
// here, and every payment is being turned away: that has to reach somebody. A
// stranger's POST with no signature does not.
func TestABadSignatureIsLoggedAsAnError(t *testing.T) {
	for signature, want := range map[string]string{"t=1,v1=00": "level=ERROR", "": "level=WARN"} {
		logged := captureLog(t)
		req := httptest.NewRequest(http.MethodPost, "/webhooks/stripe", strings.NewReader(`{}`)).
			WithContext(context.Background())
		if signature != "" {
			req.Header.Set(gateway.SignatureHeader, signature)
		}
		stripeWebhook(forbiddenBeginner{t}, hookSecret, letterhead{})(httptest.NewRecorder(), req)
		if !strings.Contains(logged.String(), want) {
			t.Errorf("signature %q: want %s, logged %s", signature, want, logged)
		}
	}
}

// The endpoint in Stripe's dashboard is set up by hand from the list in the
// deploy guide, so the list there has to be the one the code acts on.
func TestTheDeployGuideListsTheWebhookEvents(t *testing.T) {
	guide, err := os.ReadFile("../../deploy/README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, list, found := strings.Cut(string(guide), "<!-- webhook events -->")
	list, _, closed := strings.Cut(list, "<!-- /webhook events -->")
	if !found || !closed {
		t.Fatal("deploy/README.md has lost its marked list of webhook events")
	}
	listed := regexp.MustCompile("`([a-z_]+(?:\\.[a-z_]+)+)`").FindAllStringSubmatch(list, -1)
	var got []string
	for _, m := range listed {
		got = append(got, m[1])
	}
	want := slices.Clone(gateway.EventTypes)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("deploy/README.md lists %v, the code acts on %v", got, want)
	}
}

// Stripe lists a refund made in its dashboard ahead of the payment it came off,
// which two events of the same second may be, or the payment could not be
// recorded at that reading. The refund is of money nobody here has heard of,
// this time: the next reading has to look at it again.
func TestADashboardRefundListedBeforeItsPaymentIsReadAgain(t *testing.T) {
	c := newChaosRun(t)
	made := c.book("rose-chamber", "Ada Lovelace")
	intent := c.open(made.Code).IntentID
	c.sim.pay(intent, "4242")
	c.sim.dashboardRefund(intent, 2000)
	slices.Reverse(c.sim.record)

	c.catchUp()
	c.catchUp()
	if got := c.read(made.Code); got.Paid != made.Quote.DepositCents || got.RefundedNet != 2000 {
		t.Errorf("the ledger has %d paid and %d given back, want %d and 2000", got.Paid, got.RefundedNet, made.Quote.DepositCents)
	}
}
