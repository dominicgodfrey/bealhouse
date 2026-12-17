package httpx

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// The server-rendered head (decision #3).
//
// What is worth asserting here is not that a title appears. It is the three
// ways this feature does damage if it is wrong: it publishes a sentence the
// owner never wrote, it puts the booking flow in a search index, or it becomes
// the one place on the public site where text typed into the console reaches
// the document unescaped.
//
// These run inside a rolled-back transaction, so they can write menu rows and
// page copy freely and leave the developer's database alone. Nothing here
// commits, so none of it needs testdb.Exclusive or a calendar window.

func meta(t *testing.T, siteURL string) (*siteMeta, pgx.Tx) {
	t.Helper()
	tx := testdb.Tx(t, testdb.Connect(t))
	return &siteMeta{
		q: db.New(tx),
		ops: console.New(tx, nil, console.Letterhead{},
			console.Processor{Gateway: gateway.Disabled{}}),
		siteURL: siteURL,
	}, tx
}

// page serves one address through the real SPA handler and returns the
// document, so what is asserted below is the bytes a crawler receives rather
// than a struct on the way there.
func page(t *testing.T, m *siteMeta, path string) string {
	t.Helper()
	return document(t, m, path, http.StatusOK)
}

// document is page for an address expected to answer some other status — a 404
// still carries the document, so the SPA can render its "not found" page.
func document(t *testing.T, m *siteMeta, path string, status int) string {
	t.Helper()

	rec := httptest.NewRecorder()
	serveSPA(testSPA(), m)(rec, httptest.NewRequest(http.MethodGet, path, nil))

	if rec.Code != status {
		t.Fatalf("GET %s answered %d, want %d", path, rec.Code, status)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Errorf("GET %s served %q, want HTML", path, got)
	}
	return rec.Body.String()
}

var (
	ldBlock   = regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)
	titleTag  = regexp.MustCompile(`(?is)<title>(.*?)</title>`)
	ogTitle   = regexp.MustCompile(`<meta property="og:title" content="([^"]*)"`)
	descrTag  = regexp.MustCompile(`<meta name="description" content="([^"]*)"`)
	canonTag  = regexp.MustCompile(`<link rel="canonical" href="([^"]*)"`)
	robotsTag = regexp.MustCompile(`<meta name="robots" content="([^"]*)"`)
)

// jsonLD pulls the structured data back out and decodes it, which also proves
// it is valid JSON — a block that is not is worse than no block, because a
// search engine that fails to parse one is entitled to ignore the rest.
func jsonLD(t *testing.T, doc string) []map[string]any {
	t.Helper()

	var out []map[string]any
	for _, match := range ldBlock.FindAllStringSubmatch(doc, -1) {
		var block map[string]any
		if err := json.Unmarshal([]byte(match[1]), &block); err != nil {
			t.Fatalf("JSON-LD did not parse: %v\n%s", err, match[1])
		}
		out = append(out, block)
	}
	return out
}

func only(t *testing.T, re *regexp.Regexp, doc, what string) string {
	t.Helper()

	found := re.FindAllStringSubmatch(doc, -1)
	if len(found) == 0 {
		return ""
	}
	if len(found) > 1 {
		t.Fatalf("the document has %d %s tags; a crawler may read either", len(found), what)
	}
	return found[0][1]
}

// Every marketing page has to be distinguishable from the others, which is the
// entire problem a SPA has: one document, one title, seven room pages that a
// search engine cannot tell apart.
func TestEveryMarketingPageGetsItsOwnHead(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	seen := map[string]string{}
	for _, path := range []string{"/", "/rooms", "/restaurant", "/events", "/about", "/local-area", "/policies"} {
		doc := page(t, m, path)

		title := only(t, ogTitle, doc, "og:title")
		if title == "" {
			t.Errorf("%s has no og:title", path)
		}
		if before, ok := seen[title]; ok {
			t.Errorf("%s and %s share the title %q", before, path, title)
		}
		seen[title] = path

		if got, want := only(t, canonTag, doc, "canonical"), "https://bealhouse.test"+path; got != want {
			t.Errorf("%s canonical is %q, want %q", path, got, want)
		}
		if robots := only(t, robotsTag, doc, "robots"); robots != "" {
			t.Errorf("%s is marked %q; it is a page the inn wants found", path, robots)
		}
	}
}

