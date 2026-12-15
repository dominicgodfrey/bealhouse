package payments

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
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

// The T-7 balance landing at the same moment the guest cancels. Whichever
// commits first, the stay ends cancelled with its room on sale and the balance
// on its way back: the payment must never read the stay as still confirmed
// after the cancellation released its room, re-claim the room and confirm it
// again.
func TestABalanceLandingAsTheGuestCancelsLeavesItCancelled(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()

	for round := range 10 {
		code, remove := committedConfirmed(t, ctx, pool)
		before := state(t, ctx, db.New(pool), code)

		var wg sync.WaitGroup
		var cancelErr, chargeErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, cancelErr = Cancel(ctx, pool, code, day(stayStart-30))
		}()
		go func() {
			defer wg.Done()
			<-start
			_, chargeErr = RecordCharge(ctx, pool, Charge{
				BookingCode: code,
				StripeID:    "pi_balance_" + code,
				Kind:        KindBalance,
				AmountCents: before.BalanceDueCents,
			})
		}()
		close(start)
		wg.Wait()
		if cancelErr != nil || chargeErr != nil {
			t.Fatalf("round %d: cancelling: %v; recording the balance: %v", round, cancelErr, chargeErr)
		}

		after := state(t, ctx, db.New(pool), code)
		if after.Status != booking.StatusCancelled {
			t.Errorf("round %d: the stay is %s after the guest cancelled it", round, after.Status)
		}
		var held int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM room_occupancy WHERE booking_id = $1", after.ID,
		).Scan(&held); err != nil {
			t.Fatalf("counting occupancy: %v", err)
		}
		if held != 0 {
			t.Errorf("round %d: a cancelled stay still holds %d rooms", round, held)
		}

		// Everything that came in is accounted for: what the cancellation
		// refunds plus what it keeps covers the deposit and the balance.
		var queued int64
		if err := pool.QueryRow(ctx,
			"SELECT coalesce(sum(coalesce((payload->>'amountCents')::bigint, 0)), 0) FROM jobs WHERE kind = $1 AND payload->>'code' = $2",
			RefundJobKind, code,
		).Scan(&queued); err != nil {
			t.Fatalf("summing refunds: %v", err)
		}
		if queued < before.BalanceDueCents {
			t.Errorf("round %d: %d queued to go back, less than the %d balance that just landed",
				round, queued, before.BalanceDueCents)
		}
		remove()
	}
}

// The T-7 job's refusal reported at the same moment the guest cancels, in two
// real transactions. A refusal that lands first is the guest's to hear about
// before they cancel; one that lands after the cancellation must flag nothing
// and tell nobody. The flag is decided from the status read under the booking's
// row lock, not from one read while the cancellation was still committing —
// which flagged the stay, and mailed the guest to pay, after they had cancelled.
func TestARefusalReportedAsTheGuestCancelsFlagsNoCancelledStay(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()

	for round := range 20 {
		code, remove := committedConfirmed(t, ctx, pool)
		before := state(t, ctx, db.New(pool), code)

		var wg sync.WaitGroup
		var cancelErr, failErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, cancelErr = Cancel(ctx, pool, code, day(stayStart-30))
		}()
		go func() {
			defer wg.Done()
			<-start
			_, failErr = RecordFailure(ctx, pool, Charge{
				BookingCode: code,
				StripeID:    "pi_refused_" + code,
				Kind:        KindBalance,
				AmountCents: before.BalanceDueCents,
				OffSession:  true,
			})
		}()
		close(start)
		wg.Wait()
		if cancelErr != nil || failErr != nil {
			t.Fatalf("round %d: cancelling: %v; recording the refusal: %v", round, cancelErr, failErr)
		}

		// The queue's ids are handed out in the order the inserts ran, and both
		// transactions do all their work under the row lock, so a refusal that
		// was decided before the cancellation queued its notice first.
		var refusedAt, cancelledAt *int64
		if err := pool.QueryRow(ctx, `
			SELECT
			  min(id) FILTER (WHERE payload->>'template' = $3),
			  min(id) FILTER (WHERE payload->>'template' = $4)
			FROM jobs
			WHERE kind = $1 AND payload->'data'->>'Code' = $2`,
			email.JobKind, code, email.BalanceFailed, email.CancellationRefund,
		).Scan(&refusedAt, &cancelledAt); err != nil {
			t.Fatalf("reading the queued mail: %v", err)
		}
		if refusedAt != nil && cancelledAt != nil && *refusedAt > *cancelledAt {
			t.Errorf("round %d: the guest was told their balance was refused after they had cancelled", round)
		}
		remove()
	}
}
