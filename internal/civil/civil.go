// Package civil handles the inn's local calendar.
//
// Check-in and check-out are civil dates, not instants. "Is it T-7 yet" and
// "what is today" resolve in America/New_York regardless of where the server
// runs or what the guest's browser thinks, because a night at the inn is a
// night at the inn.
package civil

import (
	"time"
	_ "time/tzdata" // embedded so behaviour never depends on the host's zone files
)

var inn = mustLoad("America/New_York")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic("civil: loading " + name + ": " + err.Error())
	}
	return loc
}

// Location is the inn's timezone.
func Location() *time.Location { return inn }

// Date builds a civil date. Civil dates are represented as midnight UTC so they
// survive the round trip through Postgres' date type unchanged.
func Date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// Today is the current date at the inn.
func Today() time.Time {
	now := time.Now().In(inn)
	return Date(now.Year(), now.Month(), now.Day())
}

// AddDays returns d shifted by n days.
func AddDays(d time.Time, n int) time.Time {
	return d.AddDate(0, 0, n)
}

// AddMonths returns d shifted by n calendar months, landing on the same day of
// the month or, when the target month is shorter, on its last day.
//
// Not time.AddDate, which normalises an overflow forward: August 31 plus six
// months is "February 31", which it turns into March 3. "Six months ahead" from
// the last day of August means the end of February to anybody reading the
// policies page, and the booking-ahead limit is exactly that sentence.
func AddMonths(d time.Time, n int) time.Time {
	first := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, d.Location()).AddDate(0, n, 0)
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(d.Day(), last), 0, 0, 0, 0, d.Location())
}

// Nights counts the nights in a half-open [checkin, checkout) stay.
func Nights(checkin, checkout time.Time) int {
	return int(checkout.Sub(checkin).Hours() / 24)
}