// Every page names itself in the tab, after the "Beal House" the owner asked it
// to start with: the tab still begins the same way everywhere (it truncates from
// the right), and a screen reader, a bookmark and a search result can tell the
// pages apart.
func TestTheTabNamesThePageAfterTheInn(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	cards, err := roomCards(context.Background(), m.q)
	if err != nil || len(cards) == 0 {
		t.Fatalf("reading the rooms: %v", err)
	}

	for path, want := range map[string]string{
		"/":                       "Beal House · Inn in Littleton, New Hampshire",
		"/rooms":                  "Beal House · Rooms",
		"/rooms/" + cards[0].Slug: "Beal House · " + html.EscapeString(cards[0].Name),
		"/restaurant":             "Beal House · Restaurant",
		"/events":                 "Beal House · Events",
		"/about":                  "Beal House · About us",
		"/local-area":             "Beal House · Local area",
		"/policies":               "Beal House · Policies",
		"/search":                 "Beal House · Available rooms",
		"/book/rose":              "Beal House · Confirm your stay",
		"/bookings/BH-ABCDEF":     "Beal House · Your booking",
		"/bookings/BH-ABCDEF/pay": "Beal House · Payment",
		"/booking/BH-ABCDEF":      "Beal House · Your booking",
		"/admin/today":            "Beal House · Console",
	} {
		if got := only(t, titleTag, page(t, m, path), "<title>"); got != want {
			t.Errorf("%s has the tab title %q, want %q", path, got, want)
		}
	}

	for path, want := range map[string]string{
		"/nowhere":            "Beal House · Page not found",
		"/rooms/no-such-room": "Beal House · Room not found",
	} {
		doc := document(t, m, path, http.StatusNotFound)
		if got := only(t, titleTag, doc, "<title>"); got != want {
			t.Errorf("%s has the tab title %q, want %q", path, got, want)
		}
	}
}

// Vite's index.html ships a static <title>. Left in place every page would have
// two of them: the browser shows the first and a crawler may take either, which
// is the failure that looks fine in a browser and leaves two answers to the
// same question in one document.
func TestTheShellsOwnTitleIsReplacedRatherThanJoined(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	doc := page(t, m, "/local-area")
	if n := strings.Count(strings.ToLower(doc), "<title>"); n != 1 {
		t.Fatalf("the document has %d <title> tags, want exactly 1", n)
	}
	if title := only(t, titleTag, doc, "<title>"); title != "Beal House · Local area" {
		t.Errorf("title is %q; the shell's static one survived", title)
	}
	if og := only(t, ogTitle, doc, "og:title"); !strings.HasPrefix(og, "Local area") {
		t.Errorf("og:title is %q; the page does not name itself", og)
	}
	// ...and the rest of the shell is untouched, or the SPA does not boot.
	if !strings.Contains(doc, `<div id="root">`) || !strings.Contains(doc, "<!doctype html") {
		t.Error("injecting the head damaged the document")
	}
}

// The console is private and the booking flow is one guest's transaction.
// Neither belongs in an index, and /book in particular is a page whose GET
// leads to a hold — a crawler walking it takes real rooms off sale.
func TestTheBookingFlowAndConsoleAreNotIndexed(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	for _, path := range []string{
		"/admin", "/admin/today", "/admin/bookings/ABC123",
		"/search", "/book/rose", "/bookings/ABC123", "/bookings/ABC123/pay",
		"/booking/ABC123", "/health",
	} {
		doc := page(t, m, path)

		if robots := only(t, robotsTag, doc, "robots"); !strings.Contains(robots, "noindex") {
			t.Errorf("%s is marked %q, want noindex", path, robots)
		}
		// No canonical either. A canonical link is a request to index *this*
		// address, which directly contradicts the line above.
		if canon := only(t, canonTag, doc, "canonical"); canon != "" {
			t.Errorf("%s published a canonical URL %q while asking not to be indexed", path, canon)
		}
		if blocks := jsonLD(t, doc); len(blocks) > 0 {
			t.Errorf("%s carries %d structured-data blocks; it describes nothing public", path, len(blocks))
		}
	}
}

