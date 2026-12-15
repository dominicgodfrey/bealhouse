package payments

import "testing"

// ADV-HOOK-2. Money that lands on a stay already cancelled goes back whole, and
// to the card that paid it — not to whichever payment the ledger lists first.
// The case is the T-7 charge racing a late cancellation, or a pay link the
// guest still had open when they cancelled: a late cancellation keeps the
// deposit, so the deposit intent still has money on it, and filling the
// refund in ledger order sent the balance back against the deposit's card.
func TestMoneyLandingOnACancelledStayGoesBackToTheCardThatPaidIt(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	// Late: decision #9 keeps the deposit, so nothing is queued by the
	// cancellation itself and the deposit's intent is left whole.
	got, err := Cancel(ctx, tx, made.Code, day(stayStart-3))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if got.RefundCents != 0 {
		t.Fatalf("a late cancellation refunded %d; this test needs the deposit kept", got.RefundCents)
	}

	balance := Charge{
		BookingCode: made.Code,
		StripeID:    "pi_balance_" + made.Code,
		Kind:        KindBalance,
		AmountCents: made.Quote.BalanceCents,
	}
	if res, err := RecordCharge(ctx, tx, balance); err != nil || res.Outcome != RefundDue {
		t.Fatalf("recording the balance: %+v, %v; want %s", res, err, RefundDue)
	}

	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)

	var sent int64
	for _, r := range gw.seen {
		if r.IntentID != balance.StripeID {
			t.Errorf("refunded %d against %s, want it against the balance %s that just landed",
				r.AmountCents, r.IntentID, balance.StripeID)
		}
		sent += r.AmountCents
	}
	if sent != balance.AmountCents {
		t.Errorf("%d went back, want the whole %d balance", sent, balance.AmountCents)
	}
}
