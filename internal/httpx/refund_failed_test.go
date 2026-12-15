package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"bealhouse/internal/email"
	"bealhouse/internal/payments"
)

// A refund.failed delivery for a refund the inn sent takes it off the money
// returned, through the signed webhook (ADV-REFUND-2). Before it is on the
// ledger the delivery is answered 500, so Stripe brings it back.
func TestAFailedRefundDeliveryPutsTheMoneyBackToRefund(t *testing.T) {
	ctx, tx, q, made, _ := manageable(t)

	refund := map[string]any{
		"id":             "re_hook_" + made.Code,
		"object":         "refund",
		"amount":         1000,
		"currency":       "usd",
		"payment_intent": "pi_manage_" + made.Code,
		"status":         "failed",
		"failure_reason": "expired_or_canceled_card",
		"metadata":       map[string]string{"booking_code": made.Code},
	}

	early := httptest.NewRecorder()
	stripeWebhook(tx, hookSecret, letterhead{})(early, signedEvent(t, "evt_rf_"+made.Code, "refund.failed", refund))
	if early.Code != http.StatusInternalServerError {
		t.Fatalf("a failure for a refund not yet recorded answered %d, want 500 so it is redelivered", early.Code)
	}

	if _, err := payments.RecordRefund(ctx, tx, payments.Charge{
		BookingCode:   made.Code,
		StripeID:      "re_hook_" + made.Code,
		Kind:          payments.KindRefund,
		AmountCents:   1000,
		RefundOf:      "pi_manage_" + made.Code,
		RefundRequest: "goodwill",
	}); err != nil {
		t.Fatalf("recording the refund: %v", err)
	}
	before, _ := payments.Refundable(ctx, q, made.Code)

	rec := httptest.NewRecorder()
	stripeWebhook(tx, hookSecret, letterhead{})(rec, signedEvent(t, "evt_rf_"+made.Code, "refund.failed", refund))
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d: %s", rec.Code, rec.Body)
	}
	if after, _ := payments.Refundable(ctx, q, made.Code); after != before+1000 {
		t.Errorf("refundable %d after the refund failed, want %d", after, before+1000)
	}
}

// The webhook hands the owner's address to the failure, so the inn hears at
// its address as well as on its handsets; the guest is sent nothing.
func TestAFailedRefundDeliveryEmailsTheOwnerOnly(t *testing.T) {
	ctx, tx, _, made, _ := manageable(t)

	if _, err := payments.RecordRefund(ctx, tx, payments.Charge{
		BookingCode:   made.Code,
		StripeID:      "re_owner_" + made.Code,
		Kind:          payments.KindRefund,
		AmountCents:   1000,
		RefundOf:      "pi_manage_" + made.Code,
		RefundRequest: "goodwill",
	}); err != nil {
		t.Fatalf("recording the refund: %v", err)
	}

	refund := map[string]any{
		"id":             "re_owner_" + made.Code,
		"object":         "refund",
		"amount":         1000,
		"currency":       "usd",
		"payment_intent": "pi_manage_" + made.Code,
		"status":         "failed",
		"failure_reason": "expired_or_canceled_card",
		"metadata":       map[string]string{"booking_code": made.Code},
	}
	rec := httptest.NewRecorder()
	stripeWebhook(tx, hookSecret, letterhead{ownerEmail: "owner@example.test"})(
		rec, signedEvent(t, "evt_rf_owner_"+made.Code, "refund.failed", refund))
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d: %s", rec.Code, rec.Body)
	}

	rows, err := tx.Query(ctx, `
		SELECT payload->>'to', payload->>'template' FROM jobs
		WHERE kind = $1 AND payload->'data'->>'Code' = $2`, email.JobKind, made.Code)
	if err != nil {
		t.Fatalf("reading the queued mail: %v", err)
	}
	defer rows.Close()
	var owner int
	for rows.Next() {
		var to, template string
		if err := rows.Scan(&to, &template); err != nil {
			t.Fatalf("scanning: %v", err)
		}
		if template == email.OwnerRefundFailed {
			owner++
			if to != "owner@example.test" {
				t.Errorf("the notice went to %q, want the owner", to)
			}
		}
		if template == email.RefundSent {
			t.Errorf("a refund email to %q for a refund that failed", to)
		}
	}
	if owner != 1 {
		t.Errorf("%d notices to the owner, want 1", owner)
	}
}
