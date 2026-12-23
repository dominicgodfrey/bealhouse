package httpx

import (
	"bytes"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// serveSPA serves the embedded Vite build, falling back to index.html so that
// client-side routes (/rooms/:slug, /admin/...) survive a hard refresh.
//
// On that fallback it writes the page's own <head> into the document first
// (decision #3, see meta.go). The SPA is one file for every address, so a
// crawler that does not run JavaScript would otherwise read the same empty
// shell for the home page, every room and the restaurant alike.
func serveSPA(dist fs.FS, meta *siteMeta) http.HandlerFunc {
	if dist == nil {
		return notBuilt
	}
	index, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return notBuilt
	}

	files := http.FileServerFS(dist)
	shell := newShell(index)
	shell.fonts = fontPreloads(dist)

	return func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")

		// A real file: an asset, the favicon, the logo. Served as it is.
		if stat, err := fs.Stat(dist, path); err == nil && path != "" && !stat.IsDir() {
			// Vite fingerprints everything under /assets, so those are
			// immutable. Nothing else built is.
			if strings.HasPrefix(path, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			files.ServeHTTP(w, r)
			return
		}

		// A file that is not there is a 404, never the document. Under /assets
		// that is a stale tab asking for last deploy's chunk, which must fail as
		// a missing script rather than as HTML the browser refuses to run as a
		// module. Anywhere else, an address ending in a file name (favicon.ico,
		// apple-touch-icon.png) is a request for a file, and no route in the SPA
		// is spelt like one.
		if strings.HasPrefix(path, "assets/") || looksLikeFile(path) {
			http.NotFound(w, r)
			return
		}

		// Everything else is a client-side route and gets the document, with
		// this route's head in it.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")

		body, found := shell.render(r, meta)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		// An address that names nothing still gets the document, because that
		// is what renders the SPA's "not found" page with a way back, but under
		// a 404 so nothing indexes it as a page.
		if !found {
			w.WriteHeader(http.StatusNotFound)
		}
		// net/http drops the body of a HEAD response itself, so this is the
		// same code path for both methods the fallback answers.
		w.Write(body)
	}
}

// shell is index.html split at the point the head is written into.
//
// Split once at startup rather than searched per request: the document is a few
// hundred bytes and never changes for the life of the process, and doing the
// work here means a malformed one is a line in the startup log rather than a
// surprise on the first request.
type shell struct {
	head []byte // everything before </head>, with Vite's static <title> removed
	mid  []byte // </head> through <div id="root">
	tail []byte // everything after it
	full []byte // the document untouched, for when it could not be split

	// fonts is the <link rel="preload"> for each of the public site's two
	// webfonts, written into every head but the console's (fontPreloads).
	fonts []byte
}

// latinFont matches the two files every public page is set in: Karla and
// Fraunces, latin subset, fingerprinted by Vite (web/src/index.css). The
// latin-ext files are left to the stylesheet's unicode-range, which fetches
// them only for a page that has a character in them.
var latinFont = regexp.MustCompile(`^(karla|fraunces)-latin-[A-Za-z0-9_-]+\.woff2$`)

// fontPreloads finds the webfonts in the build and writes a preload for each.
//
// Without it the browser learns it needs a font only once it has the
// stylesheet and has laid text out, and then paints the page in the fallback
// face and swaps: every heading and line re-wraps a moment after the first
// paint, which a phone measured as layout shift on every public page (A11Y-6).
// Read from the build rather than named in index.html, because the names
// change with the files' contents, and only the server knows which pages are
// the console's.
func fontPreloads(dist fs.FS) []byte {
	entries, err := fs.ReadDir(dist, "assets")
	if err != nil {
		return nil
	}
	var out bytes.Buffer
	for _, e := range entries {
		// Vite's hashes are base64url and can hold a hyphen, so the pattern
		// alone would also take karla-latin-ext-….
		if latinFont.MatchString(e.Name()) && !strings.Contains(e.Name(), "-latin-ext-") {
			// crossorigin even on the same origin: fonts are always fetched in
			// CORS mode, and a preload without it is a second download.
			fmt.Fprintf(&out, `<link rel="preload" href="/assets/%s" as="font" type="font/woff2" crossorigin>`, e.Name())
		}
	}
	return out.Bytes()
}

