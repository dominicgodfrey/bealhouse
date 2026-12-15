package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
