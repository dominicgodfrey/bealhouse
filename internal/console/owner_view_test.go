package console_test

import (
	"context"
	"errors"
	"testing"

	"bealhouse/internal/console"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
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

// "Send this back" pressed again because the answer to the first press never
// reached the phone — a dropped signal, a tab woken from sleep — must not send
// the money twice. The console names the refund before it sends it, and the
// second arrival of the same name is the same refund (P3-OWNER-2).
func TestAManualRefundSentTwiceUnderOneNameIsQueuedOnce(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	made := websiteStay(t, tx)

	if err := o.RefundOnce(ctx, made.Code, 2000, "a1b2c3d4-retry"); err != nil {
		t.Fatalf("refunding $20: %v", err)
	}
	if err := o.RefundOnce(ctx, made.Code, 2000, "a1b2c3d4-retry"); err != nil {
		t.Fatalf("the same refund again: %v, want it taken as already done", err)
	}
	if got := queuedRefundAmounts(t, tx, made.Code); len(got) != 1 || got[0] != 2000 {
		t.Errorf("queued %v, want the one $20 refund", got)
	}

	// The job has run and been deleted: the name is on the ledger now.
	if _, err := tx.Exec(ctx, "DELETE FROM jobs WHERE kind = $1 AND payload->>'code' = $2",
		payments.RefundJobKind, made.Code); err != nil {
		t.Fatalf("clearing the queue: %v", err)
	}
	if _, err := payments.RecordRefund(ctx, tx, payments.Charge{
		BookingCode:   made.Code,
		StripeID:      "re_" + made.Code,
		Kind:          payments.KindRefund,
		AmountCents:   2000,
		RefundOf:      "pi_deposit_" + made.Code,
		RefundRequest: "named-a1b2c3d4-retry",
	}); err != nil {
		t.Fatalf("recording the refund as sent: %v", err)
	}
	if err := o.RefundOnce(ctx, made.Code, 2000, "a1b2c3d4-retry"); err != nil {
		t.Fatalf("the same refund after it was sent: %v", err)
	}
	if got := queuedRefundAmounts(t, tx, made.Code); len(got) != 0 {
		t.Errorf("queued %v after the refund was already sent, want nothing", got)
	}

	// A different name is a different refund.
	if err := o.RefundOnce(ctx, made.Code, 1000, "e5f6a7b8-other"); err != nil {
		t.Fatalf("a second, separate refund: %v", err)
	}
	if got := queuedRefundAmounts(t, tx, made.Code); len(got) != 1 || got[0] != 1000 {
		t.Errorf("queued %v, want the second $10 refund", got)
	}

	var bad console.BadRequest
	if err := o.RefundOnce(ctx, made.Code, 1000, "no spaces; or $"); !errors.As(err, &bad) {
		t.Errorf("a malformed name: err = %v, want a BadRequest", err)
	}
}
