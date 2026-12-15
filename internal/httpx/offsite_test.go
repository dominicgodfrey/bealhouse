package httpx

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The staging address, once the site has moved, must not compete with it in a
// search index — and the real address must never be marked, under any spelling
// of its own name. The second half is the one that would cost the inn its
// search presence without anybody noticing, so it is tested at least as hard.
func TestOnlyAHostThatIsNotTheSitesIsMarkedNoindex(t *testing.T) {
	h := NewRouter(Deps{SPA: testSPA(), SiteURL: "https://thebealhouse.com"})

	served := func(host, path string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Header().Get("X-Robots-Tag")
	}

	paths := []string{"/", "/rooms", "/robots.txt", "/nowhere", "/api/rooms"}
	for _, host := range []string{
		"thebealhouse.com", "TheBealHouse.com", "thebealhouse.com:443",
		"thebealhouse.com.", "", // no Host at all is not evidence of anything
	} {
		for _, path := range paths {
			if got := served(host, path); got != "" {
				t.Errorf("Host %q, %s: marked %q; the real site must never be", host, path, got)
			}
		}
	}
	for _, host := range []string{"new.thebealhouse.com", "www.thebealhouse.com", "127.0.0.1:8080"} {
		for _, path := range paths {
			if got := served(host, path); !strings.Contains(got, "noindex") {
				t.Errorf("Host %q, %s: X-Robots-Tag is %q, want noindex", host, path, got)
			}
		}
	}

	// With no SITE_URL there is no canonical host to compare with, so nothing
	// is marked — a laptop, a test, a misconfigured box all stay as they were.
	bare := NewRouter(Deps{SPA: testSPA()})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "anything.example"
	rec := httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Robots-Tag"); got != "" {
		t.Errorf("with no SITE_URL a page was marked %q", got)
	}

	// A development origin with a port is its own host too.
	dev := NewRouter(Deps{SPA: testSPA(), SiteURL: "http://localhost:8080"})
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost:8080"
	rec = httptest.NewRecorder()
	dev.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Robots-Tag"); got != "" {
		t.Errorf("localhost:8080 under SITE_URL http://localhost:8080 was marked %q", got)
	}
}

// Google and Bing render the page, obey robots.txt for the fetches it makes,
// and React replaces the served body on its first render. So the reads the
// public pages make have to be allowed, or the indexed page is an error in
// place of the rooms — while the bookings, the console and every write stay
// closed. Evaluated the way RFC 9309 says a crawler must: the longest matching
// rule wins, and Allow wins a tie.
func TestRobotsLetsThePagesFetchTheirDataAndNothingElse(t *testing.T) {
	rec := httptest.NewRecorder()
	robotsTXT("https://bealhouse.test")(rec, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	rules := parseRobots(t, rec.Body.String())

	for path, want := range map[string]bool{
		"/":                         true,
		"/rooms/flume":              true,
		"/api/rooms":                true,
		"/api/rooms/flume":          true,
		"/api/calendar":             true,
		"/api/copy/home":            true,
		"/api/menu":                 true,
		"/api/events":               true,
		"/api/attractions":          true,
		"/api/policies":             true,
		"/api":                      false,
		"/api/health":               false,
		"/api/availability":         false,
		"/api/bookings":             false,
		"/api/bookings/BH-X/manage": false,
		"/api/admin/session":        false,
		"/api/inquiries":            false,
		"/admin":                    false,
		"/book/flume":               false,
		"/bookings/BH-X":            false,
		"/search":                   false,
	} {
		if got := allowed(rules, path); got != want {
			t.Errorf("robots.txt allows %s: %v, want %v", path, got, want)
		}
	}
}

type robotsRule struct {
	allow bool
	path  string
}

func parseRobots(t *testing.T, body string) []robotsRule {
	t.Helper()
	var rules []robotsRule
	scan := bufio.NewScanner(strings.NewReader(body))
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "allow":
			rules = append(rules, robotsRule{true, strings.TrimSpace(value)})
		case "disallow":
			rules = append(rules, robotsRule{false, strings.TrimSpace(value)})
		}
	}
	return rules
}

func allowed(rules []robotsRule, path string) bool {
	best, verdict := -1, true
	for _, rule := range rules {
		if !strings.HasPrefix(path, rule.path) {
			continue
		}
		if n := len(rule.path); n > best || (n == best && rule.allow) {
			best, verdict = n, rule.allow
		}
	}
	return verdict
}
