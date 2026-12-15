package payments

import (
	"testing"

	"bealhouse/internal/booking"
	"bealhouse/internal/email"
)

// The noon charge reads the stay as confirmed and calls the processor; the
// guest cancels in that second; the card is then refused. The refusal belongs
// to a stay that no longer exists, so nobody is told money is outstanding on
// it — not the guest, who has just been told it is cancelled, and not the inn,
// whose handsets would otherwise ring about a debt nobody owes (ADV-REFUND-4).
func TestABalanceRefusedAfterTheGuestCancelledTellsNobodyTheyOwe(t *testing.T) {
	ctx, q, tx := setup(t)
	code, balance, _ := dueForCharge(t, ctx, tx)

	if _, err := Cancel(ctx, tx, code, day(0)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}

	if _, err := RecordFailure(ctx, tx, Charge{
		BookingCode: code,
		StripeID:    "pi_refused_" + code,
		Kind:        KindBalance,
		AmountCents: balance,
		OffSession:  true,
		OwnerEmail:  "owner@example.com",
	}); err != nil {
		t.Fatalf("recording the refusal: %v", err)
	}

	if got := queuedMail(t, ctx, tx, email.BalanceFailed, code); len(got) != 0 {
		t.Errorf("the guest of a cancelled stay was told their balance was refused (%d mails)", len(got))
	}
	if got := queuedMail(t, ctx, tx, email.OwnerBalanceFailed, code); len(got) != 0 {
		t.Errorf("the owner was told a cancelled stay has a balance outstanding (%d mails)", len(got))
	}
	if n := balanceNotices(t, ctx, tx, code); n != 0 {
		t.Errorf("%d pushes about a refused balance on a cancelled stay", n)
	}
	after := state(t, ctx, q, code)
	if after.BalanceChargeFailedAt.Valid {
		t.Error("a cancelled stay was flagged as having a refused balance")
	}
	if after.Status != booking.StatusCancelled {
		t.Errorf("status %q, want cancelled", after.Status)
	}
}