// The rule the whole marketing site is built on, applied to the one place it is
// easiest to break: a page with nothing written renders no paragraph, so its
// description must be absent rather than empty. An empty description tag is not
// a smaller version of the right answer — it is a page telling a search engine
// it has nothing to say.
func TestAPageWithNoCopyPublishesNoDescription(t *testing.T) {
	m, tx := meta(t, "https://bealhouse.test")
	ctx := context.Background()

	// Whatever the developer's database happens to hold, this page has none.
	if _, err := tx.Exec(ctx, "DELETE FROM page_copy WHERE slug = 'local-area'"); err != nil {
		t.Fatalf("clearing the page: %v", err)
	}

	doc := page(t, m, "/local-area")
	if strings.Contains(doc, `name="description"`) {
		t.Error("a page nobody has written published a description")
	}

	// ...and the owner's words appear the moment there are some.
	if err := m.ops.SaveCopy(ctx, console.PageCopy{
		Slug: "local-area", Heading: "Our house", Body: "A short history.\n\nAnd a second paragraph.",
	}); err != nil {
		t.Fatalf("saving the copy: %v", err)
	}

	doc = page(t, m, "/local-area")
	if got := only(t, descrTag, doc, "description"); got != "A short history." {
		t.Errorf("description is %q, want the first paragraph alone", got)
	}
}

// The console is a phone, page copy is deliberately plain text with no markdown
// parser, and this is the one place that text becomes markup. If it can escape
// here, the console is a way to put a <script> on the public site — which is
// exactly what storing prose as plain text was meant to prevent.
func TestTheOwnersWordsCannotEscapeTheDocument(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")
	ctx := context.Background()

	const attack = `"><script>alert('xss')</script><p x="`

	if err := m.ops.SaveCopy(ctx, console.PageCopy{Slug: "restaurant", Body: attack}); err != nil {
		t.Fatalf("saving the copy: %v", err)
	}
	// The same string again as a dish, so it is tested on its way into JSON-LD
	// as well as into an attribute. These are different escapers and only one
	// of them being right is the interesting failure.
	if err := m.ops.SaveMenu(ctx, []console.MenuSection{{
		Name:  attack,
		Items: []console.MenuItem{{Name: attack, PriceCents: 1200, Available: true}},
	}}); err != nil {
		t.Fatalf("saving the menu: %v", err)
	}

	doc := page(t, m, "/restaurant")

	if strings.Contains(doc, "<script>alert") {
		t.Fatal("the owner's text reached the document as markup")
	}
	if strings.Count(strings.ToLower(doc), "</script>") != len(ldBlock.FindAllString(doc, -1)) {
		t.Fatal("a </script> in the owner's text closed a block early")
	}

	// It is still the text they typed once it is decoded — escaped, not eaten.
	blocks := jsonLD(t, doc)
	if len(blocks) != 1 {
		t.Fatalf("got %d structured-data blocks, want 1", len(blocks))
	}
	if !strings.Contains(string(mustJSON(t, blocks[0])), "alert") {
		t.Error("the dish name was dropped rather than escaped")
	}
}

// Absolute URLs need an origin. The email letterhead already follows this rule
// and it holds for the same reason here: a canonical or og:image built on a
// guessed origin points somewhere that is not this site.
func TestWithoutAnOriginThereAreNoAbsoluteURLs(t *testing.T) {
	m, _ := meta(t, "")

	doc := page(t, m, "/")
	for _, tag := range []string{"canonical", "og:url", "og:image"} {
		if strings.Contains(doc, tag) {
			t.Errorf("%s was published with no SITE_URL to build it on", tag)
		}
	}
	// The page still describes itself. Losing the origin costs the URLs, not
	// the title and not the structured data.
	if only(t, ogTitle, doc, "og:title") == "" {
		t.Error("no og:title without an origin")
	}
	if len(jsonLD(t, doc)) == 0 {
		t.Error("no structured data without an origin")
	}
}

