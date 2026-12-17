package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"bealhouse/internal/availability"
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/gateway"
	"bealhouse/internal/occupancy"
	"bealhouse/internal/payments"
	"bealhouse/internal/testdb"
)

// Characterization of guest-facing money branches nothing else reached (pass
// 7, P7-TESTS-5): what the code does today, pinned.

// A refund.failed naming a booking that does not exist can never be applied,
// however often it comes, so it is answered 200 and logged rather than
// redelivered for three days.
func TestARefundFailureForAnUnknownBookingIsAnswered200(t *testing.T) {
	tx := testdb.Tx(t, testdb.Connect(t))

	rec := httptest.NewRecorder()
	stripeWebhook(tx, hookSecret, letterhead{})(rec, signedEvent(t, "evt_rf_nosuch", "refund.failed", map[string]any{
		"id":             "re_nosuch",
		"object":         "refund",
		"amount":         1000,
		"currency":       "usd",
		"payment_intent": "pi_nosuch",
		"status":         "failed",
		"failure_reason": "expired_or_canceled_card",
		"metadata":       map[string]string{"booking_code": "BH-NOSUCH"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if body["status"] != string(gateway.Ignored) {
		t.Errorf("status %q, want %q", body["status"], gateway.Ignored)
	}
}

// The cancel button is not offered once the stay has begun, and a press that
// arrives anyway (a page left open overnight) is a 409 that changes nothing.
func TestCancellingAStayThatHasBegunIsRefused(t *testing.T) {
	ctx, tx, q, made, token := manageable(t)
	links := booking.NewLinks(linkSecret)

	if _, err := tx.Exec(ctx, "UPDATE bookings SET checkin = $2 WHERE code = $1",
		made.Code, civil.Today()); err != nil {
		t.Fatalf("bringing the stay forward to today: %v", err)
	}

	rec := call(t, cancelBooking(tx, q, links), http.MethodPost, made.Code, token)
	if rec.Code != http.StatusConflict {
		t.Fatalf("answered %d, want 409: %s", rec.Code, rec.Body)
	}
	after, err := q.GetBookingForPayment(ctx, made.Code)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if after.Status != booking.StatusConfirmed {
		t.Errorf("status %q, want the stay still confirmed", after.Status)
	}
	var held int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM room_occupancy WHERE booking_id = $1", after.ID).Scan(&held); err != nil {
		t.Fatalf("reading occupancy: %v", err)
	}
	if held != 1 {
		t.Errorf("%d occupancy rows after a refused cancel, want the room still held", held)
	}
}

// Which stays offer the button. The reasons are the guest's own words and
// are not pinned here; only that each refusal has one and they differ.
func TestOnlyAPaidStayNotYetBegunOffersCancelling(t *testing.T) {
	today := civil.Today()
	tomorrow := civil.AddDays(today, 1).Format(time.DateOnly)
	day := today.Format(time.DateOnly)

	if ok, why := cancellable(booking.Booking{Status: booking.StatusConfirmed, Checkin: tomorrow}, today); !ok || why != "" {
		t.Errorf("a confirmed stay arriving tomorrow: %v %q, want offered", ok, why)
	}

	reasons := map[string]bool{}
	for _, b := range []booking.Booking{
		{Status: booking.StatusCancelled, Checkin: tomorrow},
		{Status: booking.StatusExpired, Checkin: tomorrow},
		{Status: booking.StatusPending, Checkin: tomorrow},
		{Status: booking.StatusConfirmed, Checkin: day},
	} {
		ok, why := cancellable(b, today)
		if ok {
			t.Errorf("%s arriving %s was offered cancelling", b.Status, b.Checkin)
		}
		if why == "" {
			t.Errorf("%s arriving %s was refused with no reason", b.Status, b.Checkin)
		}
		reasons[why] = true
	}
	if len(reasons) != 4 {
		t.Errorf("%d distinct reasons for four different refusals", len(reasons))
	}
}

// The status a guest's refused booking or payment is answered with. The
// browser chooses what to do by it: a 409 sends the guest back to pick again, a
// 400 asks them to correct the form, anything unrecognised is a 500. Each error
// arrives wrapped, as it does from the packages below.
func TestRefusalsKeepTheirStatusCodes(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("somewhere below: %w", err) }
	r := httptest.NewRequest(http.MethodPost, "/api/bookings", nil)

	for _, c := range []struct {
		err  error
		want int
	}{
		{occupancy.ErrRoomTaken, http.StatusConflict},
		{booking.ErrRoomUnavailable, http.StatusConflict},
		{booking.ErrPriceChanged, http.StatusConflict},
		{booking.ErrGuestNameRequired, http.StatusBadRequest},
		{booking.ErrGuestEmailRequired, http.StatusBadRequest},
		{booking.ErrGuestPhoneRequired, http.StatusBadRequest},
		{booking.ErrGuestDetailsTooLong, http.StatusBadRequest},
		{booking.ErrPoliciesNotAccepted, http.StatusBadRequest},
		{availability.ErrCheckinInPast, http.StatusBadRequest},
		{availability.ErrCheckoutNotAfterCheckin, http.StatusBadRequest},
		{availability.ErrGuestsOutOfRange, http.StatusBadRequest},
		{availability.ErrStayTooLong, http.StatusBadRequest},
		{availability.ErrTooFarAhead, http.StatusBadRequest},
		{errors.New("the database went away"), http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		bookingProblem(rec, r, wrap(c.err))
		if rec.Code != c.want {
			t.Errorf("booking refused with %v: answered %d, want %d", c.err, rec.Code, c.want)
		}
	}

	for _, c := range []struct {
		err  error
		want int
	}{
		{payments.ErrBookingNotFound, http.StatusNotFound},
		{payments.ErrGatewayDisabled, http.StatusServiceUnavailable},
		{payments.ErrNotPayable, http.StatusConflict},
		{payments.ErrNothingToPay, http.StatusConflict},
		{errors.New("the processor went away"), http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		paymentProblem(rec, r, wrap(c.err))
		if rec.Code != c.want {
			t.Errorf("payment refused with %v: answered %d, want %d", c.err, rec.Code, c.want)
		}
	}
}
