package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/payments"
)

// stripeAnswering is a Stripe client whose API answers every request with one
// PaymentIntent in the given status, as an off-session create-and-confirm does.
func stripeAnswering(t *testing.T, status string) *Stripe {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"pi_offsession","object":"payment_intent","amount":21700,"amount_received":0,"currency":"usd","status":%q}`, status)
	}))
	t.Cleanup(srv.Close)

	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		URL:               stripe.String(srv.URL),
		MaxNetworkRetries: stripe.Int64(0),
	})
	return &Stripe{client: stripe.NewClient("sk_test_x", stripe.WithBackends(&stripe.Backends{API: backend}))}
}

// ADV-HOOK-3. An off-session charge comes back without an error and still not
// paid when the saved method settles later — a bank debit through the Payment
// Element's automatic methods is "processing" for days. The adapter handed it
// back as an ordinary intent, and chargeOne recorded the balance as collected:
// a debit that then failed left a stay marked paid in full that never was.
func TestAnOffSessionChargeThatHasNotSettledIsNotReportedAsTaken(t *testing.T) {
	req := payments.OffSessionRequest{
		BookingCode: "BH-TEST22", AmountCents: 21700, CustomerID: "cus_x", PaymentMethodID: "pm_x",
	}

	_, err := stripeAnswering(t, "processing").ChargeOffSession(context.Background(), req)
	if !errors.Is(err, payments.ErrProcessing) {
		t.Errorf("a processing charge came back as %v, want ErrProcessing", err)
	}

	// One that needs the guest is a refusal: nobody is there to act on it, and
	// the refused-balance path is what gets them a link to pay by.
	for _, status := range []string{"requires_action", "requires_payment_method", "canceled"} {
		_, err := stripeAnswering(t, status).ChargeOffSession(context.Background(), req)
		if d, ok := payments.IsDeclined(err); !ok || d.IntentID != "pi_offsession" {
			t.Errorf("a %s charge came back as %v, want a decline naming the intent", status, err)
		}
	}

	if got, err := stripeAnswering(t, "succeeded").ChargeOffSession(context.Background(), req); err != nil || got.ID != "pi_offsession" {
		t.Errorf("a succeeded charge came back as %+v, %v", got, err)
	}
}
