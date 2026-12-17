package httpx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"bealhouse/internal/admin"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/media"
	"bealhouse/internal/testdb"
)

// fullConsoleRouter is adminRouter with everything the console does mounted
// behind it — the operations and the photograph store — so the routes a walk
// finds are the ones a deployment serves.
func fullConsoleRouter(t *testing.T) (http.Handler, string) {
	t.Helper()

	pool := testdb.Connect(t)
	q := db.New(pool)

	rp, err := admin.NewRP("https://admin.test", false)
	if err != nil {
		t.Fatalf("building the relying party: %v", err)
	}
	c, err := admin.New(rp, q, pool)
	if err != nil {
		t.Fatalf("building the console: %v", err)
	}
	store, err := media.New(t.TempDir())
	if err != nil {
		t.Fatalf("preparing the photograph store: %v", err)
	}
	ops := console.New(pool, nil, console.Letterhead{}, console.Processor{Gateway: gateway.Disabled{}})

	h := NewRouter(Deps{
		Pool:    pool,
		SPA:     testSPA(),
		SiteURL: "https://admin.test",
		Console: c,
		Ops:     ops,
		Media:   store,
		Gateway: gateway.Disabled{},
	})
	return h, signedIn(t, pool, q)
}

// The anonymous surface under /api/admin: signing in, enrolling a phone from
// an invitation, and signing out. Everything else holds guest data or changes
// the inn, and must refuse a caller with no session.
var anonymousAdminRoutes = map[string]bool{
	"POST /api/admin/auth/login/begin":   true,
	"POST /api/admin/auth/login/finish":  true,
	"POST /api/admin/auth/enroll/begin":  true,
	"POST /api/admin/auth/enroll/finish": true,
	"POST /api/admin/auth/logout":        true,
}

// adminRoutes walks the router for every method and path under /api/admin,
// with each URL parameter filled in.
func adminRoutes(t *testing.T, h http.Handler) [][2]string {
	t.Helper()

	routes, ok := h.(chi.Routes)
	if !ok {
		t.Fatalf("the router is a %T, which cannot be walked", h)
	}
	var found [][2]string
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/admin/") {
			return nil
		}
		path := route
		for strings.Contains(path, "{") {
			open := strings.Index(path, "{")
			end := strings.Index(path[open:], "}") + open
			path = path[:open] + "1" + path[end+1:]
		}
		found = append(found, [2]string{method, path})
		return nil
	})
	if err != nil {
		t.Fatalf("walking the router: %v", err)
	}
	if len(found) < 40 {
		t.Fatalf("walked only %d console routes; the console was not mounted", len(found))
	}
	return found
}

// Walked rather than listed, unlike protectedRoutes in admin_test.go: the list
// there is six routes and the console has some fifty, and a route added to
// mountConsole is guest data the moment it exists.
func TestEveryRouteUnderAdminIsClosedWithoutASessionWalked(t *testing.T) {
	h, _ := fullConsoleRouter(t)

	for i, route := range adminRoutes(t, h) {
		method, path := route[0], route[1]
		if anonymousAdminRoutes[method+" "+path] {
			continue
		}
		t.Run(method+" "+path, func(t *testing.T) {
			headers := map[string]string{}
			if path == "/api/admin/photos" {
				headers["Content-Type"] = "multipart/form-data; boundary=x"
			}
			rec := fromAddress(t, h, method, path, i, headers)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("answered %d with no cookie, want 401", rec.Code)
			}
		})
	}
}

// Every console answer is guest data or is about the owner's sign-in, and
// none of it is for a cache: not a shared one between the browser and the
// server, and not the browser's own disk on the inn's front-desk machine.
func TestConsoleAnswersAreNeverStored(t *testing.T) {
	h, token := fullConsoleRouter(t)

	for _, path := range []string{
		"/api/admin/me",
		"/api/admin/bookings",
		"/api/admin/guests",
		"/api/admin/inquiries",
		"/api/admin/today",
	} {
		t.Run(path, func(t *testing.T) {
			rec := adminRequest(t, h, http.MethodGet, path, token, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("answered %d signed in: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control is %q, want no-store", got)
			}
		})
	}

	// The refusal too: a 401 cached by a proxy would sign the owner out of a
	// console they are signed in to.
	rec := adminRequest(t, h, http.MethodGet, "/api/admin/guests", "", nil)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("a refusal's Cache-Control is %q, want no-store", got)
	}
}

// fromAddress is adminRequest from a caller of its own, so fifty refusals in a
// row are each answered by the session check rather than by the read limiter
// every console route sits behind.
func fromAddress(t *testing.T, h http.Handler, method, path string, n int, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(method, path, strings.NewReader(""))
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:44444", n%250+1)
	if method != http.MethodGet && method != http.MethodDelete {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
