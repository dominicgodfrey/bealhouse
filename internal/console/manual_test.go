package console_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
)

// manual is a phone booking for the first room, filled in so that each test
// changes only the thing it is about.
func manual(t *testing.T, slug string, checkin, checkout int) console.ManualBooking {
	t.Helper()
	name, email, phone := guest(t)
	return console.ManualBooking{
		RoomSlug: slug,
		Checkin:  date(checkin),
		Checkout: date(checkout),
		Guests:   1,
		Name:     name,
		Email:    email,
		Phone:    phone,
	}
}

// refusal asserts a BadRequest — a 400 the form shows — whose sentence names
// the problem, and returns it.
func refusal(t *testing.T, err error, mentions string) string {
	t.Helper()
	var bad console.BadRequest
	if !errors.As(err, &bad) {
		t.Fatalf("got %v, want a BadRequest the owner can read (a 500 says only that something went wrong)", err)
	}
	if !strings.Contains(bad.Reason, mentions) {
		t.Errorf("the owner was told %q, which does not mention %q", bad.Reason, mentions)
	}
	return bad.Reason
}

// A date mistake in "Take a booking" is a sentence, not a 500 (audit BOOK-1,
// UX-4). The form checks the same things first; this is what a stale tab or a
// hand-typed date still gets.
func TestAManualBookingWithImpossibleDatesSaysWhy(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	slug := firstRoomSlug(t, tx)

	backwards := manual(t, slug, 5, 3)
	_, err := o.CreateBooking(ctx, backwards)
	refusal(t, err, "check-out")

	sameDay := manual(t, slug, 5, 5)
	_, err = o.CreateBooking(ctx, sameDay)
	refusal(t, err, "check-out")

	past := manual(t, slug, 0, 2)
	past.Checkin, past.Checkout = "2020-01-01", "2020-01-03"
	_, err = o.CreateBooking(ctx, past)
	refusal(t, err, "past")

	crowd := manual(t, slug, 5, 7)
	crowd.Guests = 1 << 31
	_, err = o.CreateBooking(ctx, crowd)
	refusal(t, err, "guests")

	tooLong := manual(t, slug, 0, 400)
	_, err = o.CreateBooking(ctx, tooLong)
	refusal(t, err, "nights")
}

// The website tells a guest wanting more than max_stay_nights to ring the inn,
// so the owner has to be able to write that stay down (audit BOOK-2).
func TestAManualBookingCanBeLongerThanTheWebsiteSells(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()

	var maxStay int
	if err := tx.QueryRow(ctx, "SELECT max_stay_nights FROM settings").Scan(&maxStay); err != nil {
		t.Fatalf("reading max_stay_nights: %v", err)
	}

	made, err := o.CreateBooking(ctx, manual(t, firstRoomSlug(t, tx), 0, maxStay+4))
	if err != nil {
		t.Fatalf("a %d-night phone booking was refused: %v", maxStay+4, err)
	}
	if made.Nights != maxStay+4 {
		t.Errorf("nights = %d, want %d", made.Nights, maxStay+4)
	}
}

// "Not free" is for a room something is in. A night with no rate, or more
// guests than the room sleeps, is a different problem with a different fix, and
// the owner looking at an empty grid needs to be told which (audit BOOK-7).
func TestAManualBookingNamesWhyTheRoomCannotBeHad(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	q := db.New(tx)

	rooms, err := q.ListRooms(ctx)
	if err != nil || len(rooms) == 0 {
		t.Fatalf("listing rooms: %v", err)
	}
	room := rooms[0]

	full, err := q.GetRoomBySlug(ctx, room.Slug)
	if err != nil {
		t.Fatalf("loading the room: %v", err)
	}
	crowd := manual(t, room.Slug, 20, 22)
	crowd.Guests = int(full.MaxOccupancy) + 1
	_, err = o.CreateBooking(ctx, crowd)
	refusal(t, err, "sleeps")

	// A night the rate calendar does not price — a gap between seasons.
	if _, err := tx.Exec(ctx, "DELETE FROM rate_calendar WHERE room_id = $1 AND date = $2",
		room.ID, day(31)); err != nil {
		t.Fatalf("removing a night's rate: %v", err)
	}
	reason := refusal(t, mustFail(o.CreateBooking(ctx, manual(t, room.Slug, 30, 33))), "no rate")
	if !strings.Contains(reason, day(31).Format("Jan 2, 2006")) {
		t.Errorf("the owner was told %q, which does not name the unpriced night", reason)
	}

	// Somebody actually in the room is still "booked", and says who.
	if _, err := o.CreateBooking(ctx, manual(t, room.Slug, 40, 42)); err != nil {
		t.Fatalf("the first booking should succeed: %v", err)
	}
	refusal(t, mustFail(o.CreateBooking(ctx, manual(t, room.Slug, 41, 43))), "is booked by")
}

func mustFail[T any](_ T, err error) error { return err }
