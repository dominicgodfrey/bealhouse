package payments

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/testdb"
)

// committedConfirmed books and pays for a stay at today+300 in committed rows,
// for the tests that need two transactions to see it at once. The function it
// returns removes it and every job naming it, and runs when the test ends
// whether or not the test called it first.
func committedConfirmed(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (string, func()) {
	t.Helper()

	made := held(t, ctx, pool)
	remove := func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, "DELETE FROM jobs WHERE payload::text LIKE '%' || $1 || '%'", made.Code)
		_, _ = pool.Exec(ctx, "DELETE FROM bookings WHERE code = $1", made.Code)
	}
	t.Cleanup(remove)
	if _, err := RecordCharge(ctx, pool, deposit(made, "pi_race_"+made.Code)); err != nil {
		t.Fatalf("recording the deposit: %v", err)
	}
	return made.Code, remove
}

// A guest who presses cancel twice — a double click, or two tabs — cancels
// once. Each refund request is its own job now, so nothing in the queue folds
// two together any more: without the booking's row lock both transactions read
// the stay as confirmed, both queued the policy's refund, and the second job
// sent the inn's retained share back as well.
func TestCancellingTwiceAtOnceQueuesOneRefund(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()

	// Several rounds, because the window is a few milliseconds wide and one
	// round lands in it only now and then.
	for range 10 {
		code, remove := committedConfirmed(t, ctx, pool)
		cancelAtOnce(t, ctx, pool, code)
		remove()
	}
}

func cancelAtOnce(t *testing.T, ctx context.Context, pool *pgxpool.Pool, code string) {
	t.Helper()

	const tries = 8
	var wg sync.WaitGroup
	errs := make([]error, tries)
	start := make(chan struct{})
	for i := range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = Cancel(ctx, pool, code, day(stayStart-30))
		}()
	}
	close(start)
	wg.Wait()

	var ok, refused int
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrNotCancellable):
			refused++
		default:
			t.Fatalf("cancelling: %v", err)
		}
	}
	if ok != 1 || refused != tries-1 {
		t.Errorf("%d cancellations went through and %d were refused, want 1 and %d", ok, refused, tries-1)
	}

	var jobs int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'code' = $2", RefundJobKind, code,
	).Scan(&jobs); err != nil {
		t.Fatalf("counting refund jobs: %v", err)
	}
	if jobs != 1 {
		t.Errorf("%d refund jobs queued, want 1", jobs)
	}
}
