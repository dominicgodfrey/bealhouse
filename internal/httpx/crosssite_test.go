package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"bealhouse/internal/civil"
	"bealhouse/internal/testdb"
)

// The four anonymous writes a guest's browser makes. Each one costs the owner
// something when forged — a room off sale, an inquiry and a push to their
// phone, a call to the processor on the inn's account — so each one refuses a
// request another site's page could make.
var anonymousWrites = []string{
	"/api/bookings",
	"/api/bookings/BH-ABCDEF/payment-intent",
	"/api/bookings/BH-ABCDEF/cancel",
	"/api/inquiries",
}

// The exact shape of the forged request: a <form enctype="text/plain"> whose one
// field's name opens the JSON and whose value closes it, so the "=" the browser
// puts between them lands inside the guest's name and the body still decodes
// with DisallowUnknownFields. It needs no preflight and no script.
const forgedBookingBody = `{"roomSlug":"rose-chamber","checkin":"2027-01-12","checkout":"2027-01-14",` +
	`"guests":2,"acceptedPolicies":true,"guest":{"email":"x@example.test",` +
	`"phone":"6035550100","name":"CSRF=` + `"}}` + "\r\n"

func post(t *testing.T, h http.Handler, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.11:40000"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAnonymousWritesRefuseAnotherSitesForm(t *testing.T) {
	h := router(t, false)

	for _, path := range anonymousWrites {
		t.Run(path, func(t *testing.T) {
			// A modern browser labels the forged post cross-site.
			if rec := post(t, h, path, forgedBookingBody, map[string]string{
				"Content-Type":   "text/plain",
				"Origin":         "https://evil.example",
				"Sec-Fetch-Site": "cross-site",
			}); rec.Code != http.StatusForbidden {
				t.Errorf("a cross-site text/plain form answered %d, want 403", rec.Code)
			}

			// One that sends no Sec-Fetch-Site still cannot make a form say JSON.
			if rec := post(t, h, path, forgedBookingBody, map[string]string{
				"Content-Type": "text/plain",
			}); rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("a text/plain body answered %d, want 415", rec.Code)
			}

			// fetch(..., {mode: 'no-cors', body: new Blob([...])}) sends no
			// Content-Type at all and also needs no preflight.
			if rec := post(t, h, path, forgedBookingBody, nil); rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("a body with no Content-Type answered %d, want 415", rec.Code)
			}

			// The SPA's own request passes the check. With no database behind
			// this router it then reaches the handler's honest 503, which is
			// what shows it got past the middleware.
			if rec := post(t, h, path, "{}", map[string]string{
				"Content-Type":   "application/json",
				"Sec-Fetch-Site": "same-origin",
			}); rec.Code != http.StatusServiceUnavailable {
				t.Errorf("a same-origin JSON request answered %d, want it to reach the handler (503 here)", rec.Code)
			}
		})
	}
}

// A refused forgery must not spend the visitor's own booking allowance, or the
// forged page still locks them out of booking for real.
func TestAForgedBookingDoesNotSpendTheVisitorsAllowance(t *testing.T) {
	h := router(t, false)

	for range bookingBurst + 3 {
		post(t, h, "/api/bookings", forgedBookingBody, map[string]string{
			"Content-Type":   "text/plain",
			"Sec-Fetch-Site": "cross-site",
		})
	}

	if rec := post(t, h, "/api/bookings", "{}", map[string]string{
		"Content-Type":   "application/json",
		"Sec-Fetch-Site": "same-origin",
	}); rec.Code == http.StatusTooManyRequests {
		t.Error("forged posts used up the visitor's booking allowance")
	}
}

// And the guest's own booking still goes through: the same middleware in front
// of the real handler, a real hold, 201. In a rolled-back transaction at this
// package's today+400.
func TestASameOriginBookingIsStillTaken(t *testing.T) {
	pool := testdb.Connect(t)
	tx := testdb.Tx(t, pool)
	h := sameSiteOnly(createBooking(tx, nil))

	body := `{"roomSlug":"rose-chamber",` +
		`"checkin":"` + civil.AddDays(civil.Today(), stayStart).Format(time.DateOnly) + `",` +
		`"checkout":"` + civil.AddDays(civil.Today(), stayEnd).Format(time.DateOnly) + `",` +
		`"guests":2,"acceptedPolicies":true,` +
		`"guest":{"name":"Ada Lovelace","email":"ada@example.com","phone":"603-555-0100"}}`

	// The forgery of the same stay first, which must leave nothing behind.
	forged := strings.Replace(forgedBookingBody, `"2027-01-12"`, `"`+civil.AddDays(civil.Today(), stayStart).Format(time.DateOnly)+`"`, 1)
	forged = strings.Replace(forged, `"2027-01-14"`, `"`+civil.AddDays(civil.Today(), stayEnd).Format(time.DateOnly)+`"`, 1)
	if rec := post(t, h, "/api/bookings", forged, map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("the forged booking answered %d, want 415", rec.Code)
	}

	rec := post(t, h, "/api/bookings", body, map[string]string{
		"Content-Type":   "application/json",
		"Sec-Fetch-Site": "same-origin",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("a same-origin JSON booking answered %d, want 201: %s", rec.Code, rec.Body)
	}

	var holds int
	if err := tx.QueryRow(context.Background(),
		`SELECT count(*) FROM bookings b JOIN guests g ON g.id = b.guest_id WHERE g.name LIKE 'CSRF%'`,
	).Scan(&holds); err != nil {
		t.Fatalf("counting forged bookings: %v", err)
	}
	if holds != 0 {
		t.Errorf("%d forged bookings were written", holds)
	}
}
