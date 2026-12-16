package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Every address a GET answers, a HEAD answers the same way (SWEEP-7).
//
// Only the SPA fallback did. Everything registered as a GET route —
// /api/health, robots.txt, sitemap.xml, llms.txt, the photographs under
// /media — answered HEAD with 405, which is what an uptime monitor sending
// HEAD to the health check reads as the site being down, and what a link
// checker or a preview fetcher probing an og:image first reads as a picture
// that is not there.
func TestAHeadIsAnsweredLikeAGet(t *testing.T) {
	h := NewRouter(Deps{SPA: testSPA(), SiteURL: "https://example.test"})

	for _, path := range []string{
		"/", "/rooms", "/robots.txt", "/sitemap.xml", "/llms.txt",
		"/media/0123456789abcdef-w480.jpg", "/api/health", "/api/rooms",
	} {
		get := httptest.NewRecorder()
		h.ServeHTTP(get, httptest.NewRequest(http.MethodGet, path, nil))

		head := httptest.NewRecorder()
		h.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))

		if head.Code != get.Code {
			t.Errorf("HEAD %s answered %d where GET answered %d", path, head.Code, get.Code)
		}
	}

	// And a write is still a write: HEAD does not reach a POST-only route.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/api/bookings", nil))
	if rec.Code == http.StatusCreated || rec.Code == http.StatusOK {
		t.Errorf("HEAD /api/bookings answered %d; it must not reach the booking handler", rec.Code)
	}
}
