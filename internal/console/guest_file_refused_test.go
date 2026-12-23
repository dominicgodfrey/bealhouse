package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// The same card draws a stay on Today, on Bookings and in the guest's file, in
// red when its balance was refused. The file's answer left the refusal and the
// charge date out, so there it looked like any other stay with money to come
// (CWEB-12).
func TestAGuestsFileShowsTheRefusedCard(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	refusedStay(t, tx)
	_, mail, _ := guest(t)

	list, err := o.Bookings(ctx, console.BookingFilter{Query: mail})
	if err != nil || len(list) != 1 {
		t.Fatalf("finding the stay: %d, %v", len(list), err)
	}
	if list[0].ChargeFailed == nil || list[0].BalanceChargeOn == "" {
		t.Fatalf("the bookings list itself does not show the refusal: %+v", list[0])
	}
	file, err := o.Guest(ctx, list[0].GuestID)
	if err != nil || len(file.Bookings) != 1 {
		t.Fatalf("opening the file: %d stays, %v", len(file.Bookings), err)
	}
	got := file.Bookings[0]
	if got.ChargeFailed == nil {
		t.Error("the file shows no refused card")
	}
	if got.BalanceChargeOn != list[0].BalanceChargeOn {
		t.Errorf("the file gives the charge date as %q, the list as %q", got.BalanceChargeOn, list[0].BalanceChargeOn)
	}

	// Cancelled, it owes nothing and is not flagged, there as everywhere
	// (P3-OWNER-1).
	if _, err := o.Cancel(ctx, got.Code, day(170), nil); err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	file, err = o.Guest(ctx, list[0].GuestID)
	if err != nil {
		t.Fatalf("opening the file again: %v", err)
	}
	if got = file.Bookings[0]; got.ChargeFailed != nil || got.BalanceChargeOn != "" || got.OutstandingCents != 0 {
		t.Errorf("a cancelled stay reads as refused=%v, charging on %q, owing %d", got.ChargeFailed, got.BalanceChargeOn, got.OutstandingCents)
	}
}
