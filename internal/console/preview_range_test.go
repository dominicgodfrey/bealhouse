package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// The preview says "7 nights change, Aug 1 to Aug 7. N confirmed stays fall in
// this range", and N was every confirmed stay in the two years the calendar
// covers (DATES-6, CWEB-10).
func TestThePreviewCountsOnlyTheStaysInTheNightsItChanges(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	slug := firstRoomSlug(t, tx)
	edit := console.SaveSeason{
		Name: "Special", StartsOn: date(100), EndsOn: date(106),
		Priority: 50, Prices: priceEveryRoom(t, tx, 44400),
	}

	preview := func(want int64, when string) {
		t.Helper()
		got, err := o.PreviewSeason(ctx, edit)
		if err != nil {
			t.Fatalf("previewing: %v", err)
		}
		if got.ConfirmedBookings != want {
			t.Errorf("%s: %d confirmed stays said to fall in %q to %q, want %d",
				when, got.ConfirmedBookings, got.FirstNight, got.LastNight, want)
		}
	}

	// Two stays months before the season, and one that leaves on the morning
	// of its first night: none of them sleeps a night it changes.
	for i, span := range [][2]int{{0, 3}, {20, 22}, {98, 100}} {
		in := manual(t, slug, span[0], span[1])
		if _, err := o.CreateBooking(ctx, in); err != nil {
			t.Fatalf("booking %d: %v", i, err)
		}
	}
	preview(0, "stays elsewhere in the calendar")

	if _, err := o.CreateBooking(ctx, manual(t, slug, 106, 108)); err != nil {
		t.Fatalf("booking its last night: %v", err)
	}
	preview(1, "one stay arriving on its last night")

	// An edit that changes nothing has no range for a stay to fall in.
	if _, err := o.SaveSeasonAndRebuild(ctx, edit); err != nil {
		t.Fatalf("saving: %v", err)
	}
	edit.Priority = 49 // still wins its nights, and the duplicate says the same
	preview(0, "an edit that changes no night")
}

// Three weeks after the last rebuild the calendar ends three weeks short of
// where the next one will take it. Those nights are not the edit's doing, and
// the preview counted them as nights it would put on sale.
func TestThePreviewCountsOnlyWhatTheEditChanges(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	prices := priceEveryRoom(t, tx, 21000)
	years := console.SaveSeason{
		Name: "Every year", StartsOn: date(-500), EndsOn: date(3000), Priority: 40, Prices: prices,
	}
	if _, err := o.SaveSeasonAndRebuild(ctx, years); err != nil {
		t.Fatalf("saving a season that covers the whole calendar: %v", err)
	}
	if _, err := tx.Exec(ctx,
		"DELETE FROM rate_calendar WHERE date > (SELECT max(date) - 21 FROM rate_calendar)"); err != nil {
		t.Fatalf("ageing the calendar: %v", err)
	}

	got, err := o.PreviewSeason(ctx, console.SaveSeason{
		Name: "Special", StartsOn: date(100), EndsOn: date(106),
		Priority: 50, Prices: priceEveryRoom(t, tx, 44400),
	})
	if err != nil {
		t.Fatalf("previewing: %v", err)
	}
	if want := int64(7 * len(prices)); got.Nights != want || got.NightsGainingAPrice != 0 || got.LastNight != date(106) {
		t.Errorf("a week's new price reads as %d nights changed, %d of them newly on sale, to %s; want %d, 0, to %s",
			got.Nights, got.NightsGainingAPrice, got.LastNight, want, date(106))
	}
}
