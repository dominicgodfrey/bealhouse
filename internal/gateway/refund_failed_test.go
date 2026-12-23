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

// A refund made by hand in the dashboard carries no booking: the payment it was
// taken from is what says whose it is. One that names no payment either is
// somebody else's.
func TestARefundThisSiteDidNotMakeNamesItsPayment(t *testing.T) {
	body := event("evt_rf_2", "refund.failed", failedRefund(""))
	got, err := ParseWebhook(body, sign(t, body, testSecret, time.Now()), testSecret)
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if out := got.RefundFailure.Outside; got.Action != RefundFailed || out == nil ||
		out.IntentID != "pi_test_1" || out.RefundID != "re_test_1" || out.AmountCents != 21049 {
		t.Errorf("got %+v, want a failed refund of pi_test_1", got)
	}

	stranger := failedRefund("")
	delete(stranger, "payment_intent")
	body = event("evt_rf_3", "refund.failed", stranger)
	if _, err := ParseWebhook(body, sign(t, body, testSecret, time.Now()), testSecret); !errors.Is(err, ErrNotOurs) {
		t.Errorf("err = %v, want ErrNotOurs", err)
	}
}

// What each report about a refund asks for. This site's own refund is written
// down by the job that made it, and Stripe updates a refund for reasons that
// move no money (a bank's reference number arriving), so most are ignored.
func TestWhichRefundReportsMatter(t *testing.T) {
	for _, c := range []struct {
		event, status, code string
		want                Action
	}{
		{"refund.created", "pending", "BH-ABC123", Ignored},
		{"refund.created", "succeeded", "", RefundMade},
		{"refund.created", "canceled", "", RefundFailed},
		{"refund.updated", "succeeded", "BH-ABC123", Ignored},
		{"refund.updated", "pending", "", Ignored},
		{"refund.updated", "canceled", "BH-ABC123", RefundFailed},
		{"refund.updated", "failed", "BH-ABC123", RefundFailed},
		{"refund.updated", "canceled", "", RefundFailed},
		{"refund.failed", "failed", "BH-ABC123", RefundFailed},
	} {
		refund := failedRefund(c.code)
		refund["status"] = c.status
		body := event("evt_x", c.event, refund)
		got, err := ParseWebhook(body, sign(t, body, testSecret, time.Now()), testSecret)
		if err != nil || got.Action != c.want {
			t.Errorf("%s %s for %q: %q, %v; want %q", c.event, c.status, c.code, got.Action, err, c.want)
		}
		if got.Action == RefundFailed && got.RefundFailure.Canceled != (c.status == "canceled") {
			t.Errorf("%s %s: canceled = %v", c.event, c.status, got.RefundFailure.Canceled)
		}
	}
}
