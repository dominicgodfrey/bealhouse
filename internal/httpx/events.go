package httpx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
)

const (
	// eventsWindow is how far back Stripe's events are read: the three days
	// Stripe itself goes on trying to deliver one. Anything older was given up
	// on, and somebody may have settled it by hand since.
	eventsWindow = 3 * 24 * time.Hour

	// eventsTimeout bounds one reading. The runner does one job at a time, so a
	// Stripe that accepts the call and says nothing must not hold up the rest.
	eventsTimeout = 20 * time.Second

	// eventsReported is how often a reading that goes on failing is logged as an
	// error, which is what reaches Sentry; in between it is a warning. The
	// reading is every minute, and an API key that may not read events, or one
	// event that can never be recorded, would otherwise be some 1,500 errors a
	// day, and use up the allowance every other error needs.
	eventsReported = time.Hour
)

// MissedEvents asks Stripe what it has reported and records whatever the
// webhook did not bring.
//
// The webhook is how a payment is normally heard of, and it can fail in ways
// nothing here would notice: the endpoint still on the old domain, its signing
// secret not the one configured, the server down for longer than a deploy. A
// guest has then paid, their hold runs out, and the room they paid for goes
// back on sale. Stripe keeps the list, so it is asked.
//
// Safe beside the webhook, in either order and at the same moment: both hand
// the event to record, and the booking's row lock, stripe_events and the
// ledger's unique key decide who was first.
type MissedEvents struct {
	q        *db.Queries
	beginner payments.Beginner
	source   gateway.EventSource
	letters  letterhead

	// unknown is the events that name no booking here and have been logged. In
	// memory, so a restart says it again: the runner is the one that reads, one
	// job at a time.
	unknown map[string]bool

	// reported is when a failure was last logged as an error. Not locked: the
	// jobs these run in front of belong to one runner, which does one at a time.
	reported time.Time
}

// NewMissedEvents takes what the router gives the webhook, so that a stay
// confirmed this way earns the same letters.
func NewMissedEvents(q *db.Queries, beginner payments.Beginner, source gateway.EventSource,
	ownerEmail string, links *booking.Links, siteURL string) *MissedEvents {
	return &MissedEvents{
		q: q, beginner: beginner, source: source,
		letters: letterhead{ownerEmail: ownerEmail, links: links, siteURL: siteURL},
		unknown: make(map[string]bool),
	}
}

// Before runs a job with Stripe's events read first. For the two jobs that act
// on a payment not having arrived: the sweep that puts an unpaid room back on
// sale, every minute, and the T-7 charge.
//
// Before each of them rather than a job of its own, because the order is the
// point: a row in the queue comes due when it likes, and a sweep that got there
// first would sell the room. **Whatever goes wrong here is logged and the job
// runs regardless.** Stripe being down must not keep abandoned rooms off sale.
func (m *MissedEvents) Before(job func(context.Context, []byte) error) func(context.Context, []byte) error {
	return func(ctx context.Context, payload []byte) error {
		if err := m.CatchUp(ctx); err != nil {
			level := slog.LevelWarn
			if time.Since(m.reported) >= eventsReported {
				level, m.reported = slog.LevelError, time.Now()
			}
			slog.Log(ctx, level, "could not catch up with Stripe's events", "err", err)
		}
		return job(ctx, payload)
	}
}

// CatchUp reads the window and records what is new in it, oldest first. One
// event that cannot be recorded does not stop the ones after it: it is
// reported, and tried again at the next reading.
func (m *MissedEvents) CatchUp(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, eventsTimeout)
	defer cancel()

	events, err := m.source.Events(ctx, time.Now().Add(-eventsWindow))
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}

	ids := make([]string, len(events))
	for i, ev := range events {
		ids[i] = ev.ID
	}
	known, err := m.q.KnownStripeEvents(ctx, ids)
	if err != nil {
		return fmt.Errorf("looking up the events already handled: %w", err)
	}
	handled := make(map[string]bool, len(known))
	for _, id := range known {
		handled[id] = true
	}

	var failures []error
	for _, ev := range events {
		if handled[ev.ID] {
			continue
		}
		if err := m.take(ctx, ev); err != nil {
			failures = append(failures, fmt.Errorf("event %s (%s): %w", ev.ID, ev.Type, err))
		}
	}
	return errors.Join(failures...)
}

// take records one event. A panic in it is that event's failure, not the end
// of the job it runs in front of.
func (m *MissedEvents) take(ctx context.Context, ev gateway.Event) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()

	delivery, err := ev.Delivery()
	if err == nil {
		err = record(ctx, m.beginner, delivery, m.letters)
	}
	switch {
	case errors.Is(err, payments.ErrRefundNotRecorded), errors.Is(err, payments.ErrPaymentNotOurs):
		// It is about a refund or a payment that is not on the ledger, or not
		// yet: the refund job may be about to write it down, and the event
		// before this one may have failed. The next reading looks again.
		return nil

	case errors.Is(err, payments.ErrBookingNotFound):
		// Said once and looked for again, and never noted as handled: after a
		// restore the booking may be one made since the backup and about to be
		// typed in again, and its payment has to find it, at the next reading or
		// by a Resend in Stripe's dashboard.
		if !m.unknown[ev.ID] {
			m.unknown[ev.ID] = true
			logUnknownBooking(err)
		}
		return nil

	case delivery.Action == gateway.Ignored, errors.Is(err, gateway.ErrNotOurs):
		// Nothing here will ever have to act on it, and it stays in the window
		// for days. Noted as handled, so it is looked at and logged once.
		if _, err := payments.Seen(ctx, m.q, ev.ID, ev.Type); err != nil {
			return err
		}
		return nil
	}
	if err == nil {
		slog.Warn("recorded an event Stripe's webhook had not brought yet", "event", ev.ID, "type", ev.Type)
	}
	return err
}
