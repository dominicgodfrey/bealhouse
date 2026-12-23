package push

import (
	"context"
	"errors"
	"testing"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/jobs"
	"bealhouse/internal/testdb"
)

// tally counts what each phone was sent, and fails for one of them.
type tally struct {
	got  map[string]int
	fail map[string]error
}

func (c *tally) Send(_ context.Context, sub Subscription, _ Notification) error {
	if err := c.fail[sub.Endpoint]; err != nil {
		return err
	}
	c.got[sub.Endpoint]++
	return nil
}

// Two phones, one of which cannot be reached for a while. The other has had the
// booking, and must not have it again each time the first is retried: a
// notification its owner has swiped away comes back, and rings, as though it
// were another booking.
func TestAPhoneThatCannotBeReachedDoesNotRingTheOtherAgain(t *testing.T) {
	pool := testdb.Connect(t)
	// Runs a job runner, so the queue is this test's alone (CLAUDE.md).
	testdb.Exclusive(t, pool)
	tx := testdb.Tx(t, pool)
	ctx, q := context.Background(), db.New(tx)
	if _, err := tx.Exec(ctx, "DELETE FROM jobs"); err != nil {
		t.Fatalf("emptying the queue: %v", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM push_subscriptions"); err != nil {
		t.Fatalf("clearing the phones: %v", err)
	}

	const reachable, refused = "https://push.example.test/a", "https://push.example.test/b"
	id := owner(t, ctx, q)
	subscribe(t, ctx, q, id, reachable, "Phone A")
	subscribe(t, ctx, q, id, refused, "Phone B")

	phones := &tally{got: map[string]int{}, fail: map[string]error{
		refused: errors.New("push: Phone B answered 403"),
	}}
	runner := jobs.New(q)
	runner.Handle(JobKind, Handler(q, phones))
	if err := Queue(ctx, q, Notification{Title: "New booking", Tag: "BH-AAAAAA"}); err != nil {
		t.Fatalf("queueing: %v", err)
	}

	// Run everything due, then bring what was put off forward, as the clock
	// would.
	drain := func() {
		t.Helper()
		for range 5 {
			ran, err := runner.Once(ctx)
			if err != nil {
				t.Fatalf("running: %v", err)
			}
			if !ran {
				return
			}
		}
	}
	for range 6 {
		drain()
		if _, err := tx.Exec(ctx, "UPDATE jobs SET run_at = now()"); err != nil {
			t.Fatalf("bringing the retry forward: %v", err)
		}
	}
	if got := phones.got[reachable]; got != 1 {
		t.Errorf("phone A was sent one booking %d times while phone B was retried, want once", got)
	}

	// Phone B comes back inside the day: it still gets the booking, once.
	delete(phones.fail, refused)
	drain()
	if got := phones.got[refused]; got != 1 {
		t.Errorf("phone B was sent the booking %d times once it could be reached, want once", got)
	}
	if got := phones.got[reachable]; got != 1 {
		t.Errorf("phone A had been sent it %d times by then, want once", got)
	}
}
