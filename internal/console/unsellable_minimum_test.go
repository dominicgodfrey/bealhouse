package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/civil"
	"bealhouse/internal/console"
)

// A minimum longer than the longest stay is a night nobody can book: every
// departure the picker would offer is either too short or too long. Neither
// screen said so (CONSOLE-12).
func TestAMinimumStayCannotPassTheLongest(t *testing.T) {
	t.Run("saving the season", func(t *testing.T) {
		o, tx := ops(t)
		ctx := context.Background()
		in, err := o.Settings(ctx)
		if err != nil {
			t.Fatalf("loading settings: %v", err)
		}
		typo := in.MaxStayNights + 2 // 33 for 3
		_, err = o.SaveSeasonAndRebuild(ctx, season("Holiday", &typo, priceEveryRoom(t, tx, 30000)))
		refusal(t, err, "minimum stay")
	})

	t.Run("lowering the longest stay under a season's minimum", func(t *testing.T) {
		o, tx := ops(t)
		ctx := context.Background()
		three := 3
		if _, err := o.SaveSeasonAndRebuild(ctx, season("Holiday", &three, priceEveryRoom(t, tx, 30000))); err != nil {
			t.Fatalf("saving the season: %v", err)
		}
		in, err := o.Settings(ctx)
		if err != nil {
			t.Fatalf("loading settings: %v", err)
		}
		in.MaxStayNights, in.MaxAdvanceMonths = 2, 12
		refusal(t, o.SaveSettings(ctx, in), "longest stay")
	})

	// A season already past the longest stay, from before either was checked,
	// or one that is over, is no reason to refuse a change of something else.
	t.Run("another setting beside a season that is already wrong", func(t *testing.T) {
		o, tx := ops(t)
		ctx := context.Background()
		in, err := o.Settings(ctx)
		if err != nil {
			t.Fatalf("loading settings: %v", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO rate_seasons (name, starts_on, ends_on, min_stay)
			VALUES ('Old mistake', $1, $1, 60)`, civil.AddDays(civil.Today(), 40)); err != nil {
			t.Fatal(err)
		}
		in.MaxAdvanceMonths = 12
		if err := o.SaveSettings(ctx, in); err != nil {
			t.Errorf("saving with the longest stay untouched: %v", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE rate_seasons SET starts_on = $1, ends_on = $1 WHERE name = 'Old mistake'",
			civil.AddDays(civil.Today(), -1)); err != nil {
			t.Fatal(err)
		}
		in.MaxStayNights--
		if err := o.SaveSettings(ctx, in); err != nil {
			t.Errorf("lowering the longest stay beside a season that is over: %v", err)
		}
	})
}

// season is a week at window+100 that wins its nights from every seeded one.
func season(name string, minStay *int, prices map[string]int64) console.SaveSeason {
	return console.SaveSeason{
		Name: name, StartsOn: date(100), EndsOn: date(106),
		MinStay: minStay, Priority: 50, Prices: prices,
	}
}
