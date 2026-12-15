package payments

import (
	"context"
	"fmt"
	"testing"

	"bealhouse/internal/email"
)

// cancelsFirst is a processor that declines the T-7 charge — after the guest
// has cancelled the stay in the seconds the call was in flight. The scan read
// the stay as confirmed and due; by the time the card says no, it is not.
type cancelsFirst struct {
	offSession
	cancel func()
}

func (c *cancelsFirst) ChargeOffSession(ctx context.Context, in OffSessionRequest) (Intent, error) {
	c.cancel()
	return c.offSession.ChargeOffSession(ctx, in)
}

// ADV-HOOK-1. A guest who cancels while their balance charge is being refused
// has no balance outstanding: the stay is off and its refund already queued.
// Telling them their card was refused, and the inn that money is outstanding,
// is the opposite of what is true — and the guest is invited to pay for a stay
// they just cancelled.
func TestADeclineThatLandsAfterTheGuestCancelledTellsNobodyTheBalanceIsOwed(t *testing.T) {
	ctx, q, tx := setup(t)
	code, _, _ := dueForCharge(t, ctx, tx)

	gw := &cancelsFirst{
		offSession: offSession{decline: true, declined: "pi_declined_" + code},
		cancel: func() {
			if _, err := Cancel(ctx, tx, code, day(stayStart-30)); err != nil {
				t.Fatalf("cancelling: %v", err)
			}
		},
	}
	if _, err := chargeBalances(ctx, q, tx, gw, day(0), "owner@example.com"); err != nil {
		t.Fatalf("charging: %v", err)
	}
	if len(gw.seen) != 1 {
		t.Fatalf("%d charges attempted, want 1", len(gw.seen))
	}

	if got := queuedMail(t, ctx, tx, email.BalanceFailed, code); len(got) != 0 {
		t.Errorf("%d 'your balance was refused' messages queued for a cancelled stay", len(got))
	}
	if got := queuedMail(t, ctx, tx, email.OwnerBalanceFailed, code); len(got) != 0 {
		t.Errorf("%d owner notices of an outstanding balance on a cancelled stay", len(got))
	}
	if n := balanceNotices(t, ctx, tx, code); n != 0 {
		t.Errorf("%d 'Balance refused' pushes for a cancelled stay", n)
	}
	if after := state(t, ctx, q, code); after.BalanceChargeFailedAt.Valid {
		t.Error("a cancelled stay is flagged as having a refused balance")
	}
}

// ADV-HOOK-3, this side of the adapter. A balance the processor accepted and
// has not settled is neither collected nor refused: nothing goes in the ledger,
// the guest is not told their card failed, and the job does not fail. The
// webhook records it when it lands.
func TestABalanceStillSettlingIsNeitherCollectedNorRefused(t *testing.T) {
	ctx, q, tx := setup(t)
	code, _, _ := dueForCharge(t, ctx, tx)
	before := state(t, ctx, q, code)

	gw := &offSession{err: fmt.Errorf("%w: processing on pi_settling", ErrProcessing)}
	collected, err := chargeBalances(ctx, q, tx, gw, day(0), "owner@example.com")
	if err != nil {
		t.Fatalf("a settling charge failed the job: %v", err)
	}
	if collected != 0 {
		t.Errorf("%d counted as collected", collected)
	}

	after := state(t, ctx, q, code)
	if after.AmountPaidCents != before.AmountPaidCents {
		t.Errorf("gross went from %d to %d on money that has not arrived", before.AmountPaidCents, after.AmountPaidCents)
	}
	if after.BalanceChargeFailedAt.Valid {
		t.Error("a settling charge flagged the stay as refused")
	}
	if got := queuedMail(t, ctx, tx, email.BalanceFailed, code); len(got) != 0 {
		t.Errorf("%d refusal notices for a charge that has not failed", len(got))
	}
}
