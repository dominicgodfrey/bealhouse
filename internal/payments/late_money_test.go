package payments

import (
	"fmt"
	"testing"

	"bealhouse/internal/email"
)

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

// BD-1. A bank debit settles over days and the charge's idempotency key lasts
// about one, so a stay still settling must drop out of the scan. Otherwise a
// later scan, after the key lapsed, would start a second debit for the same
// balance.
func TestABalanceStillSettlingIsNotChargedAgain(t *testing.T) {
	ctx, q, tx := setup(t)
	code, _, _ := dueForCharge(t, ctx, tx)

	settling := &offSession{err: fmt.Errorf("%w: processing on pi_settling", ErrProcessing)}
	if _, err := chargeBalances(ctx, q, tx, settling, day(0), "owner@example.com"); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	calls := len(settling.seen)

	if _, err := chargeBalances(ctx, q, tx, settling, day(2), "owner@example.com"); err != nil {
		t.Fatalf("a later scan: %v", err)
	}
	if len(settling.seen) != calls {
		t.Errorf("a later scan charged %s again while its first debit was still settling", code)
	}
}
