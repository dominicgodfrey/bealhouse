package civil

import (
	"testing"
	"time"
)

// serverZones are the zones a server might be left in. time.Local is swapped
// rather than TZ set, because Go reads TZ once at start-up: this is what any
// code that leaned on the host's zone would actually see.
var serverZones = []string{"UTC", "America/Los_Angeles", "Asia/Tokyo", "America/New_York"}

func inZones(t *testing.T, fn func(t *testing.T)) {
	t.Helper()
	saved := time.Local
	t.Cleanup(func() { time.Local = saved })
	for _, name := range serverZones {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatalf("loading %s: %v", name, err)
		}
		time.Local = loc
		t.Run(name, fn)
	}
}

// Every stay from one to forty nights, arriving on every day of two years that
// take in both DST changes each, New Year, and February 29 2028: the nights are
// the calendar's, the checkout is that many days on, and the server's zone
// changes neither.
func TestNightsAndDaysAreTheCalendarsInEveryServerZone(t *testing.T) {
	inZones(t, func(t *testing.T) {
		for d := Date(2026, time.December, 25); d.Before(Date(2029, time.January, 5)); d = AddDays(d, 1) {
			for n := 1; n <= 40; n++ {
				out := AddDays(d, n)
				if got := Nights(d, out); got != n {
					t.Fatalf("%s + %d days: Nights = %d", d.Format(time.DateOnly), n, got)
				}
				// Through the text a request and Postgres carry, both ways.
				back, err := time.Parse(time.DateOnly, out.Format(time.DateOnly))
				if err != nil || !back.Equal(out) {
					t.Fatalf("%s did not survive the round trip: %v %v", out, back, err)
				}
				if out.Hour() != 0 || out.Location() != time.UTC {
					t.Fatalf("%s + %d days is not a civil date: %s", d.Format(time.DateOnly), n, out)
				}
			}
		}
	})
}

// The leap day and the year's end, as somebody booking them would say them.
func TestStaysOverTheLeapDayAndTheNewYear(t *testing.T) {
	cases := []struct {
		in, out string
		nights  int
	}{
		{"2028-02-28", "2028-03-01", 2},
		{"2028-02-29", "2028-03-01", 1},
		{"2027-02-28", "2027-03-01", 1},
		{"2027-12-31", "2028-01-01", 1},
		{"2027-12-30", "2028-01-02", 3},
		{"2027-03-13", "2027-03-15", 2}, // over the spring change
		{"2027-11-06", "2027-11-08", 2}, // over the autumn change
	}
	inZones(t, func(t *testing.T) {
		for _, c := range cases {
			if got := Nights(parse(t, c.in), parse(t, c.out)); got != c.nights {
				t.Errorf("%s to %s: %d nights, want %d", c.in, c.out, got, c.nights)
			}
		}
	})
}
