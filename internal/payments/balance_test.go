package payments

import (
	"context"
	"testing"
	"time"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
)

// The balance comes off the card at noon at the inn on its charge date, not at
// midnight: before noon the scan must still be looking at yesterday.
func TestChargeDayTurnsOverAtNoonEastern(t *testing.T) {
	ny := civil.Location()
	cases := []struct {
		now  time.Time
		want time.Time
	}{
		{time.Date(2027, 1, 10, 11, 59, 0, 0, ny), civil.Date(2027, 1, 9)},
		{time.Date(2027, 1, 10, 12, 0, 0, 0, ny), civil.Date(2027, 1, 10)},
		{time.Date(2027, 1, 10, 0, 5, 0, 0, ny), civil.Date(2027, 1, 9)},
		// 16:30 UTC is 12:30 in New York in summer (EDT), whatever zone the server runs in.
		{time.Date(2027, 7, 10, 16, 30, 0, 0, time.UTC), civil.Date(2027, 7, 10)},
		// 16:30 UTC is 11:30 in New York in winter (EST).
		{time.Date(2027, 1, 10, 16, 30, 0, 0, time.UTC), civil.Date(2027, 1, 9)},
	}
	for _, c := range cases {
		if got := ChargeDay(c.now); !got.Equal(c.want) {
			t.Errorf("ChargeDay(%s) = %s, want %s", c.now, got.Format(time.DateOnly), c.want.Format(time.DateOnly))
		}
	}
}

// shortNotice books an arrival inside the T-7 window, which decision #7 charges
// in full at booking and gives no balance_charge_at at all.
func shortNotice(t *testing.T, ctx context.Context, b booking.Beginner) booking.Booking {
	t.Helper()

	made, err := booking.Create(ctx, b, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          day(2),
		Checkout:         day(4),
		Guests:           2,
		Guest:            booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		AcceptedPolicies: true,
	})
	if err != nil {
		t.Fatalf("holding a short-notice room: %v", err)
	}
	return made
}
