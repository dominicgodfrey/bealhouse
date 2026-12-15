package gateway

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"bealhouse/internal/payments"
)

// intentAnswering is the adapter talking to a stand-in for Stripe that answers
// every request with one PaymentIntent in the given status, as an off-session
// create-and-confirm does.
func intentAnswering(t *testing.T, status string) *Stripe {
	t.Helper()
	return stripeAnswering(t, fmt.Sprintf(`{"id":"pi_offsession","object":"payment_intent","amount":21700,"amount_received":0,"currency":"usd","status":%q}`, status))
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

	_, err := intentAnswering(t, "processing").ChargeOffSession(context.Background(), req)
	if !errors.Is(err, payments.ErrProcessing) {
		t.Errorf("a processing charge came back as %v, want ErrProcessing", err)
	}

	// One that needs the guest is a refusal: nobody is there to act on it, and
	// the refused-balance path is what gets them a link to pay by.
	for _, status := range []string{"requires_action", "requires_payment_method", "canceled"} {
		_, err := intentAnswering(t, status).ChargeOffSession(context.Background(), req)
		if d, ok := payments.IsDeclined(err); !ok || d.IntentID != "pi_offsession" {
			t.Errorf("a %s charge came back as %v, want a decline naming the intent", status, err)
		}
	}

	if got, err := intentAnswering(t, "succeeded").ChargeOffSession(context.Background(), req); err != nil || got.ID != "pi_offsession" {
		t.Errorf("a succeeded charge came back as %+v, %v", got, err)
	}
}
