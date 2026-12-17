package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// SEC-3: opening a payment hands the browser Stripe's client secret, and the
// client secret reads back the PaymentIntent — the guest's receipt address
// among it. A booking code is printed on paperwork and read over the phone, so
// it cannot be what unlocks that. The payment takes the signed payment token
// the guest's own browser was given when it made the hold, or that the owner's
// emailed payment link carries.

// payDays is this file's stretch of the package's calendar, clear of the
// manage tests' stay.
const payDays = stayStart + 20

func heldForPayment(t *testing.T) (pgx.Tx, *db.Queries, booking.Booking) {
	t.Helper()

	pool := testdb.Connect(t)
	tx := testdb.Tx(t, pool)

	made, err := booking.Create(context.Background(), tx, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          civil.AddDays(civil.Today(), payDays),
		Checkout:         civil.AddDays(civil.Today(), payDays+2),
		Guests:           2,
		Guest:            booking.Guest{Name: "Ada Lovelace", Email: "ada@example.com", Phone: "603-555-0100"},
		AcceptedPolicies: true,
	})
	if err != nil {
		t.Fatalf("holding a room: %v", err)
	}
	return tx, db.New(tx), made
}

func openPaymentAs(t *testing.T, h http.HandlerFunc, code, token string) *httptest.ResponseRecorder {
	t.Helper()

	target := "/api/bookings/" + code + "/payment-intent"
	if token != "" {
		target += "?t=" + token
	}
	req := httptest.NewRequest(http.MethodPost, target, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("code", code)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestOpeningAPaymentNeedsThePaymentToken(t *testing.T) {
	_, q, made := heldForPayment(t)
	links := booking.NewLinks(linkSecret)
	now := time.Now()

	// The processor is switched off, so a request that gets past the gate is
	// answered 503 by payments.Open and one that does not is answered 403.
	h := createPaymentIntent(q, gateway.Disabled{}, "pk_test", links)

	refused := []struct {
		name, code, token string
	}{
		{"the code alone", made.Code, ""},
		{"a manage token", made.Code, links.Sign(made.Code, now.Add(time.Hour))},
		{"another booking's payment token", made.Code, links.SignPay("BH-ZZZZZZ", now.Add(time.Hour))},
		{"an expired payment token", made.Code, links.SignPay(made.Code, now.Add(-time.Minute))},
		{"another deployment's payment token", made.Code,
			booking.NewLinks("a-different-deployments-secret").SignPay(made.Code, now.Add(time.Hour))},
		{"a code that names no booking", "BH-ZZZZZZ", ""},
	}

	var first string
	for _, c := range refused {
		rec := openPaymentAs(t, h, c.code, c.token)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: answered %d, want 403: %s", c.name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "clientSecret") {
			t.Errorf("%s: a client secret was handed out", c.name)
		}
		// One refusal for all of them, a code that exists or not, so the
		// endpoint is no oracle for which codes are real.
		if first == "" {
			first = rec.Body.String()
		} else if rec.Body.String() != first {
			t.Errorf("%s: refusal %q differs from %q", c.name, rec.Body, first)
		}
	}

	rec := openPaymentAs(t, h, made.Code, links.SignPay(made.Code, now.Add(time.Hour)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("with its payment token: answered %d, want the disabled processor's 503: %s", rec.Code, rec.Body)
	}
}

// With the development processor and no signing secret — a laptop walking the
// journey with nothing configured — there is nothing to sign with and no money
// to move, so the payment opens on the code as it always did. The secret is
// required in production (config.Check), so this arrangement cannot be live.
func TestTheDevelopmentProcessorWithNoSecretOpensOnTheCode(t *testing.T) {
	_, q, made := heldForPayment(t)

	rec := openPaymentAs(t, createPaymentIntent(q, gateway.NewFake(), "", nil), made.Code, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("answered %d, want 201: %s", rec.Code, rec.Body)
	}

	// With a secret, the development processor is gated like the real one,
	// which is what the browser suite then walks through.
	rec = openPaymentAs(t, createPaymentIntent(q, gateway.NewFake(), "", booking.NewLinks(linkSecret)), made.Code, "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("fake processor with a secret and no token: answered %d, want 403", rec.Code)
	}
}

// The browser that made the hold is handed the payment token in the answer, so
// the guest can pay without an email round trip.
func TestTheHoldAnswerCarriesItsPaymentToken(t *testing.T) {
	pool := testdb.Connect(t)
	tx := testdb.Tx(t, pool)
	links := booking.NewLinks(linkSecret)

	body := `{"roomSlug":"rose-chamber",` +
		`"checkin":"` + civil.AddDays(civil.Today(), payDays).Format(time.DateOnly) + `",` +
		`"checkout":"` + civil.AddDays(civil.Today(), payDays+2).Format(time.DateOnly) + `",` +
		`"guests":2,"acceptedPolicies":true,` +
		`"guest":{"name":"Ada Lovelace","email":"ada@example.com","phone":"603-555-0100"}}`

	rec := httptest.NewRecorder()
	createBooking(tx, links)(rec, httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("answered %d, want 201: %s", rec.Code, rec.Body)
	}

	var got struct {
		Code     string `json:"code"`
		PayToken string `json:"payToken"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if !links.ValidPay(got.Code, got.PayToken, time.Now()) {
		t.Fatalf("the hold answer's payment token %q does not pay for %s", got.PayToken, got.Code)
	}
	if links.Valid(got.Code, got.PayToken, time.Now()) {
		t.Error("the hold answer's token also opens the manage link")
	}
	if links.ValidPay(got.Code, got.PayToken, time.Now().Add(payTokenAfterHold+time.Minute)) {
		t.Errorf("the hold answer's token outlives %v", payTokenAfterHold)
	}
}
