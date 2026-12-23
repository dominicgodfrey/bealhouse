package jobs

import (
	"context"
	"testing"
	"time"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/testdb"
)

// The hold sweep is asked for every minute, and the pages tell a guest whose
// hold has run out that the room is back on sale "within the minute". The
// runner polls on a ticker of its own, so what matters is how long really
// passes between two sweeps.
//
// Time is moved by pulling run_at back before each poll, on committed rows:
// inside one transaction now() stands still, and the few milliseconds a sweep
// takes are the whole story.
func TestAMinutelyJobRunsEveryMinute(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()
	q := db.New(pool)

	const kind = "test.cadence"
	clear := func() { _, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE kind = $1`, kind) }
	clear()
	t.Cleanup(clear)

	ran := false
	r := New(q)
	r.Every(kind, time.Minute, func(context.Context, []byte) error {
		time.Sleep(3 * time.Millisecond)
		ran = true
		return nil
	})
	if _, err := Enqueue(ctx, q, Job{Kind: kind, UniqueKey: kind}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	var shifted, last, longest time.Duration
	for at := time.Duration(0); at <= 10*time.Minute; at += PollInterval {
		by := at - time.Since(start) - shifted
		shifted += by
		if _, err := pool.Exec(ctx, `UPDATE jobs SET run_at = run_at - make_interval(secs => $2) WHERE kind = $1`,
			kind, by.Seconds()); err != nil {
			t.Fatal(err)
		}
		// The committed queue may hold other kinds, which this runner must not
		// touch: only poll when this job is the one that is due.
		var due bool
		if err := pool.QueryRow(ctx, `SELECT run_at <= now() FROM jobs WHERE kind = $1`, kind).Scan(&due); err != nil {
			t.Fatal(err)
		}
		if !due {
			continue
		}
		ran = false
		if _, err := pool.Exec(ctx, `UPDATE jobs SET run_at = 'epoch' WHERE kind = $1`, kind); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Once(ctx); err != nil || !ran {
			t.Fatalf("the poll at %v ran=%v: %v", at, ran, err)
		}
		longest = max(longest, at-last)
		last = at
	}
	if longest > 90*time.Second {
		t.Errorf("%v passed between two runs of a job asked for every minute", longest)
	}
}
