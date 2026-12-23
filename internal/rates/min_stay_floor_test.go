package rates

import (
	"context"
	"testing"
	"time"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/testdb"
)

// The house minimum is a floor (decision #20: a season may override it
// upward; ARCHITECTURE: "nothing lowers it below the global default"), and
// both the Rates and the Settings screens say so. The generator took a
// season's own number whatever it was (CONSOLE-5).
func TestASeasonCannotLowerTheShortestStay(t *testing.T) {
	one, two := int32(1), int32(2)
	for _, c := range []struct {
		name     string
		house    int32
		season   *int32
		wantStay int32
	}{
		{"1 typed into a season under a house minimum of 2", 2, &one, 2},
		{"a season's own 2 after the house minimum is raised to 3", 3, &two, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			tx := testdb.Tx(t, testdb.Connect(t))
			q := db.New(tx)
			if _, err := q.DeleteAllRateSeasons(ctx); err != nil {
				t.Fatalf("clearing seasons: %v", err)
			}
			if _, err := tx.Exec(ctx, "UPDATE settings SET default_min_stay = $1", c.house); err != nil {
				t.Fatalf("setting the house minimum: %v", err)
			}
			season(t, ctx, q, "Winter", "2027-01-01", "2027-01-10", c.season, 0, 15000)
			if _, err := Rebuild(ctx, q, civil.Date(2027, time.January, 1), civil.Date(2027, time.January, 10)); err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			if _, got, _ := rateOn(t, ctx, q, "flume", "2027-01-05"); got != c.wantStay {
				t.Errorf("the calendar sells %d-night stays under a house minimum of %d", got, c.house)
			}
		})
	}
}
