package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/payments"
)

// stripeAnswering is the adapter talking to a local stand-in for Stripe that
// answers every request with one body.
func stripeAnswering(t *testing.T, body string) *Stripe {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	retries := int64(0)
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL:               stripe.String(srv.URL),
		MaxNetworkRetries: &retries,
	})
	return &Stripe{client: stripe.NewClient("sk_test_local", stripe.WithBackends(backends))}
}

// A refund Stripe answers as already failed moved no money. Recording it as
// sent would tell the ledger the guest was paid back (ADV-REFUND-2).
func TestARefundStripeAnswersAsFailedIsNotSent(t *testing.T) {
	s := stripeAnswering(t, `{"id":"re_x","object":"refund","amount":1000,"status":"failed","failure_reason":"unknown"}`)

	id, err := s.Refund(context.Background(), payments.RefundRequest{
		BookingCode: "BH-ABC123", Request: "r", IntentID: "pi_x", AmountCents: 1000,
	})
	if err == nil {
		t.Fatalf("a failed refund came back as sent, id %q", id)
	}
}

// ...where a pending one is money on its way, and is.
func TestAPendingRefundIsSent(t *testing.T) {
	s := stripeAnswering(t, `{"id":"re_y","object":"refund","amount":1000,"status":"pending"}`)

	id, err := s.Refund(context.Background(), payments.RefundRequest{
		BookingCode: "BH-ABC123", Request: "r", IntentID: "pi_y", AmountCents: 1000,
	})
	if err != nil || id != "re_y" {
		t.Fatalf("pending refund: id %q, err %v", id, err)
	}
}
