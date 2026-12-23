package httpx

import (
	"net/http"
	"testing"
	"time"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
)

// Somebody holds tonight's room just before midnight and reloads the pay page
// just after it, when the hold has lapsed. That night is over: the payment
// could only be taken and sent back, less Stripe's fee, so it is not opened.
func TestThePayPageIsNotOpenedForALapsedHoldWhoseArrivalHasPassed(t *testing.T) {
	c := newChaosRun(t)
	made := c.book("rose-chamber", "Ada Lovelace")
	yesterday, tomorrow := civil.AddDays(civil.Today(), -1), civil.AddDays(civil.Today(), 1)
	for _, sql := range []string{
		`DELETE FROM room_occupancy WHERE booking_id = (SELECT id FROM bookings WHERE code = $1) AND $2::date < $3::date`,
		`UPDATE bookings SET checkin = $2, checkout = $3 WHERE code = $1`,
		`UPDATE booking_rooms SET checkin = $2, checkout = $3 WHERE booking_id = (SELECT id FROM bookings WHERE code = $1)`,
	} {
		if _, err := c.tx.Exec(c.ctx, sql, made.Code, yesterday, tomorrow); err != nil {
			t.Fatalf("letting midnight pass: %v", err)
		}
	}

	links := booking.NewLinks(linkSecret)
	rec := openPaymentAs(t, createPaymentIntent(c.q, c.sim, "pk_test", links), made.Code,
		links.SignPay(made.Code, time.Now().Add(time.Hour)))
	if rec.Code == http.StatusConflict {
		return
	}
	t.Errorf("the pay page answered %d for a night that is over, want 409", rec.Code)

	// What opening it leads to.
	for id := range c.sim.intents {
		c.sim.pay(id, "4242")
	}
	c.flush()
	got := c.read(made.Code)
	t.Logf("and paying it: %s, %d taken, %d refund queued", got.Status, got.Paid, got.RefundJobs)
}
