package availability

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/rates"
)

// DefaultCalendarMonths is the least of the calendar a picker is given when it
// does not say how much. A year covers any stay a guest is realistically
// planning while keeping the response small enough to fetch on page load. It is
// given more when stays are on sale that end after that (Spans).
const DefaultCalendarMonths = 12

// CalendarRequest is a window of the calendar, filtered the same way a search
// is. The filters matter: a picker that greys dates for the whole property
// would happily offer a party of four a date only the two-person rooms are free
// on.
//
// Without a To it runs as far as any stay on sale can end, which only the
// settings know.
type CalendarRequest struct {
	From   time.Time
	To     time.Time
	Guests int
}

// Span is an unbroken run of sellable nights in one room.
//
// MinStays holds the minimum stay in force on each night of the run, in order,
// so its length is the number of nights and Start plus that length is the last
// checkout the run allows. Encoding it this way is what lets the picker answer
// "can the guest leave on this date" without another round trip.
type Span struct {
	Start    string `json:"start"`
	MinStays []int  `json:"minStays"`
}

// RoomSpans is one room's sellable calendar.
type RoomSpans struct {
	Slug  string `json:"slug"`
	Spans []Span `json:"spans"`
}

// Calendar is what the date picker greys dates from.
//
// Per room rather than for the property as a whole, because with seven rooms
// the union of free nights is not a set of bookable stays: room A can be free
// early and room B free late with no single room covering the span between
// them. A picker built on the union would let a guest select that range and
// then find nothing for sale (decision #14).
type Calendar struct {
	From   string      `json:"from"`
	To     string      `json:"to"`
	Guests int         `json:"guests"`
	Rooms  []RoomSpans `json:"rooms"`

	// MaxStayNights is the longest stay on sale (decision #27). Sent with the
	// calendar rather than hardcoded in the client, so raising it in settings
	// changes the picker without a deploy — the same reason the minimum stay
	// travels on every night.
	MaxStayNights int `json:"maxStayNights"`

	// LastArrival is the latest check-in on sale (settings.max_advance_months),
	// so the picker greys later arrivals; Search refuses them either way.
	LastArrival string `json:"lastArrival"`
}

// Spans returns the sellable spans for a window.
//
// The window is clamped rather than rejected: a picker showing the current
// month legitimately asks for dates that have already passed, and there is
// nothing beyond the generated rate horizon to describe.
func Spans(ctx context.Context, q *db.Queries, req CalendarRequest) (Calendar, error) {
	today := civil.Today()
	guests := min(max(req.Guests, 1), MaxGuests)

	settings, err := q.GetSettings(ctx)
	if err != nil {
		return Calendar{}, fmt.Errorf("availability: loading settings: %w", err)
	}

	// The last arrival can stay the longest stay, and its checkout has to be on
	// the calendar too. A year's worth stopped short of both once guests could
	// book eleven or twelve months ahead.
	lastArrival := LastArrival(today, int(settings.MaxAdvanceMonths))
	lastCheckout := civil.AddDays(lastArrival, int(settings.MaxStayNights))
	from, to := clamp(req.From, req.To, today, lastCheckout)

	rows, err := q.ListSellableNights(ctx, db.ListSellableNightsParams{
		FromDate: pgtype.Date{Time: from, Valid: true},
		ToDate:   pgtype.Date{Time: to, Valid: true},
		Guests:   int32(guests),
	})
	if err != nil {
		return Calendar{}, fmt.Errorf("availability: listing sellable nights: %w", err)
	}

	return Calendar{
		From:          from.Format(time.DateOnly),
		To:            to.Format(time.DateOnly),
		Guests:        guests,
		Rooms:         group(rows),
		MaxStayNights: int(settings.MaxStayNights),
		LastArrival:   lastArrival.Format(time.DateOnly),
	}, nil
}

// group stitches the ordered nights into runs, breaking a run whenever the room
// changes or a night is missing — a night is missing exactly when it is
// occupied or unpriced, which is what makes a run a genuinely bookable stretch
// rather than a convenient summary.
func group(rows []db.ListSellableNightsRow) []RoomSpans {
	out := make([]RoomSpans, 0, 8)

	var (
		roomIdx = -1
		prev    time.Time
	)
	for _, row := range rows {
		night := row.Date.Time

		newRoom := roomIdx < 0 || out[roomIdx].Slug != row.Slug
		if newRoom {
			out = append(out, RoomSpans{Slug: row.Slug, Spans: []Span{}})
			roomIdx = len(out) - 1
		}

		room := &out[roomIdx]
		if newRoom || !night.Equal(civil.AddDays(prev, 1)) {
			room.Spans = append(room.Spans, Span{
				Start:    night.Format(time.DateOnly),
				MinStays: []int{},
			})
		}

		span := &room.Spans[len(room.Spans)-1]
		span.MinStays = append(span.MinStays, int(row.MinStay))
		prev = night
	}

	return out
}

// clamp holds the window inside what the calendar can honestly describe: no
// earlier than today, no later than the generated rate horizon, and never
// inverted. A window with no end reaches lastCheckout, or DefaultCalendarMonths
// if that is later.
func clamp(from, to, today, lastCheckout time.Time) (time.Time, time.Time) {
	if from.IsZero() || from.Before(today) {
		from = today
	}

	horizon := civil.AddMonths(today, rates.HorizonMonths)
	if to.IsZero() {
		to = civil.AddMonths(from, DefaultCalendarMonths)
		if to.Before(lastCheckout) {
			to = lastCheckout
		}
	}
	if to.After(horizon) {
		to = horizon
	}
	if !to.After(from) {
		to = civil.AddDays(from, 1)
	}
	return from, to
}
