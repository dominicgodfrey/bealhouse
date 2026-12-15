// Package availability answers the only question the booking engine really
// asks: which rooms can this guest actually book for these dates, and what will
// they cost all-in.
package availability

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/media"
	"bealhouse/internal/pricing"
)

var (
	ErrCheckoutNotAfterCheckin = errors.New("availability: check-out must be after check-in")
	ErrCheckinInPast           = errors.New("availability: check-in is in the past")
	ErrGuestsOutOfRange        = errors.New("availability: the number of guests is out of range")

	// ErrStayTooLong means the stay is longer than the engine sells
	// (decision #27). Unlike the other three this one has somewhere to send the
	// guest — a month-plus stay is a conversation with the owner — so the API
	// says so rather than just refusing.
	ErrStayTooLong = errors.New("availability: that stay is longer than can be booked online")

	// ErrTooFarAhead means the arrival is past settings.max_advance_months.
	ErrTooFarAhead = errors.New("availability: that arrival is further ahead than can be booked online")
)

// MaxGuests bounds a party, well above any room's own limit (the largest
// sleeps a handful). It is not a capacity rule — rooms.max_occupancy is that —
// but a sanity bound on a number that crosses into an int4 column: without it a
// guest count past 2^31 wrapped negative on the way into SQL, offered every
// room, and then failed a CHECK constraint as a 500 (audit BOOK-5).
const MaxGuests = 20

// OwnerMaxStayNights is how long a stay the owner can take by hand (audit
// BOOK-2, decision #27 as revised). settings.max_stay_nights is the website's
// limit, and its refusal tells the guest to ring the inn for anything longer;
// the console has to be able to take that booking. A year is not a rule about
// stays so much as a backstop against a typo in the check-out year.
const OwnerMaxStayNights = 365

// Request is a search as the guest expressed it.
type Request struct {
	Checkin  time.Time
	Checkout time.Time
	Guests   int

	// Owner is the console taking a booking by hand: any length of stay from one
	// night up to OwnerMaxStayNights, and no limit on how far ahead. Never set
	// from a public request.
	Owner bool
}

type Bed struct {
	Type     string `json:"type"`
	Count    int    `json:"count"`
	Location string `json:"location,omitempty"`
}

type Photo struct {
	URL string `json:"url"`
	Alt string `json:"alt"`

	// The other sizes the same photograph is stored at, derived from URL by a
	// pure rule (media.Sources) rather than by listing a directory or carrying
	// a column. Empty for a photograph stored before the ladder existed, which
	// renders the plain URL and is exactly right.
	media.Ladder
}

// PlaceholderPhoto is the bundled stand-in for a room with no uploaded photos.
//
// Deliberately a fallback rather than seeded rows: a placeholder that lives in
// the database is one the owner has to find and delete later, and one that can
// reach the live site by being forgotten. This one disappears the moment a real
// photo exists.
func PlaceholderPhoto(slug string) string {
	return "/placeholders/" + slug + ".svg"
}

