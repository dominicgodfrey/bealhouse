package payments

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
)

// Characterization of money branches nothing else reached (pass 7,
// P7-TESTS-5). Each pins what the code does today, so a later change to it is
// a decision rather than an accident.

// Stripe can report one refund under two events (charge.refunded and
// refund.updated, say). The ledger keys the refund on its own id, so the second
// is applied once: no second row, nothing more returned.
func TestTheSameRefundUnderASecondEventIsRecordedOnce(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	refund := Charge{
		BookingCode: made.Code,
		StripeID:    "re_twice_" + made.Code,
		Kind:        KindRefund,
		AmountCents: 1000,
		EventID:     "evt_first_" + made.Code,
	}
	if got, err := RecordRefund(ctx, tx, refund); err != nil || got.Outcome != Refunded {
		t.Fatalf("first: %+v, %v; want %q", got, err, Refunded)
	}
	left, err := Refundable(ctx, q, made.Code)
	if err != nil {
		t.Fatalf("refundable: %v", err)
	}

	refund.EventID = "evt_second_" + made.Code
	got, err := RecordRefund(ctx, tx, refund)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if got.Outcome != AlreadyApplied {
		t.Errorf("second event: outcome %q, want %q", got.Outcome, AlreadyApplied)
	}
	if after, _ := Refundable(ctx, q, made.Code); after != left {
		t.Errorf("refundable %d after the second event, want it still %d", after, left)
	}

	var rows int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM payments WHERE stripe_id = $1", refund.StripeID,
	).Scan(&rows); err != nil {
		t.Fatalf("counting: %v", err)
	}
	if rows != 1 {
		t.Errorf("%d ledger rows for one refund, want 1", rows)
	}

	// And the first event delivered again is known by its id.
	refund.EventID = "evt_first_" + made.Code
	if got, err := RecordRefund(ctx, tx, refund); err != nil || got.Outcome != AlreadyApplied {
		t.Errorf("redelivery: %+v, %v; want %q", got, err, AlreadyApplied)
	}
}

// A refund.failed for a refund already marked failed, under a new event id, is
// the same failure: no second push, and the money is counted back once.
func TestARefundFailureUnderASecondEventChangesNothing(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	gw := &refunder{}
	if err := Refund(ctx, tx, gw, made.Code, "cancel", got.RefundCents); err != nil {
		t.Fatalf("refunding: %v", err)
	}
	refundID, _ := gw.lastID()

	failure := RefundFailure{BookingCode: made.Code, RefundID: refundID, EventID: "evt_rf_one_" + made.Code}
	if res, err := RecordRefundFailure(ctx, tx, failure); err != nil || res.Outcome != RefundReturned {
		t.Fatalf("first failure: %+v, %v", res, err)
	}
	left, _ := Refundable(ctx, q, made.Code)

	failure.EventID = "evt_rf_two_" + made.Code
	res, err := RecordRefundFailure(ctx, tx, failure)
	if err != nil {
		t.Fatalf("second failure: %v", err)
	}
	if res.Outcome != AlreadyApplied {
		t.Errorf("outcome %q, want %q", res.Outcome, AlreadyApplied)
	}
	if after, _ := Refundable(ctx, q, made.Code); after != left {
		t.Errorf("refundable %d after the second event, want it still %d", after, left)
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d pushes about the failed refund, want 1", n)
	}
}

// A failure for a refund the ledger has never seen is an error, so the webhook
// answers 500 and Stripe redelivers it after the refund job has written the
// refund down. Nothing is recorded meanwhile, the event included, or the
// redelivery would be skipped as already handled.
func TestARefundFailureForAnUnrecordedRefundIsAnError(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)
	before, _ := Refundable(ctx, q, made.Code)

	_, err := RecordRefundFailure(ctx, tx, RefundFailure{
		BookingCode: made.Code, RefundID: "re_never_" + made.Code, EventID: "evt_rf_never_" + made.Code,
	})
	if !errors.Is(err, ErrRefundNotRecorded) {
		t.Fatalf("got %v, want ErrRefundNotRecorded", err)
	}
	if after, _ := Refundable(ctx, q, made.Code); after != before {
		t.Errorf("refundable moved from %d to %d", before, after)
	}
	var events int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM stripe_events WHERE id = $1", "evt_rf_never_"+made.Code,
	).Scan(&events); err != nil {
		t.Fatalf("counting events: %v", err)
	}
	if events != 0 {
		t.Error("the event was recorded as handled, so its redelivery would be skipped")
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 0 {
		t.Errorf("%d pushes for a refund that was never sent", n)
	}
}