// A room page is the one somebody arrives at from a search engine, and the
// figures in its structured data are the figures it will be judged on: a price
// in a search result that the room page then contradicts is a complaint at the
// front desk.
func TestARoomPageDescribesThatRoomAtThePriceTheAPIQuotes(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	cards, err := roomCards(context.Background(), m.q)
	if err != nil {
		t.Fatalf("loading the rooms: %v", err)
	}
	if len(cards) == 0 {
		t.Skip("no rooms seeded")
	}
	card := cards[0]

	doc := page(t, m, "/rooms/"+card.Slug)

	// Unescaped before comparing, because the name reaches the document through
	// html/template: a room called "Mrs. Beal's Suite" arrives as
	// `Mrs. Beal&#39;s Suite`, which is the escaping working rather than a bug.
	if title := html.UnescapeString(only(t, ogTitle, doc, "og:title")); !strings.Contains(title, card.Name) {
		t.Errorf("og:title is %q, want the room's name in it", title)
	}

	// The room, and the trail to it. Exactly one of each: a second HotelRoom on
	// one URL is two rooms as far as a search engine is concerned.
	var room map[string]any
	var crumbs int
	for _, block := range jsonLD(t, doc) {
		kind := block["@type"]
		if isA(block, "HotelRoom") {
			kind = "HotelRoom"
		}
		switch kind {
		case "HotelRoom":
			if room != nil {
				t.Fatal("the page publishes two HotelRooms")
			}
			room = block
		case "BreadcrumbList":
			crumbs++
		default:
			t.Errorf("unexpected structured data of type %v", block["@type"])
		}
	}
	if room == nil {
		t.Fatal("the page publishes no HotelRoom")
	}
	if crumbs != 1 {
		t.Errorf("got %d breadcrumb trails, want 1", crumbs)
	}
	if room["name"] != card.Name {
		t.Errorf("name is %v, want %q", room["name"], card.Name)
	}

	// The offer and the card's "from" price agree, in both directions: a room
	// no season prices cannot be sold and must carry no offer at all.
	offer, hasOffer := room["offers"].(map[string]any)
	switch {
	case card.FromCents == nil && hasOffer:
		t.Error("a room with no rate published an offer")
	case card.FromCents != nil && !hasOffer:
		t.Error("a sellable room published no offer")
	case hasOffer:
		if got, want := offer["price"], dollars(*card.FromCents); got != want {
			t.Errorf("offer price is %v, want %q — the same figure the page shows", got, want)
		}
		// offers is a Product property, not a HotelRoom one, and the figure is
		// one night before tax rather than the stay.
		if !isA(room, "Product") {
			t.Errorf("a room with an offer is typed %v; offers is only valid on a Product", room["@type"])
		}
		spec, _ := offer["priceSpecification"].(map[string]any)
		if spec["unitCode"] != "DAY" || spec["valueAddedTaxIncluded"] != false || spec["price"] != offer["price"] {
			t.Errorf("the offer does not say it is a nightly rate before tax: %v", spec)
		}
	}
}

// isA reports whether a block's @type is, or includes, the given type.
func isA(block map[string]any, kind string) bool {
	switch types := block["@type"].(type) {
	case string:
		return types == kind
	case []any:
		for _, t := range types {
			if t == kind {
				return true
			}
		}
	}
	return false
}

// An Event's location must carry its address on the page itself: a search
// engine does not follow the inn's @id to the home page, and an event with no
// address is not eligible to appear as one. It still names the same house.
func TestAnEventSaysWhereItIsOnItsOwnPage(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")
	ctx := context.Background()

	if err := m.ops.SaveEvents(ctx, []console.Event{{
		Title:     "Wine dinner",
		HappensOn: console.Today().AddDate(0, 0, 20).Format("2006-01-02"),
		Published: true,
	}}); err != nil {
		t.Fatalf("saving an event: %v", err)
	}

	var event map[string]any
	for _, block := range jsonLD(t, page(t, m, "/events")) {
		if block["@type"] == "Event" {
			event = block
		}
	}
	if event == nil {
		t.Fatal("the events page publishes no Event")
	}
	place, _ := event["location"].(map[string]any)
	address, _ := place["address"].(map[string]any)
	if place["@id"] != "https://bealhouse.test/#inn" || place["name"] != innName || address["streetAddress"] != innStreet {
		t.Errorf("the event's location is %v; want the inn by @id, name and address", place)
	}
	for _, key := range []string{"eventAttendanceMode", "eventStatus", "organizer"} {
		if event[key] == nil {
			t.Errorf("the event has no %s", key)
		}
	}
}

