//go:build stripemock

package gateway

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/payments"
)

// Every request this server makes to Stripe, sent by the real adapter to
// stripe-mock, which validates each one against Stripe's own OpenAPI spec.
//
// stripe-mock answers with fixtures, so nothing here asserts what Stripe would
// decide — a decline, a 3-D Secure challenge — only that Stripe would accept
// the request at all. A parameter it rejects is a request the live API would
// reject too, and a payment path that fails in production on its first use.
// Run it with:
//
//	docker run -d -p 12111:12111 stripe/stripe-mock:v0.205.0
//	go test -tags stripemock ./internal/gateway/
//
// **The tag is pinned, and to a dahlia spec**, because stripe-go v86 pins
// 2026-07-29.dahlia and stripe-mock validates against whichever API version it
// was built with. v0.205.0 carries 2026-08-26.dahlia, the nearest published,
// and versions within one major only add. `latest` is already on endive, which
// no longer takes payment_method_types when a payment is created — that is
// what the keyed-in card sends, so it fails there, correctly for endive and
// wrongly for the version this server pins. Move the tag when the SDK moves.
//
// STRIPE_MOCK_URL points it somewhere else. What only a real Stripe account
// can answer is in scripts/stripe-test-mode.sh.

// mockURL is where stripe-mock is listening.
func mockURL() string {
	if u := os.Getenv("STRIPE_MOCK_URL"); u != "" {
		return u
	}
	return "http://localhost:12111"
}

// sent is one request as it left the adapter.
type sent struct {
	Method, Path   string
	IdempotencyKey string
	Version        string
}

// recordingTransport notes every request before passing it on, so a test can
// assert the adapter really went to stripe-mock, and with which key.
type recordingTransport struct {
	mu   sync.Mutex
	reqs []sent
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, sent{
		Method:         req.Method,
		Path:           req.URL.Path,
		IdempotencyKey: req.Header.Get("Idempotency-Key"),
		Version:        req.Header.Get("Stripe-Version"),
	})
	r.mu.Unlock()
	return http.DefaultTransport.RoundTrip(req)
}

func (r *recordingTransport) all() []sent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sent(nil), r.reqs...)
}

// againstMock is the production adapter with only its base URL changed.
func againstMock(t *testing.T) (*Stripe, *recordingTransport) {
	t.Helper()

	probe, err := http.Get(mockURL())
	if err != nil {
		t.Fatalf("stripe-mock is not reachable at %s (%v); start it with "+
			"`docker run -d -p 12111:12111 stripe/stripe-mock`", mockURL(), err)
	}
	_ = probe.Body.Close()
	if probe.Header.Get("Stripe-Mock-Version") == "" {
		t.Fatalf("%s answered, but not as stripe-mock", mockURL())
	}

	rec := &recordingTransport{}
	retries := int64(0)
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL:               stripe.String(mockURL()),
		HTTPClient:        &http.Client{Transport: rec},
		MaxNetworkRetries: &retries,
	})
	return &Stripe{client: stripe.NewClient("sk_test_stripemock", stripe.WithBackends(backends))}, rec
}

// rejected reports whether stripe-mock refused the request as Stripe's API
// would: an invalid_request_error, which is what an unknown, misspelled or
// misplaced parameter gets.
func rejected(err error) (*stripe.Error, bool) {
	var se *stripe.Error
	if errors.As(err, &se) && se.Type == stripe.ErrorTypeInvalidRequest {
		return se, true
	}
	return nil, false
}

