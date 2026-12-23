package console_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	"bealhouse/internal/email"
	"bealhouse/internal/gateway"
)

// A payment link the owner sends today has to open today. It was signed to
// thirty days after check-out whatever the date, so asking a guest who left
// owing five weeks ago for the money sent a link already dead, and "Send it
// again" sent another (CONSOLE-6). Signed and checked with the real signer.
func TestAPaymentLinkSentLongAfterTheStayStillOpens(t *testing.T) {
	_, tx := ops(t)
	ctx := context.Background()
	links := booking.NewLinks("a-secret-long-enough-for-the-signer-to-take")
	paper := letterhead
	paper.PayLink = func(code string, expires time.Time) string {
		return links.PayURL(paper.SiteURL, code, expires)
	}
	o := console.New(tx, nil, paper, console.Processor{Gateway: gateway.Disabled{}})

	made, err := o.CreateBooking(ctx, manual(t, firstRoomSlug(t, tx), 0, 3))
	if err != nil {
		t.Fatalf("taking a booking: %v", err)
	}
	left := civil.AddDays(civil.Today(), -35)
	if _, err := tx.Exec(ctx, "UPDATE bookings SET checkin = $2, checkout = $3 WHERE code = $1",
		made.Code, civil.AddDays(left, -3), left); err != nil {
		t.Fatalf("moving the stay into the past: %v", err)
	}

	detail, err := o.Booking(ctx, made.Code, civil.Today())
	if err != nil || !detail.Collectable {
		t.Fatalf("collectable = %v, %v; the screen has to be offering the link", detail.Collectable, err)
	}
	if err := o.RequestPayment(ctx, made.Code); err != nil {
		t.Fatalf("emailing the link: %v", err)
	}
	mail := queuedMail(t, tx, email.PaymentRequest, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d payment requests queued, want 1", len(mail))
	}
	link, err := url.Parse(field(t, mail[0], "PayURL"))
	if err != nil {
		t.Fatalf("reading the link: %v", err)
	}
	if !links.ValidPay(made.Code, link.Query().Get("t"), time.Now()) {
		t.Errorf("the guest is sent %s, which the pay page already refuses", link.Path)
	}
}
