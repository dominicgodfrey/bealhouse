package httpx

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"bealhouse/internal/booking"
)

// Every public address the old WordPress site had, as its own sitemaps and
// menus listed them on 2026-12-15, and the page of this site each one has to
// reach. Kept beside legacyRules rather than derived from it, so a rule that is
// dropped or misspelt is a failure here and not a shorter list.
//
// An address that maps to itself did not move: it is served in place.
var oldSite = map[string]string{
	// Pages.
	"/":                      "/",
	"/accommodations/":       "/rooms",
	"/terms-and-conditions/": "/policies",
	"/about-us/":             "/about",
	"/contact/":              "/about",
	"/local-area/":           "/local-area",
	"/events/":               "/events",
	"/restaurant/":           "/restaurant",

	// The seven rooms and their archive.
	"/accommodation/":                                     "/rooms",
	"/accommodation/mrs-beals-suite/":                     "/rooms/mrs-beals-suite",
	"/accommodation/garden-suite/":                        "/rooms/garden-suite",
	"/accommodation/flume-room/":                          "/rooms/flume",
	"/accommodation/rose-chamber/":                        "/rooms/rose-chamber",
	"/accommodation/blue-room/":                           "/rooms/blue-room",
	"/accommodation/washington-room/":                     "/rooms/washington-room",
	"/accommodation/backlavender_room_two-bedroom-suite/": "/rooms/back-lavender",

	// The booking plugin's pages, some of them in emails it sent.
	"/reservations-coming-soon/":                  "/",
	"/search-results/":                            "/",
	"/my-account/":                                "/",
	"/booking-cancellation/":                      "/about",
	"/booking-confirmation/":                      "/",
	"/booking-confirmation/booking-confirmed/":    "/",
	"/booking-confirmation/booking-canceled/":     "/",
	"/booking-confirmation/reservation-received/": "/",
	"/booking-confirmation/transaction-failed/":   "/",

	// Its archives.
	"/accommodation-category/two-bedroom-suite/":            "/rooms",
	"/accommodation-category/one-bedroom-and-sitting-room/": "/rooms",
	"/accommodation-category/one-bedroom/":                  "/rooms",
	"/accommodation-tag/queen-room/":                        "/rooms",
	"/accommodation-tag/two-bedroom-suite/":                 "/rooms",
	"/accommodation-tag/queen-bed/":                         "/rooms",
	"/accommodation-tag/sitting-room/":                      "/rooms",
	"/accommodation-tag/sleeps-3/":                          "/rooms",
	"/accommodation-tag/king-sized-bed/":                    "/rooms",
	"/accommodation-tag/second-floor/":                      "/rooms",
	"/accommodation-tag/jacuzzi/":                           "/rooms",
	"/accommodation-tag/sleeps-2/":                          "/rooms",
	"/accommodation-facility/jacuzzi/":                      "/rooms",
	"/accommodation-facility/sitting-room/":                 "/rooms",
}

// siteHandler is what a visitor's request meets, over the real rooms: the
// redirect table in front of the documents, as NewRouter arranges them.
func siteHandler(t *testing.T) http.Handler {
	t.Helper()
	m, _ := meta(t, "https://bealhouse.test")
	return legacy(serveSPA(testSPA(), m))
}

// TestEveryOldAddressReachesItsPageInOneHop asks for the whole old site the way
// people and other sites have it written down (with and without the slash, in
// capitals, with a campaign or plugin query on the end) and follows where each
// one goes. One 301 at most, to the right page, which answers 200; never a
// second redirect, and never the old query carried over to a page it means
// nothing to.
func TestEveryOldAddressReachesItsPageInOneHop(t *testing.T) {
	h := siteHandler(t)
	ask := func(method, address string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, address, nil))
		return rec
	}

	for old, want := range oldSite {
		bare := strings.TrimSuffix(old, "/")
		if bare == "" {
			bare = "/"
		}
		for _, address := range []string{
			old,
			bare,
			strings.ToUpper(bare),
			old + "?utm_source=google&utm_medium=organic",
			old + "?mphb_check_in_date=2026-12-30&mphb_check_out_date=2027-01-02&mphb_adults=2",
			old + "?booking_id=7&booking_key=booking_7_65f",
			bare + "?fbclid=IwAR0",
		} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := ask(method, address)

				if want == bare {
					// Did not move, so no hop and no lost query.
					if rec.Code != http.StatusOK {
						t.Errorf("%s %s answered %d, want the page itself", method, address, rec.Code)
					}
					continue
				}

				if rec.Code != http.StatusMovedPermanently {
					t.Errorf("%s %s answered %d, want 301 to %s", method, address, rec.Code, want)
					continue
				}
				if got := rec.Header().Get("Location"); got != want {
					t.Errorf("%s %s redirects to %q, want %q", method, address, got, want)
					continue
				}
				if landed := ask(method, want); landed.Code != http.StatusOK {
					t.Errorf("%s %s redirects to %s, which answers %d", method, address, want, landed.Code)
				}
			}
		}
	}
}

