package httpx

import (
	"net/http"
	"testing"
)

// The old WordPress site's addresses, on the day the domain moves: each one
// with a counterpart lands on it with a 301, slash or no slash, and
// WordPress's own machinery is a 410.
func TestTheOldSitesAddressesLandOnTheirNewPages(t *testing.T) {
	h := router(t, false)

	for from, to := range map[string]string{
		"/accommodations/": "/rooms",
		"/accommodation/":  "/rooms",
		"/accommodation/some-room-that-was-never-here/":         "/rooms",
		"/accommodation-tag/queen-bed/":                         "/rooms",
		"/accommodation-category/two-bedroom-suite/":            "/rooms",
		"/accommodation-facility/jacuzzi":                       "/rooms",
		"/accommodation/mrs-beals-suite/":                       "/rooms/mrs-beals-suite",
		"/accommodation/garden-suite":                           "/rooms/garden-suite",
		"/accommodation/flume-room/":                            "/rooms/flume",
		"/accommodation/rose-chamber/":                          "/rooms/rose-chamber",
		"/accommodation/washington-room/":                       "/rooms/washington-room",
		"/accommodation/blue-room/":                             "/rooms/blue-room",
		"/accommodation/backlavender_room_two-bedroom-suite/":   "/rooms/back-lavender",
		"/Accommodation/Blue-Room/":                             "/rooms/blue-room",
		"/terms-and-conditions/":                                "/policies",
		"/about-us/":                                            "/about",
		"/contact/":                                             "/about",
		"/contact":                                              "/about",
		"/reservations-coming-soon/":                            "/",
		"/booking-confirmation/booking-confirmed/?booking_id=7": "/",
		"/booking-cancellation/?booking_key=x":                  "/about",
		"/my-account/":                                          "/",
		"/sitemap_index.xml":                                    "/sitemap.xml",
		"/mphb_room_type-sitemap.xml":                           "/sitemap.xml",
	} {
		rec := get(t, h, http.MethodGet, from, nil)
		if rec.Code != http.StatusMovedPermanently {
			t.Errorf("GET %s answered %d, want 301", from, rec.Code)
			continue
		}
		if got := rec.Header().Get("Location"); got != to {
			t.Errorf("GET %s redirects to %q, want %q", from, got, to)
		}
	}

	for _, path := range []string{
		"/wp-login.php", "/xmlrpc.php", "/wp-admin", "/wp-admin/", "/wp-admin/edit.php",
		"/wp-content/uploads/2024/05/garden.jpg", "/wp-json/wp/v2/pages",
		"/wp-includes/js/jquery.js", "/feed/", "/comments/feed/",
	} {
		if rec := get(t, h, http.MethodGet, path, nil); rec.Code != http.StatusGone {
			t.Errorf("GET %s answered %d, want 410", path, rec.Code)
		}
	}
}

// The table is consulted only where the SPA would otherwise answer, and only
// for exact addresses and the directories it names: a near miss is not an old
// address, and no page of this site is one either.
func TestTheRedirectTableShadowsNothing(t *testing.T) {
	h := router(t, false)

	for path, want := range map[string]int{
		"/rooms":         http.StatusOK,
		"/about":         http.StatusOK,
		"/events/":       http.StatusOK,
		"/feedback":      http.StatusNotFound,
		"/contacts":      http.StatusNotFound,
		"/wp-contentish": http.StatusNotFound,
		"/robots.txt":    http.StatusOK,
	} {
		if rec := get(t, h, http.MethodGet, path, nil); rec.Code != want {
			t.Errorf("GET %s answered %d, want %d", path, rec.Code, want)
		}
	}
	// Writes are not redirected: a POST to an old address is a caller who
	// thinks an endpoint exists, and still gets the API's 404.
	if rec := get(t, h, http.MethodPost, "/contact/", nil); rec.Code != http.StatusNotFound {
		t.Errorf("POST /contact/ answered %d, want 404", rec.Code)
	}
}

// Every redirect lands on a page that exists — the rooms included, checked
// against the real rows, so a renamed slug cannot turn a 301 into a 301 to a
// 404.
func TestEveryRedirectLandsOnAPageThatExists(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	for _, rule := range legacyRules {
		if rule.to == "" || rule.to == "/sitemap.xml" {
			continue
		}
		document(t, m, rule.to, http.StatusOK)
	}
}
