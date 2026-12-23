package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/civil"
	"bealhouse/internal/console"
)

// "last here" is a day the guest was here. It was the latest check-out of any
// confirmed stay, so somebody who has only booked read as "1 stay, last here"
// on a date next year, and a regular's real last visit disappeared behind the
// one they have coming (CONSOLE-8). GuestCard's own comment calls greeting a
// first-time visitor as a regular the mistake the count exists to avoid.
func TestAStayStillToComeIsNotAVisit(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()

	in := manual(t, firstRoomSlug(t, tx), 0, 3)
	if _, err := o.CreateBooking(ctx, in); err != nil {
		t.Fatalf("taking a booking: %v", err)
	}
	card := func() console.GuestCard {
		t.Helper()
		cards, err := o.Guests(ctx, console.GuestSearch{Query: in.Email})
		if err != nil || len(cards) != 1 {
			t.Fatalf("finding the guest: %d cards, %v", len(cards), err)
		}
		return cards[0]
	}

	if got := card(); got.Stays != 0 || got.LastCheckout != "" {
		t.Errorf("a guest who has never been reads as %d stay(s), last here %q", got.Stays, got.LastCheckout)
	}
	file, err := o.Guest(ctx, card().ID)
	if err != nil {
		t.Fatalf("opening the file: %v", err)
	}
	if file.Guest.Stays != 0 {
		t.Errorf("their file counts %d completed stay(s), want none", file.Guest.Stays)
	}

	// And once they have been, that visit is the one that shows.
	in.Checkin, in.Checkout = date(10), date(12)
	been, err := o.CreateBooking(ctx, in)
	if err != nil {
		t.Fatalf("taking a second booking: %v", err)
	}
	left := civil.AddDays(civil.Today(), -20)
	if _, err := tx.Exec(ctx, "UPDATE bookings SET checkin = $2, checkout = $3 WHERE code = $1",
		been.Code, civil.AddDays(left, -2), left); err != nil {
		t.Fatalf("moving that stay into the past: %v", err)
	}
	if got := card(); got.Stays != 1 || got.LastCheckout != left.Format("2006-01-02") {
		t.Errorf("a guest who left on %s reads as %d stay(s), last here %q",
			left.Format("2006-01-02"), got.Stays, got.LastCheckout)
	}
}
