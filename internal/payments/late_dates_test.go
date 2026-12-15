package payments

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
)

// moveStay rewrites a held booking's dates, standing in for the calendar having
// moved on while the guest's payment page sat open: the booking and its room row
// both, since the re-claim reads the room's dates.
func moveStay(t *testing.T, ctx context.Context, tx pgx.Tx, code string, checkin, checkout int) {
	t.Helper()
	if _, err := tx.Exec(ctx, `
		UPDATE bookings SET checkin = $2, checkout = $3 WHERE code = $1`,
		code, day(checkin), day(checkout)); err != nil {
		t.Fatalf("moving the booking: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE booking_rooms br SET checkin = $2, checkout = $3
		FROM bookings b WHERE b.id = br.booking_id AND b.code = $1`,
		code, day(checkin), day(checkout)); err != nil {
		t.Fatalf("moving the booked room: %v", err)
	}
}

// P3-DATES-1. A payment that lands after the hold lapsed re-claims the room
// "the same way any other booker would" — but no other booker can take a night
// that has already gone. A payment page left open in a tab, or a payment method
// that settles days later, could otherwise confirm a stay whose arrival date has
// passed: the guest charged, and sent a confirmation, for nights they were never
// in the room. It goes back in full, as for a room somebody else took.
func TestALatePaymentForNightsAlreadyPastIsRefundedNotConfirmed(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)
	sweepHold(t, ctx, q, tx, made.Code)
	moveStay(t, ctx, tx, made.Code, -3, -1)

	got, err := RecordCharge(ctx, tx, deposit(made, "pi_paid_after_the_stay"))
	if err != nil {
		t.Fatalf("recording the late deposit: %v", err)
	}
	if got.Outcome != RefundDue {
		t.Fatalf("outcome %q, want %q — those nights are over", got.Outcome, RefundDue)
	}
	if got.RefundCents != made.Quote.DepositCents {
		t.Errorf("refund %d, want all %d back", got.RefundCents, made.Quote.DepositCents)
	}
	if s := state(t, ctx, q, made.Code).Status; s != booking.StatusCancelled {
		t.Errorf("status %q, want cancelled", s)
	}
	if kinds := occupancyKinds(t, ctx, tx, got.BookingID); len(kinds) != 0 {
		t.Errorf("occupancy is %v, want none for nights in the past", kinds)
	}
}

// The other side of the line: a stay that starts today is still a stay a guest
// can book today, so a late payment for it re-claims the room as before.
func TestALatePaymentForAStayStartingTodayStillReclaimsTheRoom(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)
	sweepHold(t, ctx, q, tx, made.Code)
	moveStay(t, ctx, tx, made.Code, 0, 2)

	got, err := RecordCharge(ctx, tx, deposit(made, "pi_paid_on_the_day"))
	if err != nil {
		t.Fatalf("recording the late deposit: %v", err)
	}
	if got.Outcome != Confirmed {
		t.Fatalf("outcome %q, want %q", got.Outcome, Confirmed)
	}
}

// A hold that never lapsed is the guest's room throughout, even if the clock
// passed midnight while they were paying: somebody who booked tonight's room at
// 11:50pm and pays at 12:05am is on their way, not too late.
func TestAPaymentOnALiveHoldPastMidnightStillConfirms(t *testing.T) {
	ctx, _, tx := setup(t)
	made := held(t, ctx, tx)
	moveStay(t, ctx, tx, made.Code, -1, 1)
	if _, err := tx.Exec(ctx, `
		UPDATE room_occupancy o SET during = daterange($2::date, $3::date, '[)')
		FROM bookings b WHERE b.id = o.booking_id AND b.code = $1`,
		made.Code, day(-1), day(1)); err != nil {
		t.Fatalf("moving the hold: %v", err)
	}

	got, err := RecordCharge(ctx, tx, deposit(made, "pi_paid_past_midnight"))
	if err != nil {
		t.Fatalf("recording the deposit: %v", err)
	}
	if got.Outcome != Confirmed {
		t.Fatalf("outcome %q, want %q", got.Outcome, Confirmed)
	}
}
