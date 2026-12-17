package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"bealhouse/internal/config"
)

// testIndexHTML stands in for the Vite build.
//
// Shaped like the real one — a <head> with a static <title> in it — because the
// server writes each page's own head in there (decision #3) and a fixture with
// no </head> would exercise the fallback that skips injection instead of the
// path every real request takes.
const testIndexHTML = `<!doctype html><html lang="en"><head>` +
	`<meta charset="UTF-8"><title>Beal House</title></head>` +
	`<body><div id="root"></div></body></html>`

func testSPA() fstest.MapFS {
	return fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(testIndexHTML)}}
}

// A router with no database. Every route that needs one answers 503, which is
// plenty to exercise the middleware — and lets these tests run anywhere.
func router(t *testing.T, behindProxy bool) http.Handler {
	t.Helper()
	return NewRouter(Deps{
		SPA:         testSPA(),
		BehindProxy: behindProxy,
	})
}

func get(t *testing.T, h http.Handler, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "203.0.113.7:54321"
	// The SPA's request() says JSON on every call, and the anonymous writes
	// refuse a POST that does not. A test that wants it missing passes "".
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The trap that made the Stripe webhook worth writing carefully.
//
// The SPA catches every unrouted path so client-side routes survive a refresh.
// It used to catch them for any method, so `POST /webhooks/stripe` — before
// that handler exists — returned index.html with a 200. Stripe reads 2xx as
// delivered, marks the event done and never retries, so a misconfigured or
// not-yet-deployed webhook would silently drop real payments.
func TestUnroutedPostIsNotAnswered200ByTheSPA(t *testing.T) {
	h := router(t, false)

	rec := get(t, h, http.MethodPost, "/webhooks/stripe", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST to an unrouted path answered %d, want 404", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "<!doctype html") {
		t.Error("POST to an unrouted path was served the SPA")
	}

	// A GET is still a client-side route and still gets the page.
	page := get(t, h, http.MethodGet, "/rooms/rose-chamber", nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<!doctype html") {
		t.Errorf("GET of a client route answered %d without the SPA", page.Code)
	}
}

func TestSecurityHeadersAreSet(t *testing.T) {
	rec := get(t, router(t, false), http.MethodGet, "/api/health", nil)

	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}

	// The Payment Element is iframed from Stripe and will not load without
	// these, which is a thing to discover here rather than mid-checkout.
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'self'",
		"script-src 'self' https://js.stripe.com",
		"frame-src https://js.stripe.com",
		"connect-src 'self' https://api.stripe.com",
		"frame-ancestors 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP is missing %q\ngot: %s", want, csp)
		}
	}
}

// HSTS on a plain-HTTP response is meaningless, and asserted before the domain
// is fully on HTTPS it locks visitors out of a site that cannot serve them.
func TestHSTSOnlyOverTLS(t *testing.T) {
	plain := get(t, router(t, true), http.MethodGet, "/api/health", nil)
	if got := plain.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS set on a plain HTTP response: %q", got)
	}

	forwarded := get(t, router(t, true), http.MethodGet, "/api/health",
		map[string]string{"X-Forwarded-Proto": "https"})
	if forwarded.Header().Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS on a request Caddy forwarded over TLS")
	}
	// Served from the bare domain, includeSubDomains would bind every other
	// name under it to HTTPS for a year.
	if got := forwarded.Header().Get("Strict-Transport-Security"); strings.Contains(got, "includeSubDomains") {
		t.Errorf("HSTS covers subdomains: %q", got)
	}

	// ...and the header is not believed when nothing trustworthy sets it.
	direct := get(t, router(t, false), http.MethodGet, "/api/health",
		map[string]string{"X-Forwarded-Proto": "https"})
	if got := direct.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS set from a client-supplied header with no proxy: %q", got)
	}
}

// The one that protects the owner's revenue.
//
// POST /api/bookings needs no account and no payment, and each call takes a
// room off sale for the hold TTL. With seven rooms and no limit, a loop holds
// the whole inn indefinitely.
func TestBookingsAreRateLimitedHarderThanReads(t *testing.T) {
	h := router(t, false)

	// The burst is allowed: a guest booking two rooms and retrying a mistake
	// must never see this.
	for i := range bookingBurst {
		rec := get(t, h, http.MethodPost, "/api/bookings", nil)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d of the allowed burst was rate limited", i+1)
		}
	}

	rec := get(t, h, http.MethodPost, "/api/bookings", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a script past the burst answered %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After on a 429; a well-behaved client cannot tell how long to wait")
	}

	// Reads are on their own, far looser bucket and are unaffected.
	if read := get(t, h, http.MethodGet, "/api/health", nil); read.Code != http.StatusOK {
		t.Errorf("reads answered %d after the booking limit bit, want 200", read.Code)
	}
}

// Rate limiting is only worth anything if the key cannot be chosen by the
// caller. chi's middleware.RealIP took the first X-Forwarded-For entry, which
// is whatever the client sent — Caddy appends rather than replaces — so a new
// header value per request bought a fresh bucket every time.
func TestRateLimitKeyCannotBeSpoofed(t *testing.T) {
	h := router(t, true)

	// Same real client, a different invented address on every request.
	spoof := func(i int) map[string]string {
		return map[string]string{"X-Forwarded-For": "10.0.0." + string(rune('0'+i%10)) + ", 203.0.113.7"}
	}

	var limited bool
	for i := range bookingBurst + 3 {
		if get(t, h, http.MethodPost, "/api/bookings", spoof(i)).Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Error("a caller changed X-Forwarded-For per request and was never limited")
	}
}

