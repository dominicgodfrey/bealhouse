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
// Whether Stripe names the reason with a code or only with the field.
func TestAnAddressStripeRefusesDoesNotStopThePayment(t *testing.T) {
	for name, refusal := range map[string]string{
		"with a code":     `"code":"email_invalid",`,
		"with none given": "",
	} {
		t.Run(name, func(t *testing.T) { opensWithoutTheAddress(t, refusal) })
	}
}

func opensWithoutTheAddress(t *testing.T, code string) {
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		_ = r.ParseForm()
		field := "email"
		if r.URL.Path != "/v1/customers" {
			field = "receipt_email"
		}
		switch {
		case r.PostForm.Get(field) != "":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error",` + code + `
				"message":"Invalid email address: jörg@example.de","param":"` + field + `"}}`))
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