// A room slug that is not a room is a 404, with the document still served so
// the page can say so and offer the rooms that exist — and out of the index
// either way.
func TestARoomThatDoesNotExistIsNotIndexed(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	doc := document(t, m, "/rooms/no-such-room", http.StatusNotFound)
	if !strings.Contains(doc, `<div id="root">`) {
		t.Error("the 404 did not carry the document, so nothing can render the not-found page")
	}
	if robots := only(t, robotsTag, doc, "robots"); !strings.Contains(robots, "noindex") {
		t.Errorf("an unknown room is marked %q, want noindex", robots)
	}
	if len(jsonLD(t, doc)) != 0 {
		t.Error("an unknown room published structured data")
	}
}

// Decision #12's point: the same rows become the page and the structured menu,
// so the two cannot disagree. And a kitchen that has entered nothing publishes
// no Menu at all — an empty one says the restaurant serves nothing.
func TestTheRestaurantPublishesTheMenuItRenders(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")
	ctx := context.Background()

	if err := m.ops.SaveMenu(ctx, nil); err != nil {
		t.Fatalf("emptying the menu: %v", err)
	}
	if strings.Contains(page(t, m, "/restaurant"), "hasMenu") {
		t.Error("an empty menu was published as a Menu")
	}

	if err := m.ops.SaveMenu(ctx, []console.MenuSection{{
		Name: "Mains",
		Items: []console.MenuItem{
			{Name: "Trout", Description: "From the river", PriceCents: 2450, Available: true},
			{Name: "Market fish", PriceCents: 0, Available: true},
			{Name: "Sold out tonight", PriceCents: 1900, Available: false},
		},
	}}); err != nil {
		t.Fatalf("saving the menu: %v", err)
	}

	blocks := jsonLD(t, page(t, m, "/restaurant"))
	if len(blocks) != 1 {
		t.Fatalf("got %d structured-data blocks, want 1", len(blocks))
	}
	body := string(mustJSON(t, blocks[0]))

	if !strings.Contains(body, `"price":"24.50"`) {
		t.Errorf("the trout's price is not 24.50 in:\n%s", body)
	}
	// Zero is "no price of its own" — market price, or a side inside a set
	// menu — and an Offer of $0.00 is a lie the kitchen has to explain.
	if strings.Contains(body, `"price":"0.00"`) {
		t.Error("a dish with no price of its own was published at $0.00")
	}
	// The public endpoint filters sold-out dishes and this reads the same
	// model, so tonight's structured menu must not offer one either.
	if strings.Contains(body, "Sold out tonight") {
		t.Error("a dish the kitchen turned off was published to search engines")
	}
}

