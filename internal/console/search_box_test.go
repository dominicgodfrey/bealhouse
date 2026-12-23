package console_test

import (
	"context"
	"strings"
	"testing"

	"bealhouse/internal/console"
)

// The search box offers "K3F9QX" as its example of a booking code and "a phone
// number" in its hint. Neither was found the way a person has them: the code
// without its BH-, or the number punctuated otherwise than it was saved
// (CONSOLE-7).
func TestTheSearchFindsACodeAndAPhoneNumberAsPeopleSayThem(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()

	in := manual(t, firstRoomSlug(t, tx), 0, 3)
	in.Phone = "603-555-0177"
	made, err := o.CreateBooking(ctx, in)
	if err != nil {
		t.Fatalf("taking a booking: %v", err)
	}
	bare := strings.TrimPrefix(made.Code, "BH-")

	for _, typed := range []string{
		made.Code, strings.ToLower(made.Code), // both work already
		bare, strings.ToLower(bare), "bh " + bare, "BH" + bare,
		"6035550177", "(603) 555-0177", "603 555 0177", "+1 603-555-0177", "555 0177",
		"\u202a(603)\u00a0555\u20110177\u202c", // as a phone copies it
	} {
		stays, err := o.Bookings(ctx, console.BookingFilter{Query: typed})
		if err != nil {
			t.Fatalf("searching bookings for %q: %v", typed, err)
		}
		people, err := o.Guests(ctx, console.GuestSearch{Query: typed})
		if err != nil {
			t.Fatalf("searching guests for %q: %v", typed, err)
		}
		if len(stays) != 1 || len(people) != 1 {
			t.Errorf("%q found %d bookings and %d people, want 1 and 1", typed, len(stays), len(people))
		}
	}

	// The digits rule must not make a short number match half the book.
	for _, typed := range []string{"---", "(", "BH-", "5550177@example.org", "603555"} {
		if stays, err := o.Bookings(ctx, console.BookingFilter{Query: typed}); err != nil || len(stays) != 0 {
			t.Errorf("%q found %d bookings, %v; want none", typed, len(stays), err)
		}
	}
}
