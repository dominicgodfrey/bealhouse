package console

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/availability"
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
)

// manualBookingProblem turns booking.Create's refusal of a phone booking into
// a sentence the owner can act on, or returns nil when the error is not a
// refusal at all and should stay a 500.
//
// Every one of these used to fall through to "something went wrong" (audit
// BOOK-1), and the one that was translated said "not free" for reasons that
// had nothing to do with anybody being in the room (BOOK-7). The guest-facing
// API keeps its single "not available" deliberately — enumerating causes to an
// anonymous caller only helps someone probing the calendar — but the console is
// signed in, and the owner looking at an empty grid needs to know it is the
// rates that are missing.
func (o *Ops) manualBookingProblem(ctx context.Context, in ManualBooking, checkin, checkout time.Time, err error) error {
	switch {
	case errors.Is(err, availability.ErrCheckoutNotAfterCheckin):
		return badf("check-out has to be at least the day after check-in")
	case errors.Is(err, availability.ErrCheckinInPast):
		return badf("check-in is in the past")
	case errors.Is(err, availability.ErrGuestsOutOfRange):
		return badf("a booking is for between 1 and %d guests", availability.MaxGuests)
	case errors.Is(err, availability.ErrStayTooLong):
		return badf("a booking taken here can be at most %d nights; check the check-out date", availability.OwnerMaxStayNights)
	case errors.Is(err, booking.ErrGuestNameRequired):
		return badf("the booking needs a name")
	case errors.Is(err, booking.ErrGuestEmailRequired):
		return badf("the booking needs an email address")
	case errors.Is(err, booking.ErrGuestPhoneRequired):
		return badf("the booking needs a phone number")
	case errors.Is(err, booking.ErrGuestDetailsTooLong):
		return badf("the name, email or phone number is longer than anything real; check what was typed")
	case booking.IsUnavailable(err):
		return badf("%s", o.whyUnavailable(ctx, strings.TrimSpace(in.RoomSlug), checkin, checkout, in.Guests))
	}
	return nil
}

// whyUnavailable names the first reason a room cannot be booked by hand for a
// stay: no such room, too many guests, something already in it, or nights the
// rate calendar does not price. A read after the refusal rather than part of the
// booking, so it cannot change what the booking decided; if the room was taken
// in the moment between the two, the occupancy check finds whoever took it.
func (o *Ops) whyUnavailable(ctx context.Context, slug string, checkin, checkout time.Time, guests int) string {
	const fallback = "that room is not free for those dates"

	room, err := o.q.GetRoomBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return "choose a room"
	}
	if err != nil {
		return fallback
	}

	if guests > int(room.MaxOccupancy) {
		return fmt.Sprintf("%s sleeps %d", room.Name, room.MaxOccupancy)
	}

	spans, err := o.q.ListOccupancyBetween(ctx, db.ListOccupancyBetweenParams{
		FromDate: dateOf(checkin),
		ToDate:   dateOf(checkout),
	})
	if err != nil {
		return fallback
	}
	for _, span := range spans {
		if span.RoomID == room.ID {
			return room.Name + " " + occupant(span)
		}
	}

	priced, err := o.q.ListNightlyRates(ctx, db.ListNightlyRatesParams{
		RoomID:   room.ID,
		Checkin:  dateOf(checkin),
		Checkout: dateOf(checkout),
	})
	if err != nil {
		return fallback
	}
	has := make(map[string]bool, len(priced))
	for _, night := range priced {
		has[day(night.Date)] = true
	}
	for d := checkin; d.Before(checkout); d = civil.AddDays(d, 1) {
		if !has[d.Format(time.DateOnly)] {
			return fmt.Sprintf("%s has no rate for the night of %s; add a season that covers it under Rates",
				room.Name, ownerDay(d))
		}
	}

	return fallback
}

// occupant says what is in a room, completing "Blue Room …". Shared by the
// manual booking's refusal and by blocking every room, so the owner reads the
// same words for the same thing on both screens.
func occupant(span db.ListOccupancyBetweenRow) string {
	switch span.Kind {
	case "hold":
		// The case that needs explaining: the room is not taken yet, and will
		// come back by itself if the guest does not finish paying.
		if span.ExpiresAt.Valid {
			return "has a guest paying for it right now; if they do not finish, it frees up at about " +
				inn(span.ExpiresAt.Time)
		}
		return "has a guest paying for it right now"
	case "block":
		if span.Reason != "" {
			return fmt.Sprintf("is blocked from %s (%s)", ownerDay(span.StartsOn.Time), span.Reason)
		}
		return "is blocked from " + ownerDay(span.StartsOn.Time)
	default:
		who := span.GuestName
		if who == "" {
			who = "a guest"
		}
		if span.BookingCode != "" {
			return fmt.Sprintf("is booked by %s (%s) from %s", who, span.BookingCode, ownerDay(span.StartsOn.Time))
		}
		return "is booked from " + ownerDay(span.StartsOn.Time)
	}
}

// ownerDay is a civil date the way a person reads it: "Mar 3, 2027".
func ownerDay(d time.Time) string { return d.Format("Jan 2, 2006") }

// inn is an instant as a time of day at the inn, in the house style.
func inn(t time.Time) string {
	local := t.In(civil.Location())
	return email.Clock(time.Duration(local.Hour())*time.Hour + time.Duration(local.Minute())*time.Minute)
}
