package booking

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/civil"
	"bealhouse/internal/email"
)

// conn is the test's own transaction, for the two things the generated queries
// deliberately do not offer: confirming a booking by hand, and reading a queued
// job's payload back out.
func conn(t *testing.T, b Beginner) pgx.Tx {
	t.Helper()
	tx, ok := b.(pgx.Tx)
	if !ok {
		t.Fatalf("setup did not hand back a transaction, got %T", b)
	}
	return tx
}

// A confirmed stay leaving on the day under test.
//
// Everything here rolls back — remindOne's transaction becomes a savepoint
// inside the test's, the same way Create's does — so these bookings never reach
// another package's stretch of calendar even though they use this one's.
func leaving(t *testing.T, ctx context.Context, b Beginner) Booking {
	t.Helper()

	made := create(t, ctx, b, request())

	// The scan only looks at confirmed stays, and confirming one properly means
	// a payment, a webhook and a gateway. None of that is what is under test.
	if _, err := conn(t, b).Exec(ctx,
		"UPDATE bookings SET status = 'confirmed' WHERE code = $1", made.Code); err != nil {
		t.Fatalf("confirming the booking: %v", err)
	}
	return made
}

// queuedCheckoutEmails counts the departure messages for one booking.
//
// By kind, template and code rather than by counting the table: `go test ./...`
// runs the packages in parallel against one database and other people's jobs
// rows are committed in it.
func queuedCheckoutEmails(t *testing.T, ctx context.Context, b Beginner, code string) int {
	t.Helper()

	var n int
	err := conn(t, b).QueryRow(ctx, `
		SELECT count(*) FROM jobs
		WHERE kind = $1
		  AND payload->>'template' = $2
		  AND payload->'data'->>'Code' = $3`,
		email.JobKind, email.CheckoutReminder, code).Scan(&n)
	if err != nil {
		t.Fatalf("counting queued checkout emails: %v", err)
	}
	return n
}

func TestCheckoutEmailReachesGuestsLeavingToday(t *testing.T) {
	ctx, q, b := setup(t)
	made := leaving(t, ctx, b)

	sent, err := SendCheckoutEmails(ctx, q, b, day(202))
	if err != nil {
		t.Fatalf("sending the checkout emails: %v", err)
	}
	if sent != 1 {
		t.Fatalf("%d messages sent, want 1", sent)
	}
	if got := queuedCheckoutEmails(t, ctx, b, made.Code); got != 1 {
		t.Fatalf("%d messages queued for %s, want 1", got, made.Code)
	}

	// The payload the owner's copy will be written against. The checkout hour
	// comes from settings rather than from the words, so the sentence about it
	// stays true when the owner changes the setting.
	var payload struct {
		CheckoutTime string
		GuestName    string
		Rooms        []string
		Nights       string
	}
	err = conn(t, b).QueryRow(ctx, `
		SELECT payload->'data' FROM jobs
		WHERE kind = $1 AND payload->'data'->>'Code' = $2`,
		email.JobKind, made.Code).Scan(&payload)
	if err != nil {
		t.Fatalf("reading the queued payload: %v", err)
	}

	if payload.CheckoutTime != "11am" {
		t.Errorf("checkout time %q, want the seeded 11:00", payload.CheckoutTime)
	}
	if payload.GuestName != "Ada Lovelace" {
		t.Errorf("guest %q, want the one who booked", payload.GuestName)
	}
	if len(payload.Rooms) != 1 || payload.Rooms[0] == "" {
		t.Errorf("rooms %v, want the room they stayed in", payload.Rooms)
	}
	if payload.Nights != "2" {
		t.Errorf("nights %q, want 2", payload.Nights)
	}
}

// The scan runs every fifteen minutes all day. Without the marker written in
// the same transaction as the message, a guest hears from the inn ninety-six
// times on the morning they leave.
func TestCheckoutEmailIsSentOnceOnly(t *testing.T) {
	ctx, q, b := setup(t)
	made := leaving(t, ctx, b)

	if _, err := SendCheckoutEmails(ctx, q, b, day(202)); err != nil {
		t.Fatalf("first pass: %v", err)
	}

	sent, err := SendCheckoutEmails(ctx, q, b, day(202))
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if sent != 0 {
		t.Errorf("%d messages sent on the second pass, want 0", sent)
	}
	if got := queuedCheckoutEmails(t, ctx, b, made.Code); got != 1 {
		t.Errorf("%d messages queued for %s after two passes, want 1", got, made.Code)
	}
}

// The day itself, and no other. The balance charge deliberately catches up
// when the server was off, because a late charge still does its job; this
// message says the guest is leaving today, and one that arrives after they got
// home is a thing the inn told them that was not true.
func TestCheckoutEmailIsOnlySentOnTheDayItself(t *testing.T) {
	for _, c := range []struct {
		name   string
		offset int
	}{
		{"the day before", 201},
		{"the day after", 203},
		{"a week late", 209},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, q, b := setup(t)
			made := leaving(t, ctx, b)

			sent, err := SendCheckoutEmails(ctx, q, b, day(c.offset))
			if err != nil {
				t.Fatalf("sending: %v", err)
			}
			if sent != 0 {
				t.Errorf("%d messages sent, want 0", sent)
			}
			if got := queuedCheckoutEmails(t, ctx, b, made.Code); got != 0 {
				t.Errorf("%d messages queued for %s, want 0", got, made.Code)
			}
		})
	}
}