// Room is one sellable result, priced.
type Room struct {
	ID           int64    `json:"id"`
	Slug         string   `json:"slug"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	View         string   `json:"view,omitempty"`
	MaxOccupancy int      `json:"maxOccupancy"`
	Amenities    []string `json:"amenities"`
	Beds         []Bed    `json:"beds"`
	Photos       []Photo  `json:"photos"`

	// PlaceholderPhotoURL is what to render while Photos is empty, so a room
	// page has the right shape before the owner has uploaded anything.
	PlaceholderPhotoURL string `json:"placeholderPhotoUrl"`

	// NightlyCents is the per-night breakdown, in order, so the UI can show
	// what a stay is actually made of rather than one opaque total.
	NightlyCents []int64 `json:"nightlyCents"`

	Quote pricing.Quote `json:"quote"`
}

// Result is a whole search.
type Result struct {
	Checkin  string `json:"checkin"`
	Checkout string `json:"checkout"`
	Nights   int    `json:"nights"`
	Guests   int    `json:"guests"`
	Rooms    []Room `json:"rooms"`

	// Shown alongside results because every room requires stairs and a guest
	// with mobility needs should learn that here, not on arrival.
	AccessibilityNotice string `json:"accessibilityNotice"`
}

// Search returns the sellable rooms for a request, priced.
//
// Validation happens here and is repeated on the booking endpoint: a date
// picker that greys out impossible selections is a convenience, not a security
// boundary.
func Search(ctx context.Context, q *db.Queries, req Request) (Result, error) {
	// Settings first: the longest sellable stay is owner-configurable, so the
	// date checks cannot be answered without them.
	settings, err := q.GetSettings(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("availability: loading settings: %w", err)
	}

	maxStay := int(settings.MaxStayNights)
	if req.Owner {
		maxStay = OwnerMaxStayNights
	}
	if err := validate(req, maxStay); err != nil {
		return Result{}, err
	}
	if !req.Owner && req.Checkin.After(LastArrival(civil.Today(), int(settings.MaxAdvanceMonths))) {
		return Result{}, ErrTooFarAhead
	}

	rows, err := q.SearchAvailability(ctx, db.SearchAvailabilityParams{
		Checkin:  pgtype.Date{Time: req.Checkin, Valid: true},
		Checkout: pgtype.Date{Time: req.Checkout, Valid: true},
		Guests:   int32(req.Guests),

		IgnoreMinStay: req.Owner,
	})
	if err != nil {
		return Result{}, fmt.Errorf("availability: searching: %w", err)
	}

	ids := roomIDs(rows)

	beds, err := bedsByRoom(ctx, q, ids)
	if err != nil {
		return Result{}, err
	}
	photos, err := photosByRoom(ctx, q, ids)
	if err != nil {
		return Result{}, err
	}

	result := Result{
		Checkin:             req.Checkin.Format(time.DateOnly),
		Checkout:            req.Checkout.Format(time.DateOnly),
		Nights:              civil.Nights(req.Checkin, req.Checkout),
		Guests:              req.Guests,
		Rooms:               make([]Room, 0, len(rows)),
		AccessibilityNotice: settings.AccessibilityNotice,
	}

	for _, row := range rows {
		nightly := make([]int64, len(row.NightlyPrices))
		for i, cents := range row.NightlyPrices {
			nightly[i] = int64(cents)
		}

		result.Rooms = append(result.Rooms, Room{
			ID:                  row.ID,
			Slug:                row.Slug,
			Name:                row.Name,
			Description:         row.Description,
			View:                derefString(row.View),
			MaxOccupancy:        int(row.MaxOccupancy),
			Amenities:           row.Amenities,
			Beds:                beds[row.ID],
			Photos:              photos[row.ID],
			PlaceholderPhotoURL: PlaceholderPhoto(row.Slug),
			NightlyCents:        nightly,
			Quote: pricing.Compute(pricing.Input{
				NightlyCents: nightly,
				TaxRate:      pricing.Rate(settings.TaxRateScaled),
			}),
		})
	}

	return result, nil
}

// LastArrival is the latest check-in a guest can book online: `months` from
// today at the inn (settings.max_advance_months).
func LastArrival(today time.Time, months int) time.Time {
	return civil.AddMonths(today, months)
}

func validate(req Request, maxStayNights int) error {
	if !req.Checkout.After(req.Checkin) {
		return ErrCheckoutNotAfterCheckin
	}
	if req.Checkin.Before(civil.Today()) {
		return ErrCheckinInPast
	}
	if req.Guests < 1 || req.Guests > MaxGuests {
		return ErrGuestsOutOfRange
	}
	// Checked here rather than only in the picker, for the same reason the
	// minimum stay is: a client-side calendar is a convenience, not a security
	// boundary, and booking.Create re-runs this very function.
	if maxStayNights > 0 && civil.Nights(req.Checkin, req.Checkout) > maxStayNights {
		return ErrStayTooLong
	}
	return nil
}

func roomIDs(rows []db.SearchAvailabilityRow) []int64 {
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func photosByRoom(ctx context.Context, q *db.Queries, ids []int64) (map[int64][]Photo, error) {
	byRoom := make(map[int64][]Photo, len(ids))
	// Seeded empty so a room with nothing uploaded yet serialises as [] rather
	// than null. Until the owner adds photos that is every room, and an API
	// that answers null for "none" makes every caller defend against it.
	for _, id := range ids {
		byRoom[id] = []Photo{}
	}
	if len(ids) == 0 {
		return byRoom, nil
	}

	photos, err := q.ListPhotosForRooms(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("availability: loading photos: %w", err)
	}
	for _, p := range photos {
		// p.Path is already the served URL — media.Save returns "/media/<name>"
		// and the console stores exactly that. This used to prepend the prefix
		// a second time, which made every photograph on the search results and
		// the room page a broken image; it went unnoticed because no
		// photographs have been uploaded yet. The rooms index has always used
		// the column as it stands, which is what it is for.
		byRoom[p.RoomID] = append(byRoom[p.RoomID], Photo{
			URL:    p.Path,
			Alt:    p.AltText,
			Ladder: media.Sources(p.Path),
		})
	}
	return byRoom, nil
}

func bedsByRoom(ctx context.Context, q *db.Queries, ids []int64) (map[int64][]Bed, error) {
	byRoom := make(map[int64][]Bed, len(ids))
	for _, id := range ids {
		byRoom[id] = []Bed{}
	}
	if len(ids) == 0 {
		return byRoom, nil
	}

	beds, err := q.ListBedsForRooms(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("availability: loading beds: %w", err)
	}
	for _, b := range beds {
		byRoom[b.RoomID] = append(byRoom[b.RoomID], Bed{
			Type:     b.BedType,
			Count:    int(b.Count),
			Location: b.Location,
		})
	}
	return byRoom, nil
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
