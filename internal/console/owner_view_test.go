package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
	"bealhouse/internal/gateway"
)

// A stay whose balance was refused and which the guest then cancelled — the
// ordinary end of the phone call the refusal starts — is not a debt. The
// console went on showing it as one: "card refused" in red on the list, the
// alarm card saying the stay was still confirmed and to ring the guest, the
// balance as outstanding, and the saved card about to be charged (P3-OWNER-1).
func TestACancelledStayIsNeitherFlaggedNorOwed(t *testing.T) {
	_, tx := ops(t)
	ctx := context.Background()
	o := console.New(tx, nil, letterhead, console.Processor{Gateway: gateway.NewFake(), Fake: true})
	made := refusedStay(t, tx)

	flagged, err := o.Bookings(ctx, console.BookingFilter{Query: made.Code, OnlyFlagged: true})
	if err != nil {
		t.Fatalf("listing flagged stays: %v", err)
	}
	if len(flagged) != 1 {
		t.Fatalf("%d flagged stays before cancelling, want the refused one", len(flagged))
	}

	if _, err := o.Cancel(ctx, made.Code, day(170), nil); err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	if flagged, err = o.Bookings(ctx, console.BookingFilter{Query: made.Code, OnlyFlagged: true}); err != nil {
		t.Fatalf("listing flagged stays: %v", err)
	}
	if len(flagged) != 0 {
		t.Errorf("the cancelled stay is still listed among the refused cards")
	}

	listed, err := o.Bookings(ctx, console.BookingFilter{Query: made.Code})
	if err != nil || len(listed) != 1 {
		t.Fatalf("listing the stay: %d rows, %v", len(listed), err)
	}
	detail, err := o.Booking(ctx, made.Code, day(170))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}

	for where, stay := range map[string]console.Stay{"list": listed[0], "booking": detail.Stay} {
		if stay.ChargeFailed != nil {
			t.Errorf("%s: a cancelled stay still says its card was refused", where)
		}
		if stay.BalanceChargeOn != "" {
			t.Errorf("%s: a cancelled stay still has a balance coming off the card on %s", where, stay.BalanceChargeOn)
		}
		if stay.OutstandingCents != 0 {
			t.Errorf("%s: a cancelled stay still has %d outstanding", where, stay.OutstandingCents)
		}
	}
}
