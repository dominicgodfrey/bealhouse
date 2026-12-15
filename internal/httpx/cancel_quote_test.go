package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/payments"
)

// cancelWith posts a cancellation carrying the refund the page showed.
func cancelWith(t *testing.T, h http.HandlerFunc, code, token, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost,
		"/api/bookings/"+code+"/cancel?t="+token, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("code", code)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// Quote before button only holds if the button does what the quote said. The
// page is loaded, then something moves the figure — here the owner's goodwill
// refund, and as often the clock crossing midnight into the last seven days,
// which halves what comes back — and the guest presses "Yes, cancel and refund
// $X". Cancelling for a different figure from the one on the button is
// refused, so the guest sees the new one first (ADV-REFUND-1).
func TestACancellationForAFigureThatHasChangedIsRefused(t *testing.T) {
	ctx, tx, q, made, token := manageable(t)
	links := booking.NewLinks(linkSecret)

	rec := call(t, manageBooking(q, links), http.MethodGet, made.Code, token)
	var page manageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decoding the manage page: %v", err)
	}
	shown := page.Refund.RefundCents

	if err := payments.QueueRefund(ctx, q, made.Code, 1000); err != nil {
		t.Fatalf("queueing the goodwill refund: %v", err)
	}

	stale := cancelWith(t, cancelBooking(tx, q, links), made.Code, token,
		`{"refundCents":`+itoa(shown)+`}`)
	if stale.Code != http.StatusConflict {
		t.Errorf("cancelling against a figure that has moved answered %d, want 409: %s", stale.Code, stale.Body)
	}
	if after, _ := q.GetBookingForPayment(ctx, made.Code); after.Status != booking.StatusConfirmed {
		t.Fatalf("status %q after a refused cancellation, want confirmed", after.Status)
	}

	// With the figure as it now stands, it goes through and returns that.
	fresh := cancelWith(t, cancelBooking(tx, q, links), made.Code, token,
		`{"refundCents":`+itoa(shown-1000)+`}`)
	if fresh.Code != http.StatusOK {
		t.Fatalf("cancelling at the current figure answered %d: %s", fresh.Code, fresh.Body)
	}
	var got refundPreview
	if err := json.Unmarshal(fresh.Body.Bytes(), &got); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if got.RefundCents != shown-1000 {
		t.Errorf("refunded %d, want the %d the page showed", got.RefundCents, shown-1000)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
