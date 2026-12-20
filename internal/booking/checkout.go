package booking

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/stay"
)

// CheckoutJobKind is the durable job that sends the departure-morning email.
const CheckoutJobKind = "checkout.remind"

// CheckoutInterval is how often the scan runs.
//
// Fifteen minutes rather than an hour, because the message is meant to be in
// the inbox when the guest wakes up on the day they leave, and an hourly job
// phased by whenever the server last restarted can put it as much as an hour
// late. Fifteen minutes puts it within a quarter of an hour of CheckoutHour.
//
// The cost of the other runs a day is one indexed lookup that matches nothing,
// against a partial index over a seven-room inn.
const CheckoutInterval = 15 * time.Minute

// CheckoutHour is when on the day of departure the note goes out: 7am at the
// inn, America/New_York. Not midnight, which is when the day first matches and
// when it used to go — a phone buzzing beside a sleeping guest to say they are
// leaving in eleven hours is not a kindness.
const CheckoutHour = 7

// CheckoutDue reports whether it is late enough in the day at the inn to write
// to today's departures.
func CheckoutDue(now time.Time) bool {
	return now.In(civil.Location()).Hour() >= CheckoutHour
}

// SendCheckoutEmails writes to every guest leaving today, and reports how many
// messages went out.
//
// `on` is today at the inn — America/New_York, like every other date a guest
// sees. **The scan matches that day exactly**, where the balance charge uses a
// threshold so a missed day catches up: this message tells a guest they are
// leaving today, and one that arrives after they got home is worse than one
// that never arrives. A day the server spent entirely off is a departure note
// that does not go out.
//
// One transaction per guest: the message and the note that it was sent commit
// together, so a crash between them can neither lose it nor send it every
// quarter of an hour until midnight — and one bad row does not take everybody
// else's message down with it.
func SendCheckoutEmails(ctx context.Context, q *db.Queries, beginner Beginner, on time.Time) (int, error) {
	due, err := q.ListBookingsDueForCheckoutEmail(ctx, pgtype.Date{Time: on, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("booking: listing today's departures: %w", err)
	}
	if len(due) == 0 {
		return 0, nil
	}

	// Read once for the batch rather than once per guest. It is the same answer
	// for everybody leaving today, and the alternative is a round trip per row
	// that can fail halfway through.
	settings, err := q.GetSettings(ctx)
	if err != nil {
		return 0, fmt.Errorf("booking: loading settings for the checkout email: %w", err)
	}
	checkoutTime := email.Clock(time.Duration(settings.CheckoutTime.Microseconds) * time.Microsecond)

	var sent int
	var failures []error
	for _, d := range due {
		if err := remindOne(ctx, beginner, d, checkoutTime); err != nil {
			failures = append(failures, err)
			continue
		}
		sent++
	}
	return sent, errors.Join(failures...)
}

// remindOne queues one departure email and marks the booking written to,
// together.
func remindOne(
	ctx context.Context,
	beginner Beginner,
	d db.ListBookingsDueForCheckoutEmailRow,
	checkoutTime string,
) error {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return fmt.Errorf("booking: beginning the checkout email for %s: %w", d.Code, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)

	rooms, err := q.ListBookingRooms(ctx, d.ID)
	if err != nil {
		return fmt.Errorf("booking: loading rooms for the checkout email for %s: %w", d.Code, err)
	}
	names := make([]string, 0, len(rooms))
	for _, r := range rooms {
		names = append(names, r.Name)
	}

	// "Leaving us today" is true until the day is out at the inn, and only
	// then. A message held in the queue past that — the provider down, or no
	// key configured — is dropped rather than sent to somebody already home.
	c := d.Checkout.Time
	dayOut := time.Date(c.Year(), c.Month(), c.Day()+1, 0, 0, 0, 0, civil.Location())

	// Total less gross collected, like the console's figure: a refund (a
	// goodwill gesture, a second payment sent back) never makes a stay owed.
	var owed string
	if left := stay.Remaining(d.TotalCents, d.AmountPaidCents); left > 0 {
		owed = email.Money(left)
	}

	if err := email.Queue(ctx, q, email.Envelope{
		To:       d.GuestEmail,
		NotAfter: &dayOut,
		Template: email.CheckoutReminder,
		Data: email.CheckoutReminderData{
			Code:         d.Code,
			GuestName:    d.GuestName,
			Rooms:        names,
			Checkin:      email.Day(d.Checkin.Time),
			Checkout:     email.Day(d.Checkout.Time),
			Nights:       fmt.Sprint(civil.Nights(d.Checkin.Time, d.Checkout.Time)),
			CheckoutTime: checkoutTime,
			Outstanding:  owed,
		},
	}); err != nil {
		return err
	}

	// In the same transaction, deliberately. Marking outside it would write to
	// the same guest every fifteen minutes until the day turned over, or lose
	// the message entirely, depending on which side of a crash the write landed.
	if err := q.MarkCheckoutEmailSent(ctx, d.ID); err != nil {
		return fmt.Errorf("booking: marking the checkout email sent for %s: %w", d.Code, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("booking: committing the checkout email for %s: %w", d.Code, err)
	}
	return nil
}

// CheckoutJob adapts SendCheckoutEmails to the runner's handler signature.
//
// Today at the inn is resolved here rather than passed in, because "who is
// leaving today" is a question about the calendar in New Hampshire and the
// answer changes between runs. Runs before CheckoutHour do nothing.
func CheckoutJob(q *db.Queries, beginner Beginner) func(context.Context, []byte) error {
	return func(ctx context.Context, _ []byte) error {
		if !CheckoutDue(time.Now()) {
			return nil
		}
		sent, err := SendCheckoutEmails(ctx, q, beginner, civil.Today())
		if sent > 0 {
			slog.Info("wrote to guests leaving today", "count", sent)
		}
		return err
	}
}
