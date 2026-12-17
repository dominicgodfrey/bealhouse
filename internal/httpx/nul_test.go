package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// A NUL is the one character Postgres will not store in text, and JSON and a
// percent-encoded path can both carry one. Anything that reached a query with
// one in it came back as SQLSTATE 22021, which serverError answered 500 and
// logged at error level — so any visitor could put a "something went wrong" on
// the owner's error report by adding %00 to an address (P7-SERVER-1).

// No room, booking or page is named with a NUL, so an address that has one
// names nothing.
func TestAnAddressWithANulInItIsNotFound(t *testing.T) {
	pool := testdb.Connect(t)
	ops := console.New(pool, nil, console.Letterhead{}, console.Processor{Gateway: gateway.Disabled{}})
	h := NewRouter(Deps{SPA: testSPA(), Pool: pool, Ops: ops, Gateway: gateway.Disabled{}})

	for _, path := range []string{
		"/api/rooms/rose%00chamber",
		"/api/bookings/BH-%00ABCDE",
		"/api/copy/about%00",
		"/rooms/rose%00chamber",
	} {
		rec := get(t, h, http.MethodGet, path, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s answered %d %s, want 404", path, rec.Code, rec.Body)
		}
	}
}

// In a body, it is a request that cannot be stored as sent, and the answer is
// the one each endpoint already gives a body it cannot read.
func TestANulInAFormIsRefusedInWords(t *testing.T) {
	rec := postInquiry(t, map[string]any{
		"name":    "A\u0000Guest",
		"email":   "guest@example.test",
		"message": "A wedding",
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "could not be read as JSON") {
		t.Errorf("an inquiry with a NUL in it answered %d %s, want 400", rec.Code, rec.Body)
	}

	tx := testdb.Tx(t, testdb.Connect(t))
	body := `{"roomSlug":"rose-chamber",` +
		`"checkin":"` + civil.AddDays(civil.Today(), payDays).Format(time.DateOnly) + `",` +
		`"checkout":"` + civil.AddDays(civil.Today(), payDays+2).Format(time.DateOnly) + `",` +
		`"guests":2,"acceptedPolicies":true,` +
		`"guest":{"name":"Ada\u0000Lovelace","email":"ada@example.com","phone":"603-555-0100"}}`
	rec = httptest.NewRecorder()
	createBooking(tx, nil)(rec, httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "could not be read as JSON") {
		t.Errorf("a booking with a NUL in the name answered %d %s, want 400", rec.Code, rec.Body)
	}

	var note struct {
		Body string `json:"body"`
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"body":"x\u0000y"}`))
	if err := decodeBody(httptest.NewRecorder(), req, &note); err == nil {
		t.Error("a console write with a NUL in it was decoded as though it could be saved")
	}
}

func TestHoldsNulWalksEveryString(t *testing.T) {
	type inner struct{ S string }
	for _, c := range []struct {
		v    any
		want bool
	}{
		{&struct{ A, B string }{"a", "b"}, false},
		{&struct{ A string }{"a\x00"}, true},
		{&[]inner{{"ok"}, {"n\x00"}}, true},
		{&map[string]string{"k\x00": "v"}, true},
		{&map[string]any{"k": []any{"x", "y\x00"}}, true},
		{&struct{ P *inner }{&inner{"\x00"}}, true},
		{&struct{ P *inner }{}, false},
		{&struct{ n int }{3}, false},
	} {
		if got := holdsNUL(c.v); got != c.want {
			t.Errorf("holdsNUL(%#v) = %v, want %v", c.v, got, c.want)
		}
	}
}
