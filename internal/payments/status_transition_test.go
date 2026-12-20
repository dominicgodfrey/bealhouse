package payments

import (
	"testing"

	"errors"
	"github.com/jackc/pgx/v5/pgconn"
)

// A cancelled stay cannot be confirmed again, whoever asks (migration 00032).
// Every caller already locks and checks first; this is the floor under them,
// the way the exclusion constraint is for double booking.
func TestTheDatabaseRefusesToConfirmACancelledStay(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if _, err := Cancel(ctx, tx, made.Code, day(stayStart-30)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	row, err := q.GetBookingForPayment(ctx, made.Code)
	if err != nil {
		t.Fatalf("loading: %v", err)
	}

	if _, err := tx.Exec(ctx, "SAVEPOINT before_confirm"); err != nil {
		t.Fatal(err)
	}
	err = q.ConfirmBooking(ctx, row.ID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("confirming a cancelled stay: err = %v, want a check_violation", err)
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT before_confirm"); err != nil {
		t.Fatal(err)
	}

	// Cancelling again is the same state written twice, and is allowed: the
	// refund path for a payment that lands on a cancelled stay does exactly that.
	if err := q.CancelBooking(ctx, row.ID); err != nil {
		t.Errorf("cancelling a cancelled stay again: %v, want no error", err)
	}
}