func TestStripeMockAcceptsEveryPaymentTheSiteOpens(t *testing.T) {
	cases := []struct {
		name string
		in   payments.IntentRequest
	}{
		// The website's deposit: card saved for the T-7 charge, which also
		// creates a customer first.
		{"deposit, card saved", payments.IntentRequest{
			BookingCode: "BH-MOCK01", AmountCents: 21700, Kind: payments.KindDeposit,
			GuestEmail: "guest@example.com", GuestName: "Ada Lovelace", SaveCard: true,
		}},
		// A short-notice stay, paid in full and saving nothing.
		{"short notice, in full", payments.IntentRequest{
			BookingCode: "BH-MOCK02", AmountCents: 43400, Kind: payments.KindFull,
			GuestEmail: "guest@example.com", GuestName: "Ada Lovelace",
		}},
		// A balance asked for by link after the T-7 charge was refused, or a
		// phone booking's emailed link.
		{"balance by link", payments.IntentRequest{
			BookingCode: "BH-MOCK03", AmountCents: 21700, Kind: payments.KindBalance,
			GuestEmail: "guest@example.com", GuestName: "Ada Lovelace",
		}},
		// The owner keying in a card read out over the telephone.
		{"keyed in by the owner (MOTO)", payments.IntentRequest{
			BookingCode: "BH-MOCK04", AmountCents: 21700, Kind: payments.KindBalance,
			GuestEmail: "guest@example.com", GuestName: "Ada Lovelace", MOTO: true,
		}},
		// No email on file: a phone booking taken without one.
		{"no email", payments.IntentRequest{
			BookingCode: "BH-MOCK05", AmountCents: 1000, Kind: payments.KindBalance,
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, rec := againstMock(t)

			intent, err := s.CreateIntent(context.Background(), c.in)
			if se, ok := rejected(err); ok {
				t.Fatalf("Stripe's spec rejects this request: %s (param %q)", se.Msg, se.Param)
			}
			if err != nil {
				t.Fatalf("opening the payment: %v", err)
			}
			if !strings.HasPrefix(intent.ID, "pi_") || intent.ClientSecret == "" {
				t.Errorf("came back as %+v, want a payment intent with a client secret", intent)
			}

			reqs := rec.all()
			wantCalls := 1
			if c.in.SaveCard {
				wantCalls = 2
			}
			if len(reqs) != wantCalls {
				t.Fatalf("%d requests went out, want %d: %+v", len(reqs), wantCalls, reqs)
			}
			for _, r := range reqs {
				// Every write carries a key: a retry after a timeout must get
				// the first answer back rather than a second payment.
				if r.Method == http.MethodPost && r.IdempotencyKey == "" {
					t.Errorf("%s %s went without an idempotency key", r.Method, r.Path)
				}
				if r.Version != stripe.APIVersion {
					t.Errorf("%s pinned API version %q, want %q", r.Path, r.Version, stripe.APIVersion)
				}
			}
			if last := reqs[len(reqs)-1]; last.Path != "/v1/payment_intents" {
				t.Errorf("the payment went to %s", last.Path)
			}
			if c.in.SaveCard && reqs[0].Path != "/v1/customers" {
				t.Errorf("a saved card's customer went to %s", reqs[0].Path)
			}
		})
	}
}

func TestStripeMockAcceptsTheOffSessionBalanceCharge(t *testing.T) {
	s, rec := againstMock(t)

	_, err := s.ChargeOffSession(context.Background(), payments.OffSessionRequest{
		BookingCode: "BH-MOCK06", AmountCents: 21700,
		CustomerID: "cus_mock", PaymentMethodID: "pm_card_visa",
	})
	if se, ok := rejected(err); ok {
		t.Fatalf("Stripe's spec rejects the T-7 charge: %s (param %q)", se.Msg, se.Param)
	}

	// stripe-mock answers with a fixture whose status is not "succeeded", so
	// the adapter reports a refusal. That is the adapter reading the status, as
	// it must; the request itself was accepted.
	if err != nil {
		if _, ok := payments.IsDeclined(err); !ok && !errors.Is(err, payments.ErrProcessing) {
			t.Fatalf("charging the balance: %v", err)
		}
	}

	reqs := rec.all()
	if len(reqs) != 1 || reqs[0].Path != "/v1/payment_intents" || reqs[0].IdempotencyKey != "balance:BH-MOCK06" {
		t.Errorf("the off-session charge went out as %+v", reqs)
	}
}

func TestStripeMockAcceptsARefund(t *testing.T) {
	s, rec := againstMock(t)

	id, err := s.Refund(context.Background(), payments.RefundRequest{
		BookingCode: "BH-MOCK07", Request: "0123456789abcdef", IntentID: "pi_mock", AmountCents: 10850,
	})
	if se, ok := rejected(err); ok {
		t.Fatalf("Stripe's spec rejects the refund: %s (param %q)", se.Msg, se.Param)
	}
	if err != nil {
		t.Fatalf("refunding: %v", err)
	}
	if !strings.HasPrefix(id, "re_") {
		t.Errorf("refund id %q", id)
	}

	reqs := rec.all()
	if len(reqs) != 1 || reqs[0].Path != "/v1/refunds" || reqs[0].IdempotencyKey == "" {
		t.Errorf("the refund went out as %+v", reqs)
	}
}

func TestStripeMockAcceptsAskingForEvents(t *testing.T) {
	s, rec := againstMock(t)

	_, err := s.Events(context.Background(), time.Now().Add(-72*time.Hour))
	if se, ok := rejected(err); ok {
		t.Fatalf("Stripe's spec rejects the request: %s (param %q)", se.Msg, se.Param)
	}
	if err != nil {
		t.Fatalf("listing events: %v", err)
	}
	if reqs := rec.all(); len(reqs) == 0 || reqs[0].Path != "/v1/events" {
		t.Errorf("the request went out as %+v", reqs)
	}
}

// The adapter's idempotency keys are within what Stripe accepts: at most 255
// characters. A key built from a booking code, a request id, an intent id and
// an amount is the longest the server makes.
func TestStripeMockIdempotencyKeysFitStripesLimit(t *testing.T) {
	s, rec := againstMock(t)

	_, _ = s.Refund(context.Background(), payments.RefundRequest{
		BookingCode: "BH-MOCK08", Request: "named-" + strings.Repeat("x", 64),
		IntentID: "pi_" + strings.Repeat("A", 24), AmountCents: 99999999,
	})
	for _, r := range rec.all() {
		if len(r.IdempotencyKey) > 255 {
			t.Errorf("%s sent a %d-character idempotency key", r.Path, len(r.IdempotencyKey))
		}
	}
}
