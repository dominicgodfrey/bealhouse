package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/payments"
)

// A real address Stripe turns away ("jörg@example.de") is no reason to leave a
// guest with a held room they cannot pay for. The payment is opened without it.
func TestAnAddressStripeRefusesDoesNotStopThePayment(t *testing.T) {
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		_ = r.ParseForm()
		switch {
		case r.PostForm.Get("email") != "" || r.PostForm.Get("receipt_email") != "":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","code":"email_invalid",
				"message":"Invalid email address: jörg@example.de","param":"email"}}`))
		case r.URL.Path == "/v1/customers":
			_, _ = w.Write([]byte(`{"id":"cus_x","object":"customer"}`))
		default:
			_, _ = w.Write([]byte(`{"id":"pi_x","object":"payment_intent","client_secret":"pi_x_secret",
				"customer":"cus_x"}`))
		}
	}))
	t.Cleanup(srv.Close)
	retries := int64(0)
	s := &Stripe{client: stripe.NewClient("sk_test_local", stripe.WithBackends(
		stripe.NewBackendsWithConfig(&stripe.BackendConfig{
			URL: stripe.String(srv.URL), MaxNetworkRetries: &retries,
		})))}

	for name, saveCard := range map[string]bool{"deposit": true, "whole stay": false} {
		keys = nil
		got, err := s.CreateIntent(context.Background(), payments.IntentRequest{
			BookingCode: "BH-ABC123", AmountCents: 16275, Kind: payments.KindDeposit,
			GuestEmail: "jörg@example.de", GuestName: "Jörg", SaveCard: saveCard,
		})
		if err != nil || got.ID != "pi_x" {
			t.Fatalf("%s: opened %q, %v", name, got.ID, err)
		}
		seen := map[string]bool{}
		for _, k := range keys {
			if k == "" || seen[k] {
				t.Errorf("%s: a changed request went under a key Stripe has seen: %v", name, keys)
			}
			seen[k] = true
		}
	}
}
