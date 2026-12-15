package payments

import "testing"

// The scan reads every stay due that day before the first card is charged, and
// each charge is a round trip to the processor. A guest who cancels after the
// scan read their stay, but before the job reached it, has cancelled before
// anybody asked their bank for anything — and must not be charged a balance
// that would only be refunded, at a processing fee the inn does not get back.
func TestAStayCancelledBeforeItsTurnInTheBatchIsNotCharged(t *testing.T) {
	ctx, q, tx := setup(t)
	first, _, _ := dueForCharge(t, ctx, tx)
	second := bookAnotherRoom(t, ctx, tx)

	gw := &hooked{}
	gw.during = func(c string) {
		// Whichever is charged first, the other is cancelled while it is.
		other := second
		if c == second {
			other = first
		}
		if len(gw.seen) == 0 {
			if _, err := Cancel(ctx, tx, other, day(0)); err != nil {
				t.Fatalf("cancelling the other stay mid-batch: %v", err)
			}
		}
	}

	if _, err := ChargeBalances(ctx, q, tx, gw, day(0)); err != nil {
		t.Fatalf("charging: %v", err)
	}

	if len(gw.seen) != 1 {
		var codes []string
		for _, s := range gw.seen {
			codes = append(codes, s.BookingCode)
		}
		t.Fatalf("the processor was asked to charge %v, want only the stay still booked", codes)
	}
}