// The bucket refills, or a guest who hit the limit once is locked out for the
// rest of the process's life.
func TestBucketRefillsOverTime(t *testing.T) {
	l := newLimiter(time.Second, 2)
	now := time.Now()

	// Two calls, not one condition: each takes a token, and the burst is two.
	first, second := l.allow("guest", now), l.allow("guest", now)
	if !first || !second {
		t.Fatal("the burst itself was refused")
	}
	if l.allow("guest", now) {
		t.Fatal("a third request inside the same instant was allowed")
	}

	if !l.allow("guest", now.Add(time.Second)) {
		t.Error("no token a full interval later")
	}

	// Refill is capped at the burst rather than accumulating forever.
	l.allow("guest", now.Add(time.Hour))
	l.allow("guest", now.Add(time.Hour))
	if l.allow("guest", now.Add(time.Hour)) {
		t.Error("an idle hour banked more than the burst")
	}
}

// A steady stream inside one interval must not keep pushing the refill clock
// forward and earn free tokens.
func TestSteadyStreamDoesNotRefillForFree(t *testing.T) {
	l := newLimiter(time.Second, 1)
	now := time.Now()

	if !l.allow("guest", now) {
		t.Fatal("the first request was refused")
	}
	for i := range 20 {
		if l.allow("guest", now.Add(time.Duration(i)*50*time.Millisecond)) {
			t.Fatalf("request at +%dms was allowed; the bucket refilled early", i*50)
		}
	}
}

// An IPv6 caller has a /64 at the least, which is 2^64 addresses. Keyed on the
// whole address, every one of them is a fresh bucket and the booking limit
// that keeps a loop from holding the inn is worth nothing on a network with an
// AAAA record. Neighbours in a /64 share one bucket.
func TestIPv6NeighboursShareARateLimitBucket(t *testing.T) {
	h := router(t, true)

	// The same /64, a different address on every request, forwarded the way
	// Caddy forwards the real client as the last hop.
	hop := func(i int) map[string]string {
		return map[string]string{"X-Forwarded-For": "2001:db8:1:2::" + strconv.Itoa(i+1)}
	}

	var limited bool
	for i := range bookingBurst + 3 {
		if get(t, h, http.MethodPost, "/api/bookings", hop(i)).Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Error("a caller walked through a /64 one address at a time and was never limited")
	}

	// And a different /64 is a different caller: it is not limited by the
	// first one having been.
	if got := get(t, h, http.MethodPost, "/api/bookings",
		map[string]string{"X-Forwarded-For": "2001:db8:9:9::1"}).Code; got == http.StatusTooManyRequests {
		t.Error("a caller on a different /64 was limited by its neighbour's traffic")
	}
}

func TestLimiterKeyFoldsIPv6OntoItsPrefix(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"203.0.113.7", "203.0.113.7"},
		{"::ffff:203.0.113.7", "203.0.113.7"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::"},
		{"2001:db8:1:2::1", "2001:db8:1:2::"},
		{"not an address", "not an address"},
	} {
		if got := limiterKey(tc.in); got != tc.want {
			t.Errorf("limiterKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The public forms have their own allowance, tighter than the readers'. Every
// message lands in the owner's list and on the owner's phone, and forty in a
// burst is a handset buzzing for the evening.
func TestInquiriesHaveTheirOwnAllowance(t *testing.T) {
	h := router(t, false)

	var limited bool
	for range inquiryBurst + 2 {
		if get(t, h, http.MethodPost, "/api/inquiries", nil).Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatalf("%d inquiries from one address and none was limited", inquiryBurst+2)
	}
	if inquiryBurst >= apiBurst {
		t.Errorf("inquiry burst %d is not tighter than the readers' %d", inquiryBurst, apiBurst)
	}

	// A read from the same address still works: the inquiry limit is its own
	// bucket, not the readers' drained.
	if read := get(t, h, http.MethodGet, "/api/health", nil); read.Code != http.StatusOK {
		t.Errorf("reads answered %d after the inquiry limit bit, want 200", read.Code)
	}
}

// The features nothing here uses are switched off in the browser, and the
// window is cut off from whatever opened it.
func TestUnusedBrowserFeaturesAreSwitchedOff(t *testing.T) {
	rec := get(t, router(t, false), http.MethodGet, "/", nil)

	policy := rec.Header().Get("Permissions-Policy")
	for _, want := range []string{"camera=()", "microphone=()", "geolocation=()", "payment=("} {
		if !strings.Contains(policy, want) {
			t.Errorf("Permissions-Policy is missing %q\ngot: %s", want, policy)
		}
	}
	if got := rec.Header().Get("Cross-Origin-Opener-Policy"); got != "same-origin-allow-popups" {
		t.Errorf("Cross-Origin-Opener-Policy = %q, want same-origin-allow-popups", got)
	}
	if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "" {
		t.Errorf("Cross-Origin-Resource-Policy = %q; it would block the email letterhead", got)
	}
}

// Which commit is live is answered by the site itself, for the deploy script
// and for anyone checking from outside.
func TestHealthSaysWhichRevisionIsRunning(t *testing.T) {
	rec := get(t, router(t, false), http.MethodGet, "/api/health", nil)

	var body struct {
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decoding health: %v", err)
	}
	if body.Revision == "" || body.Revision != config.Revision() {
		t.Errorf("revision = %q, want %q", body.Revision, config.Revision())
	}
}
