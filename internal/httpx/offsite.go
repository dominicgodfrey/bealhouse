package httpx

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// noindexOffSite marks every response `X-Robots-Tag: noindex` when the request
// arrived under a host name that is not SITE_URL's.
//
// The case it is for is the staging address after the swap: while
// new.thebealhouse.com is the canonical origin it is indexed like any other,
// and the moment SITE_URL moves to the apex anything still served there is a
// second copy of the site competing with the first. The header is the one
// signal that covers every response — the pages, robots.txt, the photographs —
// and it needs nobody to remember to add it to the proxy.
//
// The other direction is the expensive mistake, so it is closed off three ways:
// with no SITE_URL (or one that does not parse) nothing is marked, a request
// with no Host is not marked, and the comparison ignores case, the port and a
// trailing dot, so every spelling of the real host is the real host. Caddy
// passes the visitor's Host through to here unchanged (deploy/Caddyfile sets no
// header_up Host), which is what makes r.Host the address they asked for.
func noindexOffSite(siteURL string) func(http.Handler) http.Handler {
	canonical := ""
	if u, err := url.Parse(siteURL); err == nil {
		canonical = normalHost(u.Host)
	}
	return func(next http.Handler) http.Handler {
		if canonical == "" {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if host := normalHost(r.Host); host != "" && host != canonical {
				w.Header().Set("X-Robots-Tag", "noindex")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// normalHost is a Host header or URL host reduced to the name: lower case, no
// port, no trailing dot.
func normalHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}
