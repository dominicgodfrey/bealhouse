package gateway

import (
	"context"
	"errors"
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
	return stripeSaying(t, http.StatusOK, body)
}

func stripeSaying(t *testing.T, status int, body string) *Stripe {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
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

// A refund that was refused may be asked for again as a smaller one. One that
// may have been made must not be, so only Stripe's own no counts as refused.
func TestOnlyARefundStripeSaidNoToIsRefused(t *testing.T) {
	const tooMuch = `{"error":{"type":"invalid_request_error","message":"Refund amount is greater than unrefunded amount on charge"}}`
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"more than is left", 400, tooMuch, true},
		{"valid and still refused", 402, tooMuch, true},
		{"the same request still running", 409, `{"error":{"type":"invalid_request_error","code":"idempotency_key_in_use"}}`, false},
		{"the key belongs to another request", 400, `{"error":{"type":"idempotency_error"}}`, false},
		{"a key that may not refund", 403, `{"error":{"type":"invalid_request_error"}}`, false},
		{"Stripe's own trouble", 500, `{"error":{"type":"api_error"}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := stripeSaying(t, c.status, c.body)
			_, err := s.Refund(context.Background(), payments.RefundRequest{
				BookingCode: "BH-ABC123", Request: "r", IntentID: "pi_x", AmountCents: 1000,
			})
			if err == nil {
				t.Fatal("a refund that was not made came back as sent")
			}
			if got := errors.Is(err, payments.ErrRefundRefused); got != c.want {
				t.Errorf("refused: %v, want %v (%v)", got, c.want, err)
			}
		})
	}
}
