package testdb

import (
	"context"
	"testing"
)

// The suites borrow the developer's booking-ahead limit and give it back
// (audit BOOK-11). Run inside a rolled-back transaction — COMMENT is
// transactional in Postgres — so it changes nothing that other packages,
// running alongside, can see.
func TestTheBookingAheadLimitIsGivenBack(t *testing.T) {
	pool := Connect(t)
	tx := Tx(t, pool)
	ctx := context.Background()

	if _, err := tx.Exec(ctx, "UPDATE settings SET max_advance_months = 6"); err != nil {
		t.Fatalf("setting a developer's limit: %v", err)
	}
	if _, err := tx.Exec(ctx, "COMMENT ON TABLE settings IS NULL"); err != nil {
		t.Fatalf("clearing the marker: %v", err)
	}

	state := func() advanceState {
		t.Helper()
		now, err := readAdvance(ctx, tx)
		if err != nil {
			t.Fatalf("reading the limit: %v", err)
		}
		return now
	}

	if err := raise(ctx, tx, state()); err != nil {
		t.Fatalf("raising: %v", err)
	}
	if now := state(); now.months != testAdvanceMonths || now.was != 6 {
		t.Fatalf("after raising: %+v, want %d months remembering 6", now, testAdvanceMonths)
	}

	// A second test raising alongside the first keeps the first one's record.
	if err := raise(ctx, tx, state()); err != nil {
		t.Fatalf("raising again: %v", err)
	}
	if now := state(); now.was != 6 {
		t.Fatalf("a second raise lost the original: %+v", now)
	}

	if err := restore(ctx, tx, state()); err != nil {
		t.Fatalf("restoring: %v", err)
	}
	if now := state(); now.months != 6 || now.was != 0 {
		t.Fatalf("after restoring: %+v, want 6 months and no marker", now)
	}

	// A limit somebody changed while the suites ran is theirs, and is kept.
	if err := raise(ctx, tx, state()); err != nil {
		t.Fatalf("raising: %v", err)
	}
	if _, err := tx.Exec(ctx, "UPDATE settings SET max_advance_months = 9"); err != nil {
		t.Fatalf("changing the limit mid-run: %v", err)
	}
	if err := restore(ctx, tx, state()); err != nil {
		t.Fatalf("restoring: %v", err)
	}
	if now := state(); now.months != 9 {
		t.Errorf("restoring overwrote a limit changed mid-run: %+v", now)
	}
}