// staticTitle matches the placeholder <title> Vite's index.html carries.
//
// It has to go, or every page would have two: the browser takes the first and a
// crawler is entitled to take either, which is exactly the sort of thing that
// works in testing and puts "The Beal House" on all seven room results.
var staticTitle = regexp.MustCompile(`(?is)<title>.*?</title>`)

// rootElement matches the element React mounts into, which is where the
// server-rendered body goes (prerender.go). Written by hand in
// web/index.html, so the spelling is this repository's, but matched loosely
// because a build tool is entitled to reformat the document it emits.
var rootElement = regexp.MustCompile(`(?is)<div[^>]*\bid=["']root["'][^>]*>`)

func newShell(index []byte) shell {
	// Case-insensitive because the tag is the build tool's to spell, and a
	// document that cannot be split is served exactly as it is rather than
	// mangled — the site still works, it just has no server-rendered head.
	at := bytes.Index(bytes.ToLower(index), []byte("</head>"))
	if at < 0 {
		slog.Warn("index.html has no </head>; serving it without per-route metadata")
		return shell{full: index}
	}

	// The second split, at the opening tag of the element React mounts into.
	// Its absence costs the served body and nothing else: the head is the half
	// that decides what a page is called, and a document with no root element
	// is one this build tool has stopped producing.
	rest := index[at:]
	root := rootElement.FindIndex(rest)
	if root == nil {
		slog.Warn(`index.html has no <div id="root">; serving it without a rendered body`)
		return shell{
			head: staticTitle.ReplaceAll(index[:at], nil),
			mid:  rest,
		}
	}

	return shell{
		head: staticTitle.ReplaceAll(index[:at], nil),
		mid:  rest[:root[1]],
		tail: rest[root[1]:],
	}
}

// looksLikeFile reports whether the last segment of a path has a file
// extension. No route in web/src/main.tsx does, and room slugs and booking
// codes are letters, digits and hyphens.
//
// .php, .html and .htm are the names of pages, not of files a page asks for:
// an address like /rooms.html is one a person typed or a directory printed, and
// whoever follows it gets the "not found" page, with the rooms and the
// telephone number on it, rather than a line of plain text.
func looksLikeFile(path string) bool {
	last := path[strings.LastIndex(path, "/")+1:]
	dot := strings.LastIndex(last, ".")
	if dot <= 0 || dot == len(last)-1 {
		return false
	}
	switch strings.ToLower(last[dot:]) {
	case ".php", ".html", ".htm":
		return false
	}
	return true
}

// render writes the document for a request, and reports whether the address
// names a page at all (false means serve it under a 404).
func (s shell) render(r *http.Request, meta *siteMeta) ([]byte, bool) {
	if s.full != nil {
		return s.full, true
	}

	var head, body []byte
	found := true
	if meta != nil {
		page := meta.forPath(r.Context(), canonicalPath(r.URL.Path))
		found = !page.NotFound

		rendered, err := page.render()
		if err != nil {
			// The visible page does not depend on any of this. Losing the head
			// is a search-engine problem; failing the request is everybody's.
			slog.Error("rendering page metadata", "err", err, "path", r.URL.Path)
		}
		head = rendered

		// Inside <div id="root">, so React clears it on its first render and a
		// visitor never sees two copies of the page. A reader that runs no
		// JavaScript keeps it, which is the whole point (prerender.go).
		body = page.renderBody()
	}

	// The console is set in faces already on the machine and never renders
	// .site, so a preload there would be a hundred kilobytes it never uses.
	var fonts []byte
	if p := strings.ToLower(r.URL.Path); p != "/admin" && !strings.HasPrefix(p, "/admin/") {
		fonts = s.fonts
	}

	out := make([]byte, 0, len(s.head)+len(fonts)+len(head)+len(s.mid)+len(body)+len(s.tail))
	out = append(out, s.head...)
	out = append(out, fonts...)
	out = append(out, head...)
	out = append(out, s.mid...)
	out = append(out, body...)
	return append(out, s.tail...), found
}

func notBuilt(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "SPA not built; run `make web` (or `npm run build` in web/) and rebuild",
	})
}
