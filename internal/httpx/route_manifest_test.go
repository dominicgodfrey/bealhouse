package httpx

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The server answers 404 for an address the single-page app has no screen for
// (spaRoute), so the two lists of routes have to agree. They were kept equal by
// hand: a route added to web/src/main.tsx alone loaded fine by clicking through
// and 404'd on a direct visit or a shared link. This reads the routes out of
// main.tsx itself and checks the server knows every one.
func TestEveryRouteInTheAppIsOneTheServerServes(t *testing.T) {
	src, err := os.ReadFile("../../web/src/main.tsx")
	if err != nil {
		t.Fatalf("reading the app's routes: %v", err)
	}

	found := regexp.MustCompile(`<Route\s+path="([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(found) < 10 {
		t.Fatalf("found only %d routes in main.tsx; has the route syntax changed?", len(found))
	}

	for _, m := range found {
		path := m[1]
		if !strings.HasPrefix(path, "/") {
			// A child of /admin: everything under /admin is served.
			path = "/admin/" + path
		}
		// A parameter stands for any one segment.
		example := regexp.MustCompile(`:[A-Za-z]+`).ReplaceAllString(path, "x1")
		if !spaRoute(example) {
			t.Errorf("main.tsx has a screen at %s, but the server would answer %s with a 404", m[1], example)
		}
	}
}
