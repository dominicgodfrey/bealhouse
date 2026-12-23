package httpx

import (
	"net/http"
	"testing"
	"time"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
)

// A guest holds one room, opens its pay page, and holds a second room with
// their address typed in other capitals. The first room's pay page has to open
// again: it is the same payment, and Stripe refuses a repeated request whose
// details have changed.
func TestAPayPageOpensAgainAfterTheEmailIsRetypedInCapitals(t *testing.T) {
	c := newChaosRun(t)
	links := booking.NewLinks(linkSecret)
	h := createPaymentIntent(c.q, c.sim, "pk_test", links)

	first := c.book("rose-chamber", "Ada Lovelace")
	token := links.SignPay(first.Code, time.Now().Add(time.Hour))
	if rec := openPaymentAs(t, h, first.Code, token); rec.Code != http.StatusCreated {
		t.Fatalf("opening the pay page answered %d: %s", rec.Code, rec.Body)
	}

	if _, err := booking.Create(c.ctx, c.tx, booking.Request{
		RoomSlug: "back-lavender",
		Checkin:  civil.AddDays(civil.Today(), chaosIn),
		Checkout: civil.AddDays(civil.Today(), chaosOut),
		Guests:   2, AcceptedPolicies: true,
		Guest: booking.Guest{Name: "Ada Lovelace", Email: "Ada.Lovelace@Example.com", Phone: "603-555-0100"},
	}); err != nil {
		t.Fatalf("holding the second room: %v", err)
	}

	if rec := openPaymentAs(t, h, first.Code, token); rec.Code != http.StatusCreated {
		t.Errorf("reloading the first room's pay page answered %d: %s", rec.Code, rec.Body)
	}
}