// WordPress also answered for any page by number, for a search and for a feed
// from the front page's own address. Those are the front page here, not a 404
// and not a redirect.
func TestTheOldSitesQueryAddressesAreTheFrontPage(t *testing.T) {
	h := siteHandler(t)
	for _, address := range []string{
		"/?p=123", "/?page_id=42", "/?mphb_room_type=blue-room", "/?s=garden", "/?feed=rss2", "/?attachment_id=9",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, address, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s answered %d, want the front page", address, rec.Code)
		}
	}
}

// No rule sends anybody to an address another rule moves, or to one that is
// gone: the one-hop property above, for the rules the inventory cannot name.
func TestNoRedirectLeadsToAnother(t *testing.T) {
	for _, rule := range legacyRules {
		if rule.to == "" {
			continue
		}
		if _, _, ok := legacyTarget(rule.to); ok {
			t.Errorf("%s redirects to %s, which the table moves again", rule.path, rule.to)
		}
	}
}

// TestLinksInEmailsAlreadySentStillWorkAfterTheMove follows the two links guests
// already hold on the staging address through the redirect Caddy gives them
// after the swap, `redir https://{$BEAL_DOMAIN}{uri} permanent`: same path, same
// query, new host. The signature does not cover the host, so the token has to
// go on being good; it would not if the query were dropped or re-encoded.
func TestLinksInEmailsAlreadySentStillWorkAfterTheMove(t *testing.T) {
	const staging, apex, code = "https://new.thebealhouse.com", "https://thebealhouse.com", "BH-7Q2K9A"
	links := booking.NewLinks("a-secret-that-does-not-change-at-the-swap")
	expires := time.Now().Add(60 * 24 * time.Hour)

	caddyfile, err := os.ReadFile("../../deploy/Caddyfile")
	if err != nil {
		t.Fatal(err)
	}
	// Twice: www, and the staging address, which is commented out until the day.
	if n := strings.Count(string(caddyfile), "redir https://{$BEAL_DOMAIN}{uri} permanent"); n != 2 {
		t.Fatalf("deploy/Caddyfile has %d redirects that keep the path and the query, want 2 (www and new)", n)
	}

	h := siteHandler(t)
	for _, sent := range []struct {
		name  string
		link  string
		valid func(code, token string, now time.Time) bool
	}{
		{"manage", links.URL(staging, code, expires), links.Valid},
		{"pay", links.PayURL(staging, code, expires), links.ValidPay},
	} {
		uri := strings.TrimPrefix(sent.link, staging)
		if uri == sent.link || strings.ContainsAny(uri, " %<>\"'") {
			t.Fatalf("%s link %q is not on the staging address in plain characters", sent.name, sent.link)
		}
		after, err := url.Parse(apex + uri)
		if err != nil {
			t.Fatal(err)
		}
		if !sent.valid(code, after.Query().Get("t"), time.Now()) {
			t.Errorf("the %s link's token stops working on %s", sent.name, apex)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, after.RequestURI(), nil))
		if rec.Code != http.StatusOK {
			t.Errorf("the %s link answers %d on %s", sent.name, rec.Code, apex)
		}
		// A mail program that turns a written-out address into a link leaves
		// punctuation at its end out of it.
		if last := sent.link[len(sent.link)-1]; !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", rune(last)) {
			t.Errorf("the %s link ends in %q, which a mail program may leave off", sent.name, last)
		}
	}
}
