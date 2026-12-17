package payments

import (
	"context"
	"testing"

	"bealhouse/internal/email"
)

// hooked is offSession with something that happens while the processor is
// being asked — the guest's cancellation landing in the seconds the T-7 job
// spends on the network.
type hooked struct {
	offSession
	during func(code string)
}

func (h *hooked) ChargeOffSession(ctx context.Context, in OffSessionRequest) (Intent, error) {
	if h.during != nil {
		h.during(in.BookingCode)
	}
	return h.offSession.ChargeOffSession(ctx, in)
}

// ADV-HOOK-1 (and ADV-PAY-1's decline half). A guest who cancels while the T-7
// job is asking their bank for the balance, and whose bank then says no, has
// cancelled: the stay is off and its refund already queued. They must not then
// be told their balance was refused and asked to ring and pay it, and the inn
// must not be told there is money outstanding on a stay nobody is coming to.
func TestADeclineOnAStayCancelledMeanwhileFlagsNothing(t *testing.T) {
	ctx, q, tx := setup(t)
	code, _, _ := dueForCharge(t, ctx, tx)

	gw := &hooked{offSession: offSession{decline: true, declined: "pi_declined_" + code}}
	gw.during = func(c string) {
		if c != code {
			return
		}
		if _, err := Cancel(ctx, tx, code, day(0)); err != nil {
			t.Fatalf("cancelling while the charge is in flight: %v", err)
		}
	}

	if _, err := chargeBalances(ctx, q, tx, gw, day(0), "owner@example.com"); err != nil {
		t.Fatalf("charging: %v", err)
	}
	if len(gw.seen) != 1 {
		t.Fatalf("%d charges attempted, want 1", len(gw.seen))
	}

	after := state(t, ctx, q, code)
	if after.Status != "cancelled" {
		t.Fatalf("status %q, want the guest's cancellation to stand", after.Status)
	}
	if after.BalanceChargeFailedAt.Valid {
		t.Error("a cancelled stay was flagged as a refused balance")
	}
	if got := queuedMail(t, ctx, tx, email.BalanceFailed, code); len(got) != 0 {
		t.Errorf("%d guests told to pay the balance of a stay they had cancelled", len(got))
	}
	if got := queuedMail(t, ctx, tx, email.OwnerBalanceFailed, code); len(got) != 0 {
		t.Errorf("%d owner notices of an outstanding balance on a cancelled stay", len(got))
	}
	if n := balanceNotices(t, ctx, tx, code); n != 0 {
		t.Errorf("%d balance-refused notices to the inn for a cancelled stay", n)
	}

	// The attempt is still in the ledger: it happened.
	var attempts int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM payments p JOIN bookings b ON b.id = p.booking_id
		 WHERE b.code = $1 AND p.status = 'failed'`, code,
	).Scan(&attempts); err != nil {
		t.Fatalf("reading the ledger: %v", err)
	}
	if attempts != 1 {
		t.Errorf("%d failed attempts recorded, want 1", attempts)
	}
}