func TestTheSitemapListsEveryRoomAndTheSiteURLsAreAbsolute(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")

	rec := httptest.NewRecorder()
	sitemapXML(m)(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("the sitemap answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()

	cards, err := roomCards(context.Background(), m.q)
	if err != nil {
		t.Fatalf("loading the rooms: %v", err)
	}
	for _, card := range cards {
		if want := "https://bealhouse.test/rooms/" + card.Slug; !strings.Contains(body, want) {
			t.Errorf("the sitemap does not list %s", want)
		}
	}
	for _, page := range []string{"/", "/rooms", "/restaurant", "/events", "/about", "/local-area", "/policies"} {
		if !strings.Contains(body, "<loc>https://bealhouse.test"+page+"</loc>") {
			t.Errorf("the sitemap does not list %s", page)
		}
	}
	// Nothing a crawler is asked not to fetch should be advertised in the file
	// that exists to tell it what to fetch.
	for _, private := range []string{"/admin", "/book/", "/booking/"} {
		if strings.Contains(body, private) {
			t.Errorf("the sitemap advertises %s", private)
		}
	}
}

// A <loc> is defined as absolute. With no origin the honest answer is no
// sitemap, not a file full of relative locations — that one is rejected whole
// and reported as a problem somewhere else.
func TestThereIsNoSitemapWithoutAnOrigin(t *testing.T) {
	rec := httptest.NewRecorder()
	sitemapXML(&siteMeta{})(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))

	if rec.Code != http.StatusNotFound {
		t.Errorf("the sitemap answered %d with no SITE_URL, want 404", rec.Code)
	}
}

// /book and /bookings take a real room off sale for the hold TTL. A crawler
// walking them empties the inn quietly, which is decision #29's risk arriving
// through the front door rather than from an attacker.
func TestRobotsKeepsCrawlersOutOfTheBookingFlow(t *testing.T) {
	rec := httptest.NewRecorder()
	robotsTXT("https://bealhouse.test")(rec, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	body := rec.Body.String()

	for _, want := range []string{
		"Disallow: /admin", "Disallow: /api", "Disallow: /book/", "Disallow: /bookings/",
		"Sitemap: https://bealhouse.test/sitemap.xml",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("robots.txt is missing %q:\n%s", want, body)
		}
	}

	// And no sitemap line at all rather than a relative one.
	plain := httptest.NewRecorder()
	robotsTXT("")(plain, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if strings.Contains(plain.Body.String(), "Sitemap:") {
		t.Error("robots.txt pointed at a sitemap with no origin to reach it at")
	}
}

// robots.txt and sitemap.xml are on the root router ahead of the SPA fallback,
// for the same reason /media/* is: served by the fallback they would be a page
// of HTML answering 200, and a crawler parsing that as a rule set does
// something nobody predicted.
func TestTheCrawlerFilesAreNotTheSPA(t *testing.T) {
	h := router(t, false)

	for _, path := range []string{"/robots.txt", "/sitemap.xml"} {
		rec := get(t, h, http.MethodGet, path, nil)
		if strings.Contains(rec.Body.String(), "<!doctype html") {
			t.Errorf("%s was answered by the SPA", path)
		}
	}
}

// Money never becomes a float, here least of all: this is the only place in the
// codebase cents are rendered as a decimal, and it is read by machines.
func TestPricesAreRenderedFromIntegersExactly(t *testing.T) {
	for cents, want := range map[int64]string{
		0: "0.00", 1: "0.01", 9: "0.09", 10: "0.10", 99: "0.99",
		100: "1.00", 2450: "24.50", 99999: "999.99", 100000: "1000.00",
	} {
		if got := dollars(cents); got != want {
			t.Errorf("dollars(%d) = %q, want %q", cents, got, want)
		}
	}
}

func TestADescriptionIsCutOnAWordBoundary(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("elderflower ", 40))

	got := summarise(long)
	if len([]rune(got)) > metaDescriptionLimit+1 { // +1 for the ellipsis
		t.Errorf("description is %d runes, want at most %d", len([]rune(got)), metaDescriptionLimit)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("a truncated description does not say so: %q", got)
	}
	if strings.Contains(got, "elderflo…") || strings.HasSuffix(got, "elderflowe…") {
		t.Errorf("the cut landed mid-word: %q", got)
	}

	// Short prose is left exactly as it was written.
	if got := summarise("  Two rooms face the river.  "); got != "Two rooms face the river." {
		t.Errorf("summarise mangled a short line: %q", got)
	}
}

// One address, one canonical. A trailing slash and an escaped byte both reach
// the same page, and a canonical that disagrees with itself between two
// spellings splits the page's own ranking between them.
func TestOneAddressHasOneCanonicalSpelling(t *testing.T) {
	for raw, want := range map[string]string{
		"/rooms/": "/rooms", "/rooms": "/rooms", "/": "/", "": "/",
		"/rooms/rose%2Dchamber": "/rooms/rose-chamber",
	} {
		if got := canonicalPath(raw); got != want {
			t.Errorf("canonicalPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("re-encoding: %v", err)
	}
	return out
}

// The home page's backdrop is the first thing it paints, and the bundle only
// finds it after running and asking the API. The head preloads it, at the same
// WebP candidates and sizes the slideshow's <picture> offers so the file is
// reused rather than fetched twice — with the srcset intact, because
// html/template would percent-encode its spaces in an attribute named like a
// URL. A page with no photograph preloads nothing.
func TestTheHomePagePreloadsItsBackdrop(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")
	ctx := context.Background()

	if err := m.ops.SavePagePhotos(ctx, "home", nil); err != nil {
		t.Fatalf("clearing the home photos: %v", err)
	}
	if strings.Contains(page(t, m, "/"), `rel="preload" as="image"`) {
		t.Error("a home page with no photograph preloads one")
	}

	const path = "/media/0123456789abcdef-w2400.jpg"
	if err := m.ops.SavePagePhotos(ctx, "home", []console.Photo{{Path: path, Alt: "The house"}}); err != nil {
		t.Fatalf("saving a home photo: %v", err)
	}
	doc := page(t, m, "/")
	link := regexp.MustCompile(`<link rel="preload" as="image"[^>]*>`).FindString(doc)
	if link == "" {
		t.Fatal("the home page does not preload its backdrop")
	}
	for _, want := range []string{
		`href="` + path + `"`, `type="image/webp"`, `fetchpriority="high"`, `imagesizes="100vw"`,
		`imagesrcset="/media/0123456789abcdef-w480.webp 480w, /media/0123456789abcdef-w960.webp 960w`,
	} {
		if !strings.Contains(link, want) {
			t.Errorf("the preload is missing %s:\n%s", want, link)
		}
	}
	if strings.Contains(page(t, m, "/rooms"), `href="`+path+`"`) {
		t.Error("a page other than home preloads the backdrop")
	}
}

// The rooms page and a room's page preload the photograph they paint largest,
// at the sizes the components draw it at (A11Y-7): the first card's on /rooms,
// and the gallery's first on the room's own page, whose sizes depend on
// whether there are thumbnails beside it. A room with no photograph preloads
// nothing.
func TestTheRoomPagesPreloadTheirFirstPhotograph(t *testing.T) {
	m, _ := meta(t, "https://bealhouse.test")
	ctx := context.Background()

	rooms, err := m.ops.Rooms(ctx)
	if err != nil || len(rooms) < 2 {
		t.Fatalf("reading the rooms: %v (%d)", err, len(rooms))
	}
	const one = "/media/00000000000000000000000000000001-w2400.jpg"
	const two = "/media/00000000000000000000000000000002-w2400.jpg"
	for i, room := range rooms {
		switch i {
		case 0:
			room.Photos = []console.Photo{{Path: one, Alt: "The bed"}}
		case 1:
			room.Photos = []console.Photo{{Path: two, Alt: "The bed"}, {Path: one, Alt: "The bath"}}
		default:
			room.Photos = nil
		}
		if err := m.ops.SaveRoom(ctx, room); err != nil {
			t.Fatalf("saving %s: %v", room.Slug, err)
		}
	}

	preload := func(path string) string {
		return regexp.MustCompile(`<link rel="preload" as="image"[^>]*>`).FindString(page(t, m, path))
	}
	for path, want := range map[string][]string{
		"/rooms": {`href="` + one + `"`, `type="image/webp"`, `fetchpriority="high"`,
			`imagesizes="` + roomCardSizes + `"`,
			`imagesrcset="/media/00000000000000000000000000000001-w480.webp 480w`},
		"/rooms/" + rooms[0].Slug: {`href="` + one + `"`, `imagesizes="` + galleryOneSizes + `"`},
		"/rooms/" + rooms[1].Slug: {`href="` + two + `"`, `imagesizes="` + galleryManySizes + `"`},
	} {
		link := preload(path)
		for _, w := range want {
			if !strings.Contains(link, w) {
				t.Errorf("GET %s: the preload is missing %s:\n%s", path, w, link)
			}
		}
	}
	if link := preload("/rooms/" + rooms[2].Slug); link != "" {
		t.Errorf("a room with no photograph preloads one: %s", link)
	}
}
