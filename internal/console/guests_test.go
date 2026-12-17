package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// A guest's card counts each stay once and each note once, however many of
// the other they have (P7-DB-1).
//
// Both are one-to-many from the guest, and joining the two to the guest in one
// FROM multiplies them: every booking row met every note row, so a regular with
// two stays and three notes read as six stays, six notes and three times the
// money they had paid.
func TestAGuestCardCountsStaysAndNotesOnceEach(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	name, email, phone := guest(t)

	var codes []string
	for _, span := range [][2]int{{0, 2}, {10, 13}} {
		made, err := o.CreateBooking(ctx, console.ManualBooking{
			RoomSlug: firstRoomSlug(t, tx),
			Checkin:  date(span[0]),
			Checkout: date(span[1]),
			Guests:   2,
			Name:     name,
			Email:    email,
			Phone:    phone,
		})
		if err != nil {
			t.Fatalf("taking a manual booking: %v", err)
		}
		codes = append(codes, made.Code)
	}
	// What each stay has collected, set directly: how the money arrived is not
	// what is being tested, and the card sums whatever the column holds.
	if _, err := tx.Exec(ctx,
		`UPDATE bookings SET amount_paid_cents = 1000 WHERE code = ANY($1)`, codes); err != nil {
		t.Fatalf("recording what each stay paid: %v", err)
	}

	cards, err := o.Guests(ctx, console.GuestSearch{Query: email})
	if err != nil || len(cards) != 1 {
		t.Fatalf("finding the guest: %d cards, %v", len(cards), err)
	}
	for i, body := range []string{"Likes the garden room", "Arrives late", "Allergic to feathers"} {
		if _, err := o.AddNote(ctx, cards[0].ID, 0, body); err != nil {
			t.Fatalf("adding note %d: %v", i, err)
		}
	}

	cards, err = o.Guests(ctx, console.GuestSearch{Query: email})
	if err != nil || len(cards) != 1 {
		t.Fatalf("finding the guest again: %d cards, %v", len(cards), err)
	}
	got := cards[0]
	if got.Stays != 2 || got.Notes != 3 || got.LifetimeCents != 2000 {
		t.Errorf("card shows %d stays, %d notes and %d cents; want 2 stays, 3 notes and 2000 cents",
			got.Stays, got.Notes, got.LifetimeCents)
	}
}
