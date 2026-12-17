package payments

import (
	"context"
	"testing"
	"time"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/testdb"
)

// Money landing on a stay the guest has already cancelled goes straight back:
// the room is on sale again and nothing about this payment can change that. So
// recording it must not reach for the room at all. It used to try to re-claim
// it first and only then notice the cancellation and give it back, which made
// a late balance queue behind anybody booking that room at that moment — and
// a webhook that had nothing to do with them answer 500 if that went wrong.
//
// Committed rows, because the somebody else is another transaction: here, one
// holding the room's claim lock, as booking.Create does while it writes a hold.
func TestMoneyOnACancelledStayLeavesTheRoomToWhoeverIsBookingIt(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()

	code, _ := committedConfirmed(t, ctx, pool)
	before := state(t, ctx, db.New(pool), code)
	if _, err := Cancel(ctx, pool, code, day(stayStart-30)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	rooms, err := db.New(pool).ListBookingRooms(ctx, before.ID)
	if err != nil || len(rooms) != 1 {
		t.Fatalf("reading the booked room: %v, %d rooms", err, len(rooms))
	}

	// Another guest's checkout, mid-claim on the same room.
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("beginning the other booking: %v", err)
	}
	defer func() { _ = other.Rollback(context.Background()) }()
	if _, err := other.Exec(ctx, "SELECT pg_advisory_xact_lock(4771, $1::int)", rooms[0].RoomID); err != nil {
		t.Fatalf("taking the room's claim lock: %v", err)
	}

	waited, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := RecordCharge(waited, pool, Charge{
		BookingCode: code,
		StripeID:    "pi_balance_" + code,
		Kind:        KindBalance,
		AmountCents: before.BalanceDueCents,
	})
	if err != nil {
		t.Fatalf("recording the balance on the cancelled stay while the room is being booked: %v", err)
	}
	if res.Outcome != RefundDue || res.RefundCents != before.BalanceDueCents {
		t.Errorf("outcome %s owing %d, want %s owing the %d balance",
			res.Outcome, res.RefundCents, RefundDue, before.BalanceDueCents)
	}
}