// Every money entry point refuses an empty processor id before it opens a
// transaction: the id is the idempotency key, and an empty one would let any
// two calls collide.
func TestAMissingProcessorIDIsRefused(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)
	row := state(t, ctx, q, made.Code)

	if err := StartPayment(ctx, q, row.ID, "  "); !errors.Is(err, ErrStripeIDRequired) {
		t.Errorf("StartPayment: got %v, want ErrStripeIDRequired", err)
	}
	var started bool
	if err := tx.QueryRow(ctx,
		"SELECT payment_started_at IS NOT NULL FROM bookings WHERE id = $1", row.ID,
	).Scan(&started); err != nil {
		t.Fatalf("reading: %v", err)
	}
	if started {
		t.Error("a payment with no intent was marked started")
	}
	if _, err := RecordRefundFailure(ctx, tx, RefundFailure{BookingCode: made.Code}); !errors.Is(err, ErrStripeIDRequired) {
		t.Errorf("RecordRefundFailure: got %v, want ErrStripeIDRequired", err)
	}
	if _, err := RecordRefund(ctx, tx, Charge{BookingCode: made.Code, Kind: KindRefund, AmountCents: 1}); !errors.Is(err, ErrStripeIDRequired) {
		t.Errorf("RecordRefund: got %v, want ErrStripeIDRequired", err)
	}
}

// A decline the processor names no attempt for is still written down once,
// under an id made from the booking, and flags the stay like any decline. The
// next run does not charge the card again.
func TestADeclineWithNoAttemptIDIsRecordedUnderTheBooking(t *testing.T) {
	ctx, q, tx := setup(t)
	code, _, _ := dueForCharge(t, ctx, tx)

	gw := &offSession{decline: true}
	if _, err := ChargeBalances(ctx, q, tx, gw, day(0)); err != nil {
		t.Fatalf("charging: %v", err)
	}

	var rows int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM payments WHERE stripe_id = $1 AND status = 'failed'", "declined:"+code,
	).Scan(&rows); err != nil {
		t.Fatalf("counting: %v", err)
	}
	if rows != 1 {
		t.Fatalf("%d failed rows under declined:%s, want 1", rows, code)
	}
	after := state(t, ctx, q, code)
	if after.Status != booking.StatusConfirmed {
		t.Errorf("status %q after a decline, want the stay still confirmed", after.Status)
	}
	if !after.BalanceChargeFailedAt.Valid {
		t.Error("the decline left no flag for the owner")
	}

	charged := len(gw.seen)
	if _, err := ChargeBalances(ctx, q, tx, gw, day(0)); err != nil {
		t.Fatalf("charging again: %v", err)
	}
	for _, s := range gw.seen[charged:] {
		if s.BookingCode == code {
			t.Error("a refused balance was charged again by the next run")
		}
	}
}

// A payment for a booking that no longer names a room cannot confirm a stay
// that occupies nothing: it is owed back, like a room somebody else took.
func TestAPaymentForABookingWithNoRoomsIsOwedBack(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)
	row := state(t, ctx, q, made.Code)

	if _, err := tx.Exec(ctx, "DELETE FROM room_occupancy WHERE booking_id = $1", row.ID); err != nil {
		t.Fatalf("dropping the hold: %v", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM booking_rooms WHERE booking_id = $1", row.ID); err != nil {
		t.Fatalf("dropping the rooms: %v", err)
	}

	got, err := RecordCharge(ctx, tx, deposit(made, "pi_roomless_"+made.Code))
	if err != nil {
		t.Fatalf("recording: %v", err)
	}
	if got.Outcome != RefundDue {
		t.Errorf("outcome %q, want %q", got.Outcome, RefundDue)
	}
	if after := state(t, ctx, q, made.Code); after.Status == booking.StatusConfirmed {
		t.Error("a booking with no room was confirmed")
	}
	if n := refundJobsFor(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d refund jobs queued, want 1", n)
	}
}

// refundJobsFor counts the refund jobs queued for a booking.
func refundJobsFor(t *testing.T, ctx context.Context, tx pgx.Tx, code string) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'code' = $2", RefundJobKind, code,
	).Scan(&n); err != nil {
		t.Fatalf("counting refund jobs: %v", err)
	}
	return n
}
