package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/testdb"
)

// lostDays is this file's stretch of the package's calendar.
const lostDays = stayStart + 30

// hold posts a booking the way the confirm page does, under a name for the
// request that the page picked when the form opened. Empty sends none.
//
// A header and not a field of the body: createBooking refuses a body with a
// field it does not know, so a page newer than the server (a rolled-back
// deploy, with the guest's tab still open) would be refused every hold.
func hold(t *testing.T, h http.Handler, request, room string, from int, who string) (int, heldResponse) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"roomSlug": room,
		"checkin":  civil.AddDays(civil.Today(), from).Format(time.DateOnly),
		"checkout": civil.AddDays(civil.Today(), from+2).Format(time.DateOnly),
		"guests":   2,
		"guest": map[string]string{
			"name": who, "email": strings.ToLower(who) + "@example.com", "phone": "603-555-0100"},
		"acceptedPolicies": true,
	})
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if request != "" {
		req.Header.Set("Idempotency-Key", request)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out heldResponse
	if rec.Code < 300 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decoding the answer: %v", err)
		}
	}
	return rec.Code, out
}

func holdings(t *testing.T) (context.Context, pgx.Tx, http.Handler, *booking.Links) {
	t.Helper()
	tx := testdb.Tx(t, testdb.Connect(t))
	links := booking.NewLinks(linkSecret)
	return context.Background(), tx, createBooking(tx, links), links
}

const (
	requestA = "3f1c9e0b7a5d4c62a1e8f0d97b36c254"
	requestB = "b8c40d6fe2174a9db3507c1ea96f28d1"
)

// The guest presses "Hold this room", the server holds it, and the answer is
// lost: a phone that locked, a train in a tunnel. The page says to try again,
// and the second press has to find the booking the first one made, not the room
// taken by the guest's own hold, with no code and no way to pay.
func TestPressingHoldAgainAfterALostAnswerFindsTheSameBooking(t *testing.T) {
	ctx, tx, h, links := holdings(t)

	status, first := hold(t, h, requestA, "rose-chamber", lostDays, "Ada")
	if status != http.StatusCreated {
		t.Fatalf("the first press answered %d", status)
	}
	status, again := hold(t, h, requestA, "rose-chamber", lostDays, "Ada")
	if status >= 300 {
		t.Fatalf("the second press answered %d: the guest is locked out by their own hold", status)
	}
	if again.Code != first.Code {
		t.Errorf("the second press answered %s, want the first one's %s", again.Code, first.Code)
	}
	if !links.ValidPay(again.Code, again.PayToken, time.Now()) {
		t.Error("the second answer carries no token that pays for the booking")
	}
	if again.HoldExpiresAt == nil || again.HoldExpiresAt.Sub(*first.HoldExpiresAt).Abs() > time.Second {
		t.Errorf("the hold runs to %v, want the first one's %v: pressing again must not extend it",
			again.HoldExpiresAt, first.HoldExpiresAt)
	}
	if again.ChargeNowCents != first.ChargeNowCents || again.Quote != first.Quote {
		t.Error("the second answer quotes different money")
	}
	var made int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM bookings b JOIN guests g ON g.id = b.guest_id
		WHERE g.email = 'ada@example.com' AND b.checkin = $1`,
		civil.AddDays(civil.Today(), lostDays)).Scan(&made); err != nil {
		t.Fatalf("counting: %v", err)
	}
	if made != 1 {
		t.Errorf("%d bookings, want the one", made)
	}
}

// What the name of a request does not do: hand one guest's hold to another.
func TestARepeatedHoldIsOnlyTheSameRequest(t *testing.T) {
	t.Run("somebody else wanting the room is refused", func(t *testing.T) {
		_, _, h, _ := holdings(t)
		if status, _ := hold(t, h, requestA, "rose-chamber", lostDays, "Ada"); status != http.StatusCreated {
			t.Fatalf("the hold answered %d", status)
		}
		if status, got := hold(t, h, requestB, "rose-chamber", lostDays, "Grace"); status != http.StatusConflict {
			t.Errorf("another request answered %d (%s), want 409", status, got.Code)
		}
	})

	// An email address is no substitute for the name: anybody may know it, and
	// the answer carries a token that opens the payment.
	t.Run("the same details without the name are refused", func(t *testing.T) {
		_, _, h, _ := holdings(t)
		if status, _ := hold(t, h, requestA, "rose-chamber", lostDays, "Ada"); status != http.StatusCreated {
			t.Fatalf("the hold answered %d", status)
		}
		if status, got := hold(t, h, "", "rose-chamber", lostDays, "Ada"); status != http.StatusConflict {
			t.Errorf("a request with no name answered %d (%s), want 409", status, got.Code)
		}
	})

	// Nor is a name that is not the page's 128 random bits: it could be guessed.
	t.Run("a name that could be guessed is no name", func(t *testing.T) {
		_, _, h, _ := holdings(t)
		if status, _ := hold(t, h, "1", "rose-chamber", lostDays, "Ada"); status != http.StatusCreated {
			t.Fatalf("the hold answered %d", status)
		}
		if status, got := hold(t, h, "1", "rose-chamber", lostDays, "Ada"); status != http.StatusConflict {
			t.Errorf("the same short name answered %d (%s), want 409", status, got.Code)
		}
	})

	t.Run("another room under the same name is that room", func(t *testing.T) {
		_, _, h, _ := holdings(t)
		status, first := hold(t, h, requestA, "rose-chamber", lostDays, "Ada")
		if status != http.StatusCreated {
			t.Fatalf("the hold answered %d", status)
		}
		status, second := hold(t, h, requestA, "blue-room", lostDays, "Ada")
		if status >= 300 {
			t.Fatalf("holding a second room answered %d", status)
		}
		if second.Code == first.Code || second.Rooms[0].Slug != "blue-room" {
			t.Errorf("asked for the blue room and was answered %s in %s", second.Code, second.Rooms[0].Slug)
		}
	})

	// A name is good for one hold's life. Pressed again once it has run out,
	// the room is free and the guest gets a new hold, not the dead one.
	t.Run("a hold that ran out is not answered again", func(t *testing.T) {
		ctx, tx, h, _ := holdings(t)
		status, first := hold(t, h, requestA, "rose-chamber", lostDays, "Ada")
		if status != http.StatusCreated {
			t.Fatalf("the hold answered %d", status)
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM room_occupancy o USING bookings b
			WHERE b.id = o.booking_id AND b.code = $1`, first.Code); err != nil {
			t.Fatalf("running the hold out: %v", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE bookings SET status = 'expired' WHERE code = $1", first.Code); err != nil {
			t.Fatalf("expiring the booking: %v", err)
		}
		status, second := hold(t, h, requestA, "rose-chamber", lostDays, "Ada")
		if status != http.StatusCreated || second.Code == first.Code {
			t.Errorf("answered %d with %s, want a new booking", status, second.Code)
		}
	})
}
