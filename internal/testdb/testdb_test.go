package testdb

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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

// A server on the test database is refused rather than raced (P7-TESTS-2). The
// stand-in is tagged under the tests' own prefix, so the other packages running
// alongside this one, which look for anything outside that prefix, never see it
// and fail; only a narrower prefix, here, counts it as somebody else.
func TestTheApplicationOnTheTestDatabaseIsSeen(t *testing.T) {
	pool := Connect(t)
	ctx := context.Background()

	cfg := pool.Config().ConnConfig.Copy()
	cfg.RuntimeParams["application_name"] = appName + ":stand-in"
	server, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connecting the stand-in: %v", err)
	}
	t.Cleanup(func() { _ = server.Close(context.Background()) })
	var pid int
	if err := server.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("reading the stand-in's pid: %v", err)
	}
	seen := func() bool {
		t.Helper()
		others, err := otherApps(ctx, pool, appName+":self")
		if err != nil {
			t.Fatalf("looking: %v", err)
		}
		for _, o := range others {
			if strings.HasSuffix(o, "(pid "+strconv.Itoa(pid)+")") {
				return true
			}
		}
		return false
	}

	// What a person types in psql is not the application.
	if seen() {
		t.Error("a session that has run nothing of sqlc's was taken for the application")
	}

	// The runner's poll, exactly as sqlc writes it.
	if _, err := server.Exec(ctx, "-- name: ClaimJob :one\nSELECT 1"); err != nil {
		t.Fatalf("running the stand-in's statement: %v", err)
	}
	if !seen() {
		t.Error("a session running sqlc's statements was not seen")
	}

	// The tests' own sessions, under the real prefix, are never counted.
	others, err := otherApps(ctx, pool, appName)
	if err != nil {
		t.Fatalf("looking: %v", err)
	}
	if len(others) > 0 {
		t.Errorf("the tests' own sessions were counted: %v", others)
	}
}
