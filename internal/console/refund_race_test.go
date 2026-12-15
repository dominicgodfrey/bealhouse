package console_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/booking"
	"bealhouse/internal/console"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
	"bealhouse/internal/testdb"
)

// Two manual refunds of everything that is left, sent at once — two taps on a
// slow phone — queue one refund and refuse the other. Each refund is its own
// job, so the queue no longer folds them together: before the check and the
// queueing shared the booking's row lock, both passed the check against the
// same money and both were queued.
func TestTwoManualRefundsAtOnceCannotBothTakeWhatIsLeft(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()
	o := console.New(pool, nil, letterhead, console.Processor{Gateway: gateway.Disabled{}})

	// Several rounds, because the window is a few milliseconds wide.
	for range 10 {
		code, paid := committedPaidStay(t, ctx, pool)

		const tries = 6
		var wg sync.WaitGroup
		errs := make([]error, tries)
		start := make(chan struct{})
		for i := range tries {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = o.Refund(ctx, code, paid)
			}()
		}
		close(start)
		wg.Wait()

		var ok int
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case errors.As(err, new(console.BadRequest)):
			default:
				t.Fatalf("refunding: %v", err)
			}
		}
		if ok != 1 {
			t.Errorf("%d refunds of the whole %d were accepted, want 1", ok, paid)
		}

		var jobs int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'code' = $2", payments.RefundJobKind, code,
		).Scan(&jobs); err != nil {
			t.Fatalf("counting refund jobs: %v", err)
		}
		if jobs != 1 {
			t.Errorf("%d refund jobs queued, want 1", jobs)
		}

		removeStay(ctx, pool, code)
	}
}

// committedPaidStay books a stay at window+210 in committed rows and records
// its deposit, for a test that needs two transactions to see it at once.
func committedPaidStay(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (string, int64) {
	t.Helper()
	name, mail, phone := guest(t)

	made, err := booking.Create(ctx, pool, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          day(210),
		Checkout:         day(212),
		Guests:           2,
		Guest:            booking.Guest{Name: name, Email: mail, Phone: phone},
		AcceptedPolicies: true,
	})
	if err != nil {
		t.Fatalf("holding a room: %v", err)
	}
	t.Cleanup(func() { removeStay(context.Background(), pool, made.Code) })

	if _, err := payments.RecordCharge(ctx, pool, payments.Charge{
		BookingCode: made.Code,
		StripeID:    "pi_race_" + made.Code,
		Kind:        payments.KindDeposit,
		AmountCents: made.Quote.DepositCents,
	}); err != nil {
		t.Fatalf("recording the deposit: %v", err)
	}
	return made.Code, made.Quote.DepositCents
}

// removeStay deletes a committed booking and every job that names it.
func removeStay(ctx context.Context, pool *pgxpool.Pool, code string) {
	_, _ = pool.Exec(ctx, "DELETE FROM jobs WHERE payload::text LIKE '%' || $1 || '%'", code)
	_, _ = pool.Exec(ctx, "DELETE FROM bookings WHERE code = $1", code)
}
