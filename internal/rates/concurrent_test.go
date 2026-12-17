package rates

import (
	"context"
	"testing"
	"time"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/testdb"
)

// Two rebuilds at once — two owners saving seasons in the same minute, or one
// saving while the monthly job runs — must both succeed (P7-SERVER-4).
//
// Each deletes the calendar from its start and inserts it again. Under READ
// COMMITTED the second one's DELETE could not see the rows the first had just
// inserted, so once the first committed, the second's INSERT collided with
// them on the primary key: a 500 for whichever owner pressed Save second, or a
// failed job. Far in the future, and on seasons each transaction makes for
// itself, so the only committed rows are the ones cleaned up below.
func TestTwoRebuildsAtOnceBothSucceed(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()

	from, to := civil.Date(2090, time.January, 1), civil.Date(2090, time.January, 3)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM rate_calendar WHERE date >= $1", from)
		_, _ = pool.Exec(context.Background(), "DELETE FROM rate_seasons WHERE name = 'P7 concurrent rebuild'")
	})

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	second, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(ctx) }()

	q1, q2 := db.New(first), db.New(second)
	season(t, ctx, q1, "P7 concurrent rebuild", "2090-01-01", "2090-01-03", nil, 0, 15000)
	season(t, ctx, q2, "P7 concurrent rebuild", "2090-01-01", "2090-01-03", nil, 0, 16000)

	if _, err := Rebuild(ctx, q1, from, to); err != nil {
		t.Fatalf("first rebuild: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := Rebuild(ctx, q2, from, to)
		done <- err
	}()

	// Long enough for the second to be waiting on the first.
	time.Sleep(200 * time.Millisecond)
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("committing the first: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the second rebuild failed once the first committed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second rebuild never finished")
	}
}
