package httpx

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

// An address that names nothing is a 404 — with the document, so the SPA can
// render its "not found" page with the header and a way back, but with a status
// a crawler reads as "no such page" rather than indexing a blank one. Every
// route in web/src/main.tsx still answers 200.
//
// No database here, which is the case that must not 404 a room: with no rows to
// read, the server cannot know the slug is wrong, and the page will say so
// itself once it asks the API.
func TestAnAddressThatNamesNothingIsA404WithTheDocument(t *testing.T) {
	h := router(t, false)

	for path, want := range map[string]int{
		"/":                       http.StatusOK,
		"/rooms":                  http.StatusOK,
		"/rooms/":                 http.StatusOK,
		"/rooms/whatever":         http.StatusOK, // no database to say otherwise
		"/Rooms":                  http.StatusOK, // React Router ignores case
		"/restaurant":             http.StatusOK,
		"/events":                 http.StatusOK,
		"/local-area":             http.StatusOK,
		"/about":                  http.StatusOK,
		"/policies":               http.StatusOK,
		"/search":                 http.StatusOK,
		"/book/rose-chamber":      http.StatusOK,
		"/bookings/BH-ABCDEF":     http.StatusOK,
		"/bookings/BH-ABCDEF/pay": http.StatusOK,
		"/booking/BH-ABCDEF":      http.StatusOK,
		"/admin":                  http.StatusOK,
		"/admin/today":            http.StatusOK,
		"/admin/enroll":           http.StatusOK,
		"/health":                 http.StatusOK,

		"/nowhere":                   http.StatusNotFound,
		"/book":                      http.StatusNotFound,
		"/bookings/BH-ABCDEF/refund": http.StatusNotFound,
		"/rooms/flume/photos":        http.StatusNotFound,
		"/some/old/page/":            http.StatusNotFound,
	} {
		rec := get(t, h, http.MethodGet, path, nil)
		if rec.Code != want {
			t.Errorf("GET %s answered %d, want %d", path, rec.Code, want)
			continue
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") ||
			!strings.Contains(rec.Body.String(), `<div id="root">`) {
			t.Errorf("GET %s did not serve the document, so nothing renders the page", path)
		}
		if want == http.StatusNotFound && !strings.Contains(rec.Body.String(), "noindex") {
			t.Errorf("GET %s is a 404 and is not marked noindex", path)
		}
	}
}

// A missing file is a 404 and never the document. A stale tab asking for last
// deploy's chunk must fail as a missing script, not as HTML that the browser
// refuses to run as a module; a favicon.ico request must not be answered with a
// page.
func TestAMissingFileIsAPlain404(t *testing.T) {
	h := NewRouter(Deps{SPA: fstest.MapFS{
		"index.html":       &fstest.MapFile{Data: []byte(testIndexHTML)},
		"assets/app-1a.js": &fstest.MapFile{Data: []byte("console.log(1)")},
	}})

	if rec := get(t, h, http.MethodGet, "/assets/app-1a.js", nil); rec.Code != http.StatusOK {
		t.Errorf("an asset that exists answered %d", rec.Code)
	}
	for _, path := range []string{
		"/assets/app-0f.js", "/assets/", "/assets/fonts/karla.woff2",
		"/favicon.ico", "/apple-touch-icon.png", "/rooms/flume.html",
	} {
		rec := get(t, h, http.MethodGet, path, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s answered %d, want 404", path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "<!doctype html") {
			t.Errorf("GET %s answered with the document", path)
		}
	}
}

func TestOnlyAFinalSegmentWithAnExtensionLooksLikeAFile(t *testing.T) {
	for path, want := range map[string]bool{
		"favicon.ico": true, "a/b/c.png": true, "wp-login.php": true,
		"rooms/flume": false, "rooms/": false, "": false, ".well-known/x": false,
		".env": false, "rooms/flume.": false, "booking/BH-ABCDEF": false,
	} {
		if got := looksLikeFile(path); got != want {
			t.Errorf("looksLikeFile(%q) = %v, want %v", path, got, want)
		}
	}
}
