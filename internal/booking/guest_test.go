package booking

import (
	"testing"
)

// The name and number on a stay are the ones given for that stay
// (ADV-BOOK-3).
//
// Guests are one row per email address, and booking again with the same
// address updates that row — which is right for the guest file, and was wrong
// for every booking already pointing at it. Anybody who knew a guest's email
// could hold any free room, pay nothing, and from then on the console showed
// their name and their telephone number on that guest's confirmed stay: the
// number the owner rings about a late arrival or a road closed by snow, and the
// name the inn's own emails greet the guest by. The same thing happens without
// anybody meaning harm when one person books for two people from one address.
func TestABookingKeepsTheNameAndNumberItWasMadeWith(t *testing.T) {
	ctx, q, b := setup(t)

	// A confirmed stay, taken on the phone.
	phone := request()
	phone.Manual = true
	stay := create(t, ctx, b, phone)

	// Somebody else, with the same address in another case, holds a different
	// room and walks away.
	other := request()
	other.RoomSlug = "back-lavender"
	other.Guests = 1
	other.Guest = Guest{Name: "Mallory", Email: "ADA@example.com", Phone: "212-555-0199"}
	create(t, ctx, b, other)

	row, err := q.GetBookingByCode(ctx, stay.Code)
	if err != nil {
		t.Fatalf("reading the stay back: %v", err)
	}
	if row.GuestName != "Ada Lovelace" || row.GuestPhone != "603-555-0100" {
		t.Errorf("the confirmed stay now reads %q, %q; want the details it was booked with",
			row.GuestName, row.GuestPhone)
	}
}
