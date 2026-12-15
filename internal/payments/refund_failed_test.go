package payments

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/push"
)

// failedRefundNotices counts the pushes telling the inn a refund came back.
func failedRefundNotices(t *testing.T, ctx context.Context, tx pgx.Tx, code string) int {
	t.Helper()

	var n int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'tag' = $2",
		push.JobKind, code+"-refund-failed",
	).Scan(&n); err != nil {
		t.Fatalf("counting pushes: %v", err)
	}
	return n
}

// A refund Stripe accepted and then could not deliver. The ledger stops
// counting it as returned — so the console shows the money as still to send
// back — and the inn is told, because the guest was told it was on its way
// and it is not (ADV-REFUND-2).
func TestARefundThatFailsIsNoLongerCountedAsReturned(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	got, err := Cancel(ctx, tx, made.Code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	gw := &refunder{}
	if err := Refund(ctx, tx, gw, made.Code, "cancel", got.RefundCents); err != nil {
		t.Fatalf("refunding: %v", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM jobs WHERE kind = $1 AND payload->>'code' = $2",
		RefundJobKind, made.Code); err != nil {
		t.Fatalf("clearing the finished job: %v", err)
	}
	if left, _ := Refundable(ctx, q, made.Code); left != made.Quote.DepositCents-got.RefundCents {
		t.Fatalf("refundable %d before the failure, want %d", left, made.Quote.DepositCents-got.RefundCents)
	}
	refundID, _ := gw.lastID()

	failure := RefundFailure{
		BookingCode: made.Code,
		RefundID:    refundID,
		EventID:     "evt_refund_failed_" + made.Code,
		Reason:      "expired_or_canceled_card",
	}
	res, err := RecordRefundFailure(ctx, tx, failure)
	if err != nil {
		t.Fatalf("recording the failure: %v", err)
	}
	if res.Outcome != RefundReturned || res.RefundCents != got.RefundCents {
		t.Errorf("result %+v, want %q for %d", res, RefundReturned, got.RefundCents)
	}

	if left, _ := Refundable(ctx, q, made.Code); left != made.Quote.DepositCents {
		t.Errorf("refundable %d after the refund failed, want the whole %d again", left, made.Quote.DepositCents)
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d pushes about the failed refund, want 1", n)
	}

	// Stripe delivers at least once.
	if res, err := RecordRefundFailure(ctx, tx, failure); err != nil || res.Outcome != AlreadyApplied {
		t.Errorf("redelivery: %+v, %v; want already applied", res, err)
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d pushes after a redelivery, want 1", n)
	}
}

// The event can arrive before the job has written the refund down. Answering
// an error makes Stripe deliver it again later, when the row is there; marking
// it handled now would lose it.
func TestAFailureForARefundNotYetRecordedIsRetried(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	_, err := RecordRefundFailure(ctx, tx, RefundFailure{
		BookingCode: made.Code,
		RefundID:    "re_not_yet_recorded",
		EventID:     "evt_early_" + made.Code,
	})
	if !errors.Is(err, ErrRefundNotRecorded) {
		t.Fatalf("err = %v, want ErrRefundNotRecorded", err)
	}
}
