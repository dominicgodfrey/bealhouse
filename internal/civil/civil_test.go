package civil

import (
	"testing"
	"time"
)

// A month on from the end of a long month is the end of the shorter one, not a
// few days into the month after it (audit BOOK-4). The booking-ahead limit is
// "six months ahead", and on August 31 that means February 28.
func TestAddMonthsClampsToTheEndOfAShorterMonth(t *testing.T) {
	cases := []struct {
		from   string
		months int
		want   string
	}{
		{"2026-08-31", 6, "2027-02-28"},
		{"2027-08-31", 6, "2028-02-29"},
		{"2026-12-31", 6, "2027-06-30"},
		{"2026-10-31", 6, "2027-04-30"},
		{"2026-01-31", 1, "2026-02-28"},
		{"2026-06-15", 6, "2026-12-15"},
		{"2026-12-15", 1, "2027-01-15"},
		{"2028-02-29", 12, "2029-02-28"},
		{"2026-03-31", -1, "2026-02-28"},
		{"2026-08-31", 24, "2028-08-31"},
	}
	for _, c := range cases {
		from := parse(t, c.from)
		if got := AddMonths(from, c.months).Format(time.DateOnly); got != c.want {
			t.Errorf("AddMonths(%s, %d) = %s, want %s", c.from, c.months, got, c.want)
		}
	}
}

func parse(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatalf("bad date %q: %v", s, err)
	}
	return d
}
