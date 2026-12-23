package console_test

import (
	"context"
	"slices"
	"testing"

	"bealhouse/internal/civil"
	"bealhouse/internal/console"
)

// The Bookings tab opens with no filter, and the question it answers is "what
// is coming up". Every abandoned checkout is a row too and none is deleted, so
// once 200 records had an arrival in the past the list was the 200 oldest and
// no upcoming stay was on it, with nothing saying it was cut (CONSOLE-3).
func TestTheBookingsListShowsWhatIsComingHoweverLongTheHistory(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()

	coming := manual(t, firstRoomSlug(t, tx), 0, 3)
	made, err := o.CreateBooking(ctx, coming)
	if err != nil {
		t.Fatalf("taking a booking: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bookings (code, guest_id, status, checkin, checkout, guests,
		  room_subtotal_cents, tax_cents, tax_rate_snapshot, total_cents,
		  deposit_cents, balance_due_cents)
		SELECT 'BH-OLD' || n, guest_id, CASE WHEN n % 2 = 0 THEN 'confirmed' ELSE 'expired' END,
		  current_date - 10 - n, current_date - 8 - n, guests,
		  room_subtotal_cents, tax_cents, tax_rate_snapshot, total_cents,
		  deposit_cents, balance_due_cents
		FROM bookings, generate_series(1, 200) n WHERE code = $1`, made.Code); err != nil {
		t.Fatalf("writing a history: %v", err)
	}

	for name, filter := range map[string]console.BookingFilter{
		"the tab as it opens":                         {},
		"a search as common as a first name or gmail": {Query: coming.Email},
	} {
		list, err := o.Bookings(ctx, filter)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		found := false
		for _, s := range list {
			found = found || s.Code == made.Code
		}
		if !found {
			t.Errorf("%s: %d stays listed, %s to %s, and the one coming up (%s) is not among them",
				name, len(list), list[0].Checkin, list[len(list)-1].Checkin, date(0))
		}
	}
}

// Where the list is cut, it is cut at the oldest stay, and asking for more
// reaches that one too. A guest leaving today is still in the house, so they
// come before everything that is over.
func TestTheBookingsListIsComingThenOverAndReachesTheOldest(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()

	in := manual(t, firstRoomSlug(t, tx), 0, 3)
	in.Email = "order.of.the.list@example.com"
	made, err := o.CreateBooking(ctx, in)
	if err != nil {
		t.Fatalf("taking a booking: %v", err)
	}
	for _, s := range []struct {
		code     string
		in, over int
	}{
		{"BH-LEAVES", -2, 0}, {"BH-HERE", -1, 1}, {"BH-ARRIVE", 0, 2},
		{"BH-LATELY", -4, -1}, {"BH-AGES", -900, -898}, {"BH-BEFORE", -30, -28},
	} {
		today := civil.Today()
		if _, err := tx.Exec(ctx, `
			INSERT INTO bookings (code, guest_id, status, checkin, checkout, guests,
			  room_subtotal_cents, tax_cents, tax_rate_snapshot, total_cents,
			  deposit_cents, balance_due_cents)
			SELECT $2, guest_id, 'confirmed', $3, $4, guests,
			  room_subtotal_cents, tax_cents, tax_rate_snapshot, total_cents,
			  deposit_cents, balance_due_cents
			FROM bookings WHERE code = $1`,
			made.Code, s.code, civil.AddDays(today, s.in), civil.AddDays(today, s.over)); err != nil {
			t.Fatalf("writing %s: %v", s.code, err)
		}
	}
	want := []string{"BH-LEAVES", "BH-HERE", "BH-ARRIVE", made.Code, "BH-LATELY", "BH-BEFORE", "BH-AGES"}

	for _, limit := range []int{0, 4, 600} {
		list, err := o.Bookings(ctx, console.BookingFilter{Query: in.Email, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range list {
			got = append(got, s.Code)
		}
		expect := want
		if limit > 0 && limit < len(want) {
			expect = want[:limit]
		}
		if !slices.Equal(got, expect) {
			t.Errorf("limit %d listed %v, want %v", limit, got, expect)
		}
	}

	// However many there are, asking for more brings more.
	if _, err := tx.Exec(ctx, `
		INSERT INTO bookings (code, guest_id, status, checkin, checkout, guests,
		  room_subtotal_cents, tax_cents, tax_rate_snapshot, total_cents,
		  deposit_cents, balance_due_cents)
		SELECT 'BH-P' || n, guest_id, 'expired', checkin - 1000, checkout - 1000, guests,
		  room_subtotal_cents, tax_cents, tax_rate_snapshot, total_cents,
		  deposit_cents, balance_due_cents
		FROM bookings, generate_series(1, 593) n WHERE code = $1`, made.Code); err != nil {
		t.Fatalf("writing a history: %v", err)
	}
	list, err := o.Bookings(ctx, console.BookingFilter{Query: in.Email, Limit: 600})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 600 {
		t.Errorf("asked for 600 stays and got %d", len(list))
	}
}
