package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// "Their history and notes" on a booking is drawn only when the answer carries
// the guest's id, and it never did, so the owner had no way from a stay to what
// they had written down about the person (CONSOLE-9).
func TestABookingLeadsToItsGuestsFile(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()

	in := manual(t, firstRoomSlug(t, tx), 0, 3)
	made, err := o.CreateBooking(ctx, in)
	if err != nil {
		t.Fatalf("taking a booking: %v", err)
	}
	cards, err := o.Guests(ctx, console.GuestSearch{Query: in.Email})
	if err != nil || len(cards) != 1 {
		t.Fatalf("finding the guest: %d cards, %v", len(cards), err)
	}
	detail, err := o.Booking(ctx, made.Code, day(-30))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}
	if detail.Stay.GuestID != cards[0].ID {
		t.Errorf("the booking names guest %d, want %d", detail.Stay.GuestID, cards[0].ID)
	}
}
