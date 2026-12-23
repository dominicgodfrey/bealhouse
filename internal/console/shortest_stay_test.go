package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/availability"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
)

// "Saved. The website uses these from now on." has to be true of the shortest
// stay as well. The calendar carries a copy of it on every night, and saving
// the setting left those copies at the old number until the next season save
// or the monthly job (CONSOLE-1): the policies page promised one rule and the
// search sold by the other.
func TestSavingTheShortestStayChangesWhatTheWebsiteSells(t *testing.T) {
	arrival := civil.AddDays(civil.Today(), 340)
	for _, c := range []struct {
		name     string
		shortest int
		nights   int
		sold     bool
	}{
		{"raised to three, two nights stop selling", 3, 2, false},
		{"lowered to one, a single night starts selling", 1, 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			o, tx := ops(t)
			ctx := context.Background()

			in, err := o.Settings(ctx)
			if err != nil {
				t.Fatalf("loading settings: %v", err)
			}
			if in.DefaultMinStay != 2 {
				t.Fatalf("the shortest stay starts at %d, want the seeded 2", in.DefaultMinStay)
			}
			in.DefaultMinStay, in.MaxAdvanceMonths = c.shortest, 12
			if err := o.SaveSettings(ctx, in); err != nil {
				t.Fatalf("saving the shortest stay: %v", err)
			}

			got, err := availability.Search(ctx, db.New(tx), availability.Request{
				Checkin: arrival, Checkout: civil.AddDays(arrival, c.nights), Guests: 2,
			})
			if err != nil {
				t.Fatalf("searching: %v", err)
			}
			if sold := len(got.Rooms) > 0; sold != c.sold {
				t.Errorf("shortest stay saved as %d: %d rooms on sale for %d night(s), want on sale = %v",
					c.shortest, len(got.Rooms), c.nights, c.sold)
			}
		})
	}
}