// A hold that was never paid for is not a stay, and nobody is leaving it.
func TestCheckoutEmailSkipsStaysThatWereNeverConfirmed(t *testing.T) {
	ctx, q, b := setup(t)
	made := create(t, ctx, b, request())

	sent, err := SendCheckoutEmails(ctx, q, b, day(202))
	if err != nil {
		t.Fatalf("sending: %v", err)
	}
	if sent != 0 {
		t.Errorf("%d messages sent for a pending booking, want 0", sent)
	}
	if got := queuedCheckoutEmails(t, ctx, b, made.Code); got != 0 {
		t.Errorf("%d messages queued for a pending booking, want 0", got)
	}
}

// The note goes out in the morning at the inn, not at midnight when the day
// first matches, whatever zone the server's clock is in.
func TestCheckoutEmailWaitsForTheMorning(t *testing.T) {
	ny := civil.Location()
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{time.Date(2027, time.March, 3, 0, 5, 0, 0, ny), false},
		{time.Date(2027, time.March, 3, 6, 59, 0, 0, ny), false},
		{time.Date(2027, time.March, 3, 7, 0, 0, 0, ny), true},
		{time.Date(2027, time.March, 3, 10, 0, 0, 0, ny), true},
		// 05:00 UTC is midnight in New York: too early, though the server's
		// own clock says it is morning.
		{time.Date(2027, time.March, 3, 5, 0, 0, 0, time.UTC), false},
	} {
		if got := CheckoutDue(c.at); got != c.want {
			t.Errorf("CheckoutDue(%v) = %v, want %v", c.at, got, c.want)
		}
	}
}

// The departure note is true for the day it names and no longer. Queued with
// the end of that day at the inn, so a backlog that clears tomorrow drops it
// rather than telling somebody at home they are leaving today.
func TestCheckoutEmailExpiresWithItsDay(t *testing.T) {
	ctx, q, b := setup(t)
	made := leaving(t, ctx, b)

	if _, err := SendCheckoutEmails(ctx, q, b, day(202)); err != nil {
		t.Fatalf("sending the checkout emails: %v", err)
	}

	var notAfter time.Time
	if err := conn(t, b).QueryRow(ctx, `
		SELECT (payload->>'not_after')::timestamptz FROM jobs
		WHERE kind = $1 AND payload->'data'->>'Code' = $2`,
		email.JobKind, made.Code).Scan(&notAfter); err != nil {
		t.Fatalf("reading the expiry: %v", err)
	}

	out := day(203)
	want := time.Date(out.Year(), out.Month(), out.Day(), 0, 0, 0, 0, civil.Location())
	if !notAfter.Equal(want) {
		t.Errorf("expires %s, want midnight at the inn after the checkout day (%s)", notAfter, want)
	}
}

// queuedCheckoutOutstanding reads the figure a departure email was queued with.
func queuedCheckoutOutstanding(t *testing.T, ctx context.Context, b Beginner, code string) string {
	t.Helper()

	var owed *string
	if err := conn(t, b).QueryRow(ctx, `
		SELECT payload->'data'->>'Outstanding' FROM jobs
		WHERE kind = $1 AND payload->'data'->>'Code' = $2`,
		email.JobKind, code).Scan(&owed); err != nil {
		t.Fatalf("reading the queued balance: %v", err)
	}
	if owed == nil {
		return ""
	}
	return *owed
}

// A guest who still owes money on the morning they leave — a refused balance
// nobody settled, a phone booking never paid — is told the figure and asked to
// settle it, not told there is nothing to do on the way out.
func TestCheckoutEmailNamesABalanceStillOwed(t *testing.T) {
	ctx, q, b := setup(t)
	made := leaving(t, ctx, b)

	var total, paid int64
	if err := conn(t, b).QueryRow(ctx, `
		UPDATE bookings SET amount_paid_cents = total_cents / 2 WHERE code = $1
		RETURNING total_cents, amount_paid_cents`, made.Code).Scan(&total, &paid); err != nil {
		t.Fatalf("leaving half the stay unpaid: %v", err)
	}

	if _, err := SendCheckoutEmails(ctx, q, b, day(202)); err != nil {
		t.Fatalf("sending the checkout emails: %v", err)
	}
	if got, want := queuedCheckoutOutstanding(t, ctx, b, made.Code), email.Money(total-paid); got != want {
		t.Errorf("queued with outstanding %q, want %q", got, want)
	}
}

// Paid in full, the message carries no money and keeps its usual words.
func TestCheckoutEmailForAStayPaidInFullNamesNoBalance(t *testing.T) {
	ctx, q, b := setup(t)
	made := leaving(t, ctx, b)

	if _, err := conn(t, b).Exec(ctx,
		"UPDATE bookings SET amount_paid_cents = total_cents WHERE code = $1", made.Code); err != nil {
		t.Fatalf("paying the stay in full: %v", err)
	}

	if _, err := SendCheckoutEmails(ctx, q, b, day(202)); err != nil {
		t.Fatalf("sending the checkout emails: %v", err)
	}
	if got := queuedCheckoutOutstanding(t, ctx, b, made.Code); got != "" {
		t.Errorf("a stay paid in full was queued with outstanding %q", got)
	}
}
