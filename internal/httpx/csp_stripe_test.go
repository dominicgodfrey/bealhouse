package httpx

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// directive is one CSP directive's sources, in the order they were sent.
func directive(csp, name string) []string {
	for _, part := range strings.Split(csp, ";") {
		if fields := strings.Fields(part); len(fields) > 0 && fields[0] == name {
			return fields[1:]
		}
	}
	return nil
}

// The policy allows what Stripe says its card form needs with Link switched on
// (docs.stripe.com/security/guide, "Stripe.js" and "Link"), and everything else
// the pages load.
//
// Link is one of the payment methods the inn turns on, and the Payment Element
// offers it inside the card form. Its sign-in is a frame from link.com. With
// that missing from the policy the browser refuses the frame, and nothing but
// the guest's own browser console says so: no request reaches this server.
func TestThePolicyAllowsWhatTheCardFormAndThePagesLoad(t *testing.T) {
	rec := get(t, router(t, false), http.MethodGet, "/api/health", nil)
	csp := rec.Header().Get("Content-Security-Policy")

	for name, sources := range map[string][]string{
		"script-src": {"'self'", "https://js.stripe.com", "https://*.js.stripe.com"},
		"frame-src": {
			"https://js.stripe.com", "https://*.js.stripe.com", // the card fields
			"https://hooks.stripe.com",               // 3-D Secure
			"https://link.com", "https://*.link.com", // Link's sign-in
			"https://www.openstreetmap.org", // the About page's map
		},
		"connect-src": {
			"'self'", "https://api.stripe.com",
			"https://link.com", "https://*.link.com",
		},
		// Wallet and card logos, and photographs the owner links to.
		"img-src":   {"'self'", "data:", "https:"},
		"font-src":  {"'self'"},
		"style-src": {"'self'", "'unsafe-inline'"},
	} {
		got := directive(csp, name)
		for _, want := range sources {
			if !slices.Contains(got, want) {
				t.Errorf("%s does not allow %s; it is %v", name, want, got)
			}
		}
	}

	// Stripe starts frames on *.js.stripe.com where the policy lets it. The
	// wallet buttons live in those frames, so a frame allowed there without
	// leave to ask for payment is Apple Pay and Google Pay gone.
	for _, origin := range []string{"https://js.stripe.com", "https://*.js.stripe.com"} {
		if p := rec.Header().Get("Permissions-Policy"); !strings.Contains(p, `"`+origin+`"`) {
			t.Errorf("frames may come from %s but may not ask for payment: %s", origin, p)
		}
	}
}
