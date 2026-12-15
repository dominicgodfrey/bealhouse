package gateway

import (
	"errors"
	"testing"
	"time"
)

// failedRefund is a refund the card network sent back, as Stripe reports it.
func failedRefund(code string) map[string]any {
	refund := map[string]any{
		"id":             "re_test_1",
		"object":         "refund",
		"amount":         21049,
		"currency":       "usd",
		"payment_intent": "pi_test_1",
		"status":         "failed",
		"failure_reason": "expired_or_canceled_card",
	}
	if code != "" {
		refund["metadata"] = map[string]string{metadataBookingCode: code}
	}
	return refund
}

// A refund can fail days after Stripe accepted it — the card was closed, the
// bank sent it back — and the money returns to the inn's balance rather than
// the guest's card. Ignoring the event left the ledger saying the guest had
// been paid back and nobody anywhere knowing they had not (ADV-REFUND-2).
func TestAFailedRefundIsReportedRatherThanIgnored(t *testing.T) {
	body := event("evt_rf_1", "refund.failed", failedRefund("BH-ABC123"))

	got, err := ParseWebhook(body, sign(t, body, testSecret, time.Now()), testSecret)
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if got.Action != RefundFailed {
		t.Fatalf("action %q, want %q", got.Action, RefundFailed)
	}
	r := got.RefundFailure
	if r.BookingCode != "BH-ABC123" || r.RefundID != "re_test_1" || r.EventID != "evt_rf_1" {
		t.Errorf("failure %+v, want booking BH-ABC123, refund re_test_1, event evt_rf_1", r)
	}
	if r.Reason != "expired_or_canceled_card" {
		t.Errorf("reason %q", r.Reason)
	}
}

// A refund made by hand in the dashboard carries no booking, and is somebody
// else's to chase.
func TestAFailedRefundThisSiteDidNotMakeIsNotOurs(t *testing.T) {
	body := event("evt_rf_2", "refund.failed", failedRefund(""))

	_, err := ParseWebhook(body, sign(t, body, testSecret, time.Now()), testSecret)
	if !errors.Is(err, ErrNotOurs) {
		t.Fatalf("err = %v, want ErrNotOurs", err)
	}
}
