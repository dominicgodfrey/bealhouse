package booking

import (
	"testing"
	"time"

	"bealhouse/internal/civil"
)

// The departure note's 7am, checked every quarter hour of 2027 and 2028 with
// the server's zone set elsewhere: due from seven at the inn until midnight
// there, through both DST changes, and never in the small hours.
func TestCheckoutNoteIsDueFromSevenAtTheInnAllYearFromAnyServer(t *testing.T) {
	saved := time.Local
	t.Cleanup(func() { time.Local = saved })

	for _, zone := range []string{"UTC", "America/Los_Angeles", "Asia/Tokyo"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		time.Local = loc

		start := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
		end := time.Date(2029, time.January, 1, 6, 0, 0, 0, time.UTC)
		for at := start; at.Before(end); at = at.Add(15 * time.Minute) {
			wall := at.In(civil.Location())
			if got, want := CheckoutDue(at), wall.Hour() >= CheckoutHour; got != want {
				t.Fatalf("%s (server in %s, %s at the inn): due = %v", at, zone, wall.Format("15:04"), got)
			}
		}
	}
}
