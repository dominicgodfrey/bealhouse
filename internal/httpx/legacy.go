package httpx

import (
	"net/http"
	"strings"
)

// The inn's previous site was WordPress, with the MotoPress booking plugin, at
// the address this one replaces. Its pages are in search results, in other
// sites' links and in emails the plugin sent to past guests, and on the day the
// domain moves every one of them would otherwise land on a 404.
//
// So the addresses that have a counterpart here get a permanent redirect to it,
// and WordPress's own machinery gets a 410: it is gone for good, and saying so
// lets a crawler drop it at once rather than retrying a 404 for months.
//
// The list is the old site's own sitemaps as crawled on 2026-12-15 (pages, the
// seven rooms, and the plugin's categories, tags and facilities), plus the
// paths every WordPress site has. It is matched before the SPA fallback and
// only there, so no route of this site can be shadowed by it, and only for GET
// and HEAD.
//
// Pages whose address did not change (/events/, /local-area/, /restaurant/)
// are not here: the trailing slash serves the same page under the same
// canonical, so a hop would buy nothing.

// legacyRule is one old address, or one whole old directory, and where it went.
type legacyRule struct {
	path string // lower case, no trailing slash
	tree bool   // also everything under path/
	to   string // empty means 410 Gone
}

var legacyRules = []legacyRule{
	// The rooms list, its archive, and the plugin's taxonomy pages, which were
	// lists of rooms too.
	{path: "/accommodations", to: "/rooms"},
	{path: "/accommodation-category", tree: true, to: "/rooms"},
	{path: "/accommodation-tag", tree: true, to: "/rooms"},
	{path: "/accommodation-facility", tree: true, to: "/rooms"},

	// The seven rooms. Two changed slug as well as directory.
	{path: "/accommodation/mrs-beals-suite", to: "/rooms/mrs-beals-suite"},
	{path: "/accommodation/garden-suite", to: "/rooms/garden-suite"},
	{path: "/accommodation/flume-room", to: "/rooms/flume"},
	{path: "/accommodation/rose-chamber", to: "/rooms/rose-chamber"},
	{path: "/accommodation/washington-room", to: "/rooms/washington-room"},
	{path: "/accommodation/blue-room", to: "/rooms/blue-room"},
	{path: "/accommodation/backlavender_room_two-bedroom-suite", to: "/rooms/back-lavender"},
	// The archive, and any room page not named above: the list is the best
	// guess. After the seven, because the first rule that matches wins.
	{path: "/accommodation", tree: true, to: "/rooms"},

	// Pages that changed address. The contact page's details and form are on
	// /about now.
	{path: "/terms-and-conditions", to: "/policies"},
	{path: "/about-us", to: "/about"},
	{path: "/contact", to: "/about"},
	// What Cloudflare, in front of the old site, put in place of the email
	// address on its pages, so a copy of the contact page links here for it.
	{path: "/cdn-cgi/l/email-protection", to: "/about"},
	{path: "/index.php", to: "/"},

	// The booking plugin's pages. A booking starts at the search on the front
	// page now. A past guest following an old cancellation link wants a person,
	// and the telephone and the form are on /about.
	{path: "/reservations-coming-soon", to: "/"},
	{path: "/search-results", to: "/"},
	{path: "/booking-confirmation", tree: true, to: "/"},
	{path: "/my-account", tree: true, to: "/"},
	{path: "/booking-cancellation", tree: true, to: "/about"},

	// The old sitemaps, so the ones saved in Search Console land on the new one.
	{path: "/sitemap_index.xml", to: "/sitemap.xml"},
	{path: "/page-sitemap.xml", to: "/sitemap.xml"},
	{path: "/mphb_room_type-sitemap.xml", to: "/sitemap.xml"},
	{path: "/post-archive-sitemap.xml", to: "/sitemap.xml"},
	{path: "/mphb_room_type_category-sitemap.xml", to: "/sitemap.xml"},
	{path: "/mphb_room_type_tag-sitemap.xml", to: "/sitemap.xml"},
	{path: "/mphb_room_type_facility-sitemap.xml", to: "/sitemap.xml"},
	{path: "/wp-sitemap.xml", to: "/sitemap.xml"},
	{path: "/sitemap.rss", to: "/sitemap.xml"},

	// WordPress itself: gone. The old photographs under /wp-content/uploads
	// included — they were re-uploaded here under new names, and an image
	// search result pointing at the old file is better dropped than redirected
	// to a page.
	{path: "/wp-content", tree: true},
	{path: "/wp-includes", tree: true},
	{path: "/wp-json", tree: true},
	{path: "/wp-admin", tree: true},
	{path: "/wp-login.php"},
	{path: "/xmlrpc.php"},
	{path: "/feed", tree: true},
	{path: "/comments/feed", tree: true},
}

// legacyTarget finds the rule for a request path: where it moved to, or "" and
// gone=true for an address that is gone for good. ok is false when the path is
// not an old address at all.
//
// Lower-cased and with any trailing slash dropped, because WordPress linked the
// slash form and people type both.
func legacyTarget(path string) (to string, gone, ok bool) {
	p := strings.ToLower(path)
	if p != "/" {
		p = strings.TrimRight(p, "/")
	}
	for _, rule := range legacyRules {
		if p == rule.path || (rule.tree && strings.HasPrefix(p, rule.path+"/")) {
			return rule.to, rule.to == "", true
		}
	}
	return "", false, false
}

// legacy answers the old site's addresses before next sees them. The query
// string is dropped on purpose: the old plugin's links carry its own booking
// keys in it, and they mean nothing here.
func legacy(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		to, gone, ok := legacyTarget(r.URL.Path)
		switch {
		case !ok:
			next(w, r)
		case gone:
			http.Error(w, "Gone", http.StatusGone)
		default:
			http.Redirect(w, r, to, http.StatusMovedPermanently)
		}
	}
}
