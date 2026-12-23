package httpx

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
)

// recoverPanics turns a panicking handler into a 500 and an error in the log
// (P7-OPS-1).
//
// It stands where chi's Recoverer stood and answers exactly as that did: a 500
// with no body, nothing written on an Upgrade request, and
// http.ErrAbortHandler passed on so net/http can drop the connection the way
// the handler asked. What changes is where the report goes. Recoverer printed
// a coloured stack to stderr, which is several dozen unstructured lines in the
// journal and nothing in Sentry, whose floor is an slog record at error level;
// the failure nobody anticipated was the one nobody would hear about. This
// logs one record through slog with the stack in it, so it reaches both.
//
// The path and not the URL, for the reason logRequestError gives: a manage
// link's query is a capability.
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}

			slog.Error("panic serving a request",
				"panic", fmt.Sprint(p),
				"method", r.Method,
				"path", r.URL.Path,
				"request_id", middleware.GetReqID(r.Context()),
				"stack", string(debug.Stack()),
			)

			if r.Header.Get("Connection") != "Upgrade" {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

// clientIP resolves who a request is from, for rate limiting and abuse logging.
//
// chi's middleware.RealIP used to do this and was replaced, because it takes the
// **first** entry of X-Forwarded-For. That entry is whatever the client sent:
// Caddy appends the peer it saw rather than replacing the header, so a caller
// who sets `X-Forwarded-For: 1.2.3.4` arrives as `1.2.3.4, <real client>` and
// the first value is the attacker's choice. Anything keyed on it — a rate limit
// above all — is then bypassed by sending a different header each time.
//
// The last entry is the one the trusted proxy appended, so that is the one to
// read, and only when the deployment actually has a proxy in front of it.
// Without BEHIND_PROXY the header is ignored entirely: an app on a public port
// has no trustworthy way to tell a forwarded address from an invented one.
func clientIP(r *http.Request, behindProxy bool) string {
	if behindProxy {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			hops := strings.Split(fwd, ",")
			if last := strings.TrimSpace(hops[len(hops)-1]); last != "" {
				return last
			}
		}
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limiterKey is the address as the rate limiter counts it.
//
// An IPv4 address is itself. An IPv6 address is folded onto its /64, because
// that is the smallest allocation anybody is handed — a home connection, a VPS
// — and every address inside it is one caller. Keyed on the full address, a
// caller with a /64 has 2^64 fresh buckets to walk through, and the booking
// limit that keeps a loop from holding the whole inn is worth nothing on a
// network with an AAAA record. Folding costs a household sharing a /64 one
// bucket between them, which is what an IPv4 household already gets behind
// its NAT.
//
// Anything that does not parse is used as it is: a bucket under a strange key
// is still a bucket, where dropping the request would be an outage caused by a
// malformed header.
func limiterKey(addr string) string {
	ip := net.ParseIP(addr)
	if ip == nil {
		return addr
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String()
}

// contentSecurityPolicy is written for what the app actually loads.
//
// The Vite build emits one external module script and one stylesheet with no
// inline script, so 'self' is enough without any unsafe-inline escape hatch for
// scripts. The Stripe entries are the ones its security guide lists for Stripe.js
// and for Link (docs.stripe.com/security/guide): js.stripe.com serves the script,
// and the card fields and any 3-D Secure challenge are iframes from there and
// from hooks.stripe.com. *.js.stripe.com is where Stripe.js starts some of those
// frames when it may. link.com is Link's sign-in, inside the card form of anybody
// who has an account with it. What the browser refuses here says so in the
// guest's own console and nowhere else.
//
// style-src keeps 'unsafe-inline' because React writes style attributes, which
// this directive governs; script-src deliberately does not.
//
// openstreetmap.org is in frame-src for the About page's map: one entry, no
// key, and no third-party JavaScript on a page that also has a form on it.
// Google Maps would have wanted script-src too — a larger hole for the same pin.
const contentSecurityPolicy = "default-src 'self'; " +
	"base-uri 'self'; " +
	"object-src 'none'; " +
	"frame-ancestors 'none'; " +
	"form-action 'self'; " +
	"img-src 'self' data: https:; " +
	"font-src 'self' data:; " +
	"style-src 'self' 'unsafe-inline'; " +
	"script-src 'self' https://js.stripe.com https://*.js.stripe.com; " +
	"frame-src https://js.stripe.com https://*.js.stripe.com https://hooks.stripe.com " +
	"https://link.com https://*.link.com https://www.openstreetmap.org; " +
	"connect-src 'self' https://api.stripe.com https://link.com https://*.link.com"

// permissionsPolicy switches off the browser features nothing here uses.
//
// The page has no reason to ask for a camera, a microphone or a location, and
// saying so means a script that somehow ran here could not either. Payment is
// left to this origin and Stripe's: the Payment Element's wallet buttons —
// Apple Pay, Google Pay — use the Payment Request API from inside the Stripe
// iframe, and a policy that denied it would fail those silently. Every origin
// the policy above lets Stripe's frames come from is therefore named here too.
//
// Cross-Origin-Resource-Policy is deliberately not set. Its only useful value
// here would be same-origin, and the letterhead in every email is an <img>
// pointing at this origin from whatever client renders the message — which is
// exactly the cross-origin no-cors load that header refuses.
const permissionsPolicy = "camera=(), microphone=(), geolocation=(), " +
	`payment=(self "https://js.stripe.com" "https://*.js.stripe.com")`

// secureHeaders sets the headers that cost nothing and prevent whole classes of
// problem.
//
// HSTS only on a request that actually arrived over TLS, which is the rule that
// keeps it from being a foot-gun: asserted on a plain-HTTP response it would be
// ignored, and asserted before the domain is fully on HTTPS it would lock
// visitors out of a site that cannot yet serve them.
func secureHeaders(behindProxy bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Content-Security-Policy", contentSecurityPolicy)
			h.Set("Permissions-Policy", permissionsPolicy)

			// Cuts the window off from anything that opened it, so a page that
			// reached this site through window.open cannot script it back.
			// allow-popups rather than plain same-origin, because a 3-D Secure
			// challenge or a wallet sheet may open one and must be able to
			// return.
			h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")

			// This host only, and no includeSubDomains. Once SITE_URL is the
			// bare domain, includeSubDomains would bind every name under it —
			// the inn's webmail, whatever else the domain has accumulated — to
			// HTTPS for a year, and nothing here can know whether each of
			// those serves it. Nothing here wants preload either.
			if isHTTPS(r, behindProxy) {
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}

			next.ServeHTTP(w, r)
		})
	}
}

// isHTTPS reports whether the guest's connection was encrypted, which behind a
// TLS-terminating proxy is only knowable from the header Caddy sets.
func isHTTPS(r *http.Request, behindProxy bool) bool {
	if r.TLS != nil {
		return true
	}
	return behindProxy && r.Header.Get("X-Forwarded-Proto") == "https"
}
