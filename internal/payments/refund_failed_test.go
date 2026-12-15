package payments

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/email"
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

// guestMail counts every message queued to the guest's own address for one
// booking, whatever its template.
func guestMail(t *testing.T, ctx context.Context, tx pgx.Tx, code, to string) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM jobs
		WHERE kind = $1 AND payload->>'to' = $2 AND payload->'data'->>'Code' = $3`,
		email.JobKind, to, code).Scan(&n); err != nil {
		t.Fatalf("counting the guest's mail: %v", err)
	}
	return n
}

// A refund that comes back undelivered tells the inn — on its handsets and at
// the owner's address — and tells the guest nothing (decision #34). The
// refund_sent email queued when it went out, still waiting, is dropped rather
// than sent: the money is not on its way.
func TestAFailedRefundTellsTheOwnerAndNotTheGuest(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := QueueManualRefund(ctx, q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	announced := queuedMail(t, ctx, tx, email.RefundSent, made.Code)
	if len(announced) != 1 {
		t.Fatalf("%d refund emails, want the one queued when it was sent", len(announced))
	}
	before := guestMail(t, ctx, tx, made.Code, "ada@example.com")
	refundID, _ := gw.lastID()

	failure := RefundFailure{
		BookingCode: made.Code,
		RefundID:    refundID,
		EventID:     "evt_refund_failed_owner_" + made.Code,
		Reason:      "expired_or_canceled_card",
		OwnerEmail:  "owner@example.test",
	}
	if _, err := RecordRefundFailure(ctx, tx, failure); err != nil {
		t.Fatalf("recording the failure: %v", err)
	}
	if _, err := RecordRefundFailure(ctx, tx, failure); err != nil {
		t.Fatalf("the redelivery: %v", err)
	}

	owner := queuedMail(t, ctx, tx, email.OwnerRefundFailed, made.Code)
	if len(owner) != 1 {
		t.Fatalf("%d notices to the owner after a delivery and a redelivery, want 1", len(owner))
	}
	if to, _ := owner[0]["to"].(string); to != "owner@example.test" {
		t.Errorf("the notice went to %q, want the owner", to)
	}
	if got := field(t, owner[0], "Amount"); got != email.Money(2000) {
		t.Errorf("the notice names %s, want %s", got, email.Money(2000))
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d pushes, want 1", n)
	}
	if after := guestMail(t, ctx, tx, made.Code, "ada@example.com"); after != before {
		t.Errorf("the failure queued %d messages to the guest, want none", after-before)
	}

	// The refund_sent email, when the queue gets to it, is dropped.
	r, err := email.New(email.Brand{}, q)
	if err != nil {
		t.Fatalf("building the renderer: %v", err)
	}
	payload, err := json.Marshal(announced[0])
	if err != nil {
		t.Fatalf("encoding the envelope: %v", err)
	}
	sender := &outbox{}
	if err := r.Handler(sender)(ctx, payload); err != nil {
		t.Fatalf("handling the queued refund email: %v", err)
	}
	if len(sender.to) != 0 {
		t.Errorf("the refund email went to %v after the refund failed, want it dropped", sender.to)
	}
}

// With no owner address configured the push is all the inn gets, as for a
// refused balance.
func TestAFailedRefundWithNoOwnerAddressOnlyPushes(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := QueueManualRefund(ctx, q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	refundID, _ := gw.lastID()

	if _, err := RecordRefundFailure(ctx, tx, RefundFailure{
		BookingCode: made.Code, RefundID: refundID, EventID: "evt_rf_nobody_" + made.Code,
	}); err != nil {
		t.Fatalf("recording the failure: %v", err)
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 1 {
		t.Errorf("%d pushes, want 1", n)
	}
	if got := queuedMail(t, ctx, tx, email.OwnerRefundFailed, made.Code); len(got) != 0 {
		t.Errorf("%d owner emails with no owner address, want none", len(got))
	}
}

// outbox is an email.Sender that keeps what it was given.
type outbox struct{ to []string }

func (o *outbox) Send(_ context.Context, to string, _ email.Message) error {
	o.to = append(o.to, to)
	return nil
}

// A refund_sent email for a refund that is still fine goes out through the
// same real store: the check is about the failure, not about the store.
func TestARefundEmailForARefundStillSentGoesOut(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := QueueManualRefund(ctx, q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	runQueuedRefunds(t, ctx, tx, &refunder{}, made.Code)
	announced := queuedMail(t, ctx, tx, email.RefundSent, made.Code)
	if len(announced) != 1 {
		t.Fatalf("%d refund emails, want 1", len(announced))
	}

	r, err := email.New(email.Brand{}, q)
	if err != nil {
		t.Fatalf("building the renderer: %v", err)
	}
	payload, _ := json.Marshal(announced[0])
	sender := &outbox{}
	if err := r.Handler(sender)(ctx, payload); err != nil {
		t.Fatalf("handling: %v", err)
	}
	if len(sender.to) != 1 || sender.to[0] != "ada@example.com" {
		t.Errorf("sent to %v, want the guest once", sender.to)
	}
}

// The refund job running again after its refund failed — the runner never saw
// the job finish, and the processor's idempotency hands back the same refund —
// must not write that refund down as sent a second time. It used to: the
// ledger's unique key is the id and the status, so a succeeded row went in
// beside the failed one, the console counted money as returned that never
// arrived, and the guest was queued another "a refund is on its way".
func TestARefundThatFailedIsNotRecordedAgainByARetry(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := QueueManualRefund(ctx, q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	refundID, _ := gw.lastID()

	if _, err := RecordRefundFailure(ctx, tx, RefundFailure{
		BookingCode: made.Code, RefundID: refundID, EventID: "evt_rf_retry_" + made.Code,
	}); err != nil {
		t.Fatalf("recording the failure: %v", err)
	}

	// The same job, again, and then finished.
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	if _, err := tx.Exec(ctx, "DELETE FROM jobs WHERE kind = $1 AND payload->>'code' = $2",
		RefundJobKind, made.Code); err != nil {
		t.Fatalf("clearing the finished job: %v", err)
	}

	if total := refundedTotal(t, ctx, tx, made.Code); total != 0 {
		t.Errorf("the ledger counts %d as returned after the only refund failed, want 0", total)
	}
	if left, _ := Refundable(ctx, q, made.Code); left != made.Quote.DepositCents {
		t.Errorf("refundable %d, want the whole %d still to send back", left, made.Quote.DepositCents)
	}
	if got := queuedMail(t, ctx, tx, email.RefundSent, made.Code); len(got) != 1 {
		t.Errorf("%d refund emails, want only the first (which is dropped at send)", len(got))
	}
}
