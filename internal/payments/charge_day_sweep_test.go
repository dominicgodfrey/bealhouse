package payments

import (
	"testing"
	"time"

	"bealhouse/internal/civil"
)

// Every quarter hour of 2027 and 2028 — both DST changes each year, New Year,
// February 29 — with the server's own zone set to each of the places one might
// be left in: the balance date turns over at noon by the clock on the inn's
// wall and nowhere else, so a stay's T-7 noon is a moment that happens exactly
// once.
func TestChargeDayTurnsOverAtNoonInNewHampshireAllYearFromAnyServer(t *testing.T) {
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
		prev := ChargeDay(start)
		turns := 0
		for at := start.Add(15 * time.Minute); at.Before(end); at = at.Add(15 * time.Minute) {
			got := ChargeDay(at)
			wall := at.In(civil.Location())
			if !got.Equal(prev) {
				turns++
				// Only at noon on the wall, and only ever onto that wall's date.
				if wall.Hour() != 12 || wall.Minute() != 0 {
					t.Fatalf("%s (server in %s): turned over at %s at the inn", at, zone, wall.Format("15:04"))
				}
				if want := civil.Date(wall.Year(), wall.Month(), wall.Day()); !got.Equal(want) {
					t.Fatalf("%s: turned over onto %s, want %s", at, got.Format(time.DateOnly), want.Format(time.DateOnly))
				}
				if !got.Equal(civil.AddDays(prev, 1)) {
					t.Fatalf("%s: jumped from %s to %s", at, prev.Format(time.DateOnly), got.Format(time.DateOnly))
				}
			}
			prev = got
		}
		// One noon per day, 2027 and 2028 (a leap year): 731.
		if turns != 731 {
			t.Errorf("server in %s: %d noons in two years, want 731", zone, turns)
		}
	}
}
