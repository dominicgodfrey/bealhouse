package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// Each stay keeps the name it was booked under, and "every screen and message
// about a stay reads those" (decision #31, ADV-BOOK-3). The stays in a guest's
// file were labelled with the guest row's name instead, which anybody holding
// a free room under that address can change for nothing (CHK-CONSOLE-1).
func TestAGuestsFileKeepsTheNameEachStayWasBookedUnder(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	slug := firstRoomSlug(t, tx)

	first := manual(t, slug, 0, 3)
	first.Name = "Sarah Whitfield"
	paid, err := o.CreateBooking(ctx, first)
	if err != nil {
		t.Fatalf("taking the first booking: %v", err)
	}
	later := manual(t, slug, 10, 12)
	later.Name = "Somebody Else"
	if _, err := o.CreateBooking(ctx, later); err != nil {
		t.Fatalf("taking the second booking: %v", err)
	}

	list, err := o.Bookings(ctx, console.BookingFilter{Query: paid.Code})
	if err != nil || len(list) != 1 || list[0].GuestName != first.Name {
		t.Fatalf("the bookings list: %+v, %v; want %s", list, err, first.Name)
	}
	file, err := o.Guest(ctx, list[0].GuestID)
	if err != nil {
		t.Fatalf("opening the file: %v", err)
	}
	for _, s := range file.Bookings {
		if s.Code == paid.Code && s.GuestName != first.Name {
			t.Errorf("%s was booked by %q and reads %q in the guest's file", s.Code, first.Name, s.GuestName)
		}
	}
}
