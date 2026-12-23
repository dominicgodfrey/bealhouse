package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/civil"
	"bealhouse/internal/console"
)

// "Bookings you take yourself are not limited", say Settings and
// availability.Request.Owner. Nights were priced only 24 months out, so a
// wedding party ringing about a date past that was refused, with advice to add
// a season that the inn already has (DATES-7).
func TestAPhoneBookingPastTheCalendarIsTakenWhenASeasonCoversIt(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	arrive := civil.AddMonths(civil.Today(), 26)

	if _, err := o.SaveSeasonAndRebuild(ctx, console.SaveSeason{
		Name:     "Standard as seeded, for years",
		StartsOn: civil.Today().Format("2006-01-02"),
		EndsOn:   civil.AddMonths(civil.Today(), 60).Format("2006-01-02"),
		Priority: 50,
		Prices:   priceEveryRoom(t, tx, 21000),
	}); err != nil {
		t.Fatalf("saving the season: %v", err)
	}

	in := manual(t, firstRoomSlug(t, tx), 0, 0)
	in.Checkin = arrive.Format("2006-01-02")
	in.Checkout = civil.AddDays(arrive, 3).Format("2006-01-02")
	made, err := o.CreateBooking(ctx, in)
	if err != nil {
		t.Fatalf("refused, with a season covering those nights: %v", err)
	}
	if made.Quote.RoomSubtotalCents != 3*21000 {
		t.Errorf("room subtotal %d, want three nights at the season's price", made.Quote.RoomSubtotalCents)
	}
}
