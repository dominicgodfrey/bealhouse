package httpx

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode"

	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/media"
)

// Per-route <head>, written by the server (decision #3).
//
// The SPA is one document for every address, so without this a crawler that
// does not run JavaScript sees the same empty shell for the home page, all
// seven rooms, the restaurant and the events — one title, no description, no
// structured data anywhere. That is the whole of the site's search presence,
// and the pages it costs most are the room pages, which are the ones somebody
// arrives at from a search engine rather than from the front door.
//
// Two rules run through everything below, and they are the same two the pages
// themselves follow:
//
//   - **Nothing is invented.** A description is the owner's own words where
//     they have written some and is *absent* where they have not, exactly as
//     the page renders no paragraph rather than a placeholder. The one
//     exception is the home page's fallback, which says only what is already
//     true elsewhere in this repository — an inn on West Main Street in
//     Littleton, New Hampshire — and is the same thing the footer now carries.
//   - **The tags say what the page says.** Every value here comes from the
//     same read models the page's own API calls return, so the document a
//     crawler indexes and the document a visitor reads cannot describe
//     different rooms at different prices.
//
// Absolute URLs need an origin, so `og:url`, `og:image` and the canonical link
// appear only when SITE_URL is set — the same rule the email letterhead
// follows, and for the same reason: a guessed origin is worse than none.
//
// The contact details are the owner's, taken off the site they run today, and
// are duplicated in web/src/lib/contact.ts for the footer and the About page.
// No build step could share them, so **change both**.
const (
	innName     = "The Beal House"
	innStreet   = "2 West Main Street"
	innLocality = "Littleton"
	innRegion   = "NH"
	innPostal   = "03561"
	innCountry  = "US"
	innPhone    = "+1-603-444-2661"
	innEmail    = "info@thebealhouse.com"

	// tabTitle starts the document title on every page — "Beal House ·
	// Rooms", "Beal House · Flume Suite" — so the tab still begins with what the
	// owner asked it to say, and a tab truncates from the right. It used to be
	// the whole title on every page, which cost seven room pages their own
	// result title and left a screen reader with no way to tell pages apart.
	// web/src/lib/contact.ts carries the same string for the SPA, which sets
	// the same titles as it navigates; **change both**.
	tabTitle = "Beal House"

	// From OpenStreetMap's own record of the building, so the pin agrees with
	// the map the About page embeds.
	innLatitude  = 44.3086662
	innLongitude = -71.7815120
)

// innID is the one name for the house, on every page and in every block that
// mentions it.
//
// Without it each page published its own unconnected description of the same
// inn: a LodgingBusiness on the home page, a second one nested inside the About
// page's ContactPage, a Place inside every event, and seven HotelRooms attached
// to nothing at all. A search engine is entitled to read that as several
// businesses at one address. One @id, referenced everywhere else, is what makes
// them one thing — and it is the same fact an assistant needs to be sure the
// site, the listing and the telephone number are the same house.
//
// Empty without a SITE_URL, because an @id is a URL. The blocks then name the
// inn outright instead, which is what they did before.
func (s *siteMeta) innID() string {
	if s.siteURL == "" {
		return ""
	}
	return strings.TrimSuffix(s.siteURL, "/") + "/#inn"
}

// innRef is the house as a reference rather than a repeat: a room's
// containedInPlace, the restaurant's, an event's location.
func (s *siteMeta) innRef() map[string]any {
	if id := s.innID(); id != "" {
		return map[string]any{"@id": id}
	}
	return map[string]any{
		"@type":   "BedAndBreakfast",
		"name":    innName,
		"address": postalAddress(),
	}
}

// innPlace is the house as a reference that still stands on its own: the @id
// that joins it to the full description on the home page, plus the name and
// address a reader that does not follow @ids needs. For a block whose rich
// result requires an address on the spot — an event's location.
func (s *siteMeta) innPlace() map[string]any {
	place := map[string]any{
		"@type":   "BedAndBreakfast",
		"name":    innName,
		"address": postalAddress(),
	}
	if id := s.innID(); id != "" {
		place["@id"] = id
	}
	return place
}

// innOrganizer is who puts an event on: the inn, by name and its site.
func (s *siteMeta) innOrganizer() map[string]any {
	org := map[string]any{"@type": "Organization", "name": innName}
	if url := s.absolute("/"); url != "" {
		org["url"] = url
	}
	return org
}

// postalAddress is the inn's address as schema.org wants it. One copy: it goes
// on the lodging business, the restaurant and every event.
func postalAddress() map[string]any {
	return map[string]any{
		"@type":           "PostalAddress",
		"streetAddress":   innStreet,
		"addressLocality": innLocality,
		"addressRegion":   innRegion,
		"postalCode":      innPostal,
		"addressCountry":  innCountry,
	}
}

// metaDescriptionLimit is where a description gets cut. Search engines show
// roughly this much and truncate the rest mid-word; doing it here means the cut
// lands on a word boundary and ends in an ellipsis that reads as deliberate.
const metaDescriptionLimit = 155

// headMeta is one page's worth of <head>.
//
// Every string field is optional and an empty one emits no tag at all, which is
// what keeps "the owner has not written this yet" from turning into an empty
// meta description on the public internet.
type headMeta struct {
	// Title is the page's own name for itself, for og:title: the card a chat
	// app draws for a shared link. The browser tab is Tab, below.
	Title string

	// Tab is the page's name in the browser tab, after tabTitle: "Rooms" makes
	// "Beal House · Rooms". web/src routes pass the same word to Layout.
	Tab string

	Description string
	Canonical   string
	Image       string

	// NotFound says the address names nothing: a path no route in
	// web/src/main.tsx matches, or a room slug that is not a room. The document
	// is still served — it is what renders the SPA's own "not found" page, with
	// the header and the way back — but under a 404, so a crawler drops the
	// address instead of indexing a blank page, and an old WordPress link that
	// nobody redirected shows up as a 404 in Search Console instead of a quiet
	// soft one.
	NotFound bool

	// NoIndex covers everything that is not a marketing page: the console, the
	// booking flow, a guest's own manage-booking link. None of it should be in
	// a search index — the console because it is private, and the booking pages
	// because they are one guest's transaction and are meaningless to anybody
	// else who lands on them.
	NoIndex bool

	// Preload is the image the page paints first, fetched from the head rather
	// than after the bundle has run and asked the API for it: the home page's
	// backdrop, which fills the screen and is what the page is for, and the
	// first room's photograph on /rooms and on a room's own page (A11Y-7).
	Preload *imagePreload

	// LD is the JSON-LD blocks, already marshalled. json.Marshal escapes <, >
	// and & by default, so nothing in here can close the script element it sits
	// in, whatever the owner typed into the console.
	LD []template.JS

	// Doc is the page's visible content as plain HTML, for a reader that does
	// not run the bundle (prerender.go). Filled from the same rows the tags
	// above were, in this same pass, so it costs no extra query. Nil on every
	// route marked NoIndex, which is every route a crawler has no business on.
	Doc *bodyDoc
}

// siteMeta builds the head for a path. Every field may be absent: with no
// database there is no content to describe, and with no SITE_URL there is no
// origin to make a URL absolute with. Both degrade to a smaller head rather
// than to a failed request.
type siteMeta struct {
	q       *db.Queries
	ops     *console.Ops
	siteURL string
}

// forPath is the routing table, and it mirrors web/src/main.tsx.
//
// A path this does not recognise gets the bare title and no indexing: an
// unknown address under a SPA fallback is either a typo or a route somebody
// added here and not there, and neither is something to advertise to a crawler.
func (s *siteMeta) forPath(ctx context.Context, path string) headMeta {
	meta := headMeta{Title: innName, Canonical: s.absolute(path)}

	switch {
	case path == "/":
		return s.home(ctx, meta)
	case path == "/rooms":
		return s.rooms(ctx, meta)
	case strings.HasPrefix(path, "/rooms/"):
		return s.room(ctx, meta, strings.TrimPrefix(path, "/rooms/"))
	case path == "/restaurant":
		return s.restaurant(ctx, meta)
	case path == "/events":
		return s.events(ctx, meta)
	case path == "/local-area":
		return s.localArea(ctx, meta)
	case path == "/about":
		return s.about(ctx, meta)
	case path == "/policies":
		return s.policyPage(ctx, meta)
	}

	// The booking flow, the guest's own booking, and the console — and every
	// address that is none of those, which is a 404 as well.
	meta.NoIndex = true
	meta.Canonical = ""
	meta.NotFound = !spaRoute(path)
	meta.Tab = flowTab(path, meta.NotFound)
	return meta
}

// flowTab names a page that is not a marketing page, in the same words its
// heading uses, so a guest with three tabs open can tell the payment from the
// booking.
func flowTab(path string, notFound bool) string {
	path = strings.ToLower(path)
	switch {
	case notFound:
		return "Page not found"
	case path == "/search":
		return "Available rooms"
	case strings.HasPrefix(path, "/book/"):
		return "Confirm your stay"
	case strings.HasPrefix(path, "/bookings/") && strings.HasSuffix(path, "/pay"):
		return "Payment"
	case strings.HasPrefix(path, "/bookings/"), strings.HasPrefix(path, "/booking/"):
		return "Your booking"
	case path == "/health":
		return "System health"
	case path == "/admin" || strings.HasPrefix(path, "/admin/"):
		return "Console"
	}
	// A route spaRoute knows by another spelling (/Rooms): its own heading is
	// not worth a second table, and the brand alone is still true.
	return ""
}

// spaRoute reports whether the SPA has a route for a path that forPath did not
// already describe, mirroring the <Routes> in web/src/main.tsx. A path it does
// not know is answered 404 (with the document, so the NotFound page renders).
//
// Lower-cased first because React Router matches case-insensitively: /Rooms is
// the rooms page in the browser, so it must not be a 404 here. (It is noindex,
// from the case-sensitive switch above, and has the lower-case canonical
// nowhere — that is fine for an address nobody links to.) The console's own children are its business, so
// everything under /admin is a route here; it is noindex and disallowed anyway.
func spaRoute(path string) bool {
	path = strings.ToLower(path)
	if path == "/admin" || strings.HasPrefix(path, "/admin/") {
		return true
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch len(parts) {
	case 1:
		switch parts[0] {
		case "", "search", "health", "rooms", "restaurant", "events", "local-area", "about", "policies":
			return true
		}
	case 2:
		return parts[1] != "" &&
			(parts[0] == "rooms" || parts[0] == "book" || parts[0] == "bookings" || parts[0] == "booking")
	case 3:
		return parts[0] == "bookings" && parts[1] != "" && parts[2] == "pay"
	}
	return false
}

// title composes "Rooms · The Beal House" for og:title, and leaves the home
// page as just the inn's name: a home page called "Home · The Beal House"
// wastes the most valuable characters in a shared link on the word "home".
func title(section string) string { return section + " · " + innName }

func (s *siteMeta) home(ctx context.Context, meta headMeta) headMeta {
	meta.Title = innName + ", inn in " + innLocality + ", New Hampshire"
	meta.Tab = "Inn in " + innLocality + ", New Hampshire"

	// The one page that speaks for itself when the owner has written nothing,
	// on the same terms as the About page's fallback: both sentences below are
	// already in the site footer, so this states nothing new about a house we
	// know nothing about.
	var photos []console.Photo
	meta.Description, _, photos = s.copyAndPhotos(ctx, "home")
	meta.Preload = backdropPreload(photos)
	if meta.Description == "" {
		meta.Description = "An inn at " + innStreet + " in " + innLocality +
			", New Hampshire. Book direct."
	}

	// The home page's copy slot is its backdrop photograph and this sentence,
	// not a paragraph anybody reads on screen — the visible page is one
	// screenful with the house behind it. The served body says the sentence the
	// document's own description already says, and then does the job the
	// visible page does: it points at the rooms.
	meta.Doc = &bodyDoc{Heading: innName, Paras: []string{meta.Description}}

	cards, ok := s.cards(ctx)
	if !ok {
		return meta
	}
	meta.Doc.section("Rooms", roomItems(cards))

	meta.Image = s.leadPhoto(cards)

	// BedAndBreakfast rather than LodgingBusiness: both are true and the
	// narrower one is the one a search engine can do something with. This is the
	// canonical node — the full description of the house, published here and
	// referenced by @id from every other page.
	business := map[string]any{
		"@context":  "https://schema.org",
		"@type":     "BedAndBreakfast",
		"name":      innName,
		"address":   postalAddress(),
		"telephone": innPhone,
		"email":     innEmail,
		// Withdrawn in 2026 (decision #23, revised), and saying so is a
		// kindness: a guest searching for somewhere that takes a dog should
		// find out here rather than on arrival.
		"petsAllowed":        false,
		"currenciesAccepted": "USD",
		// The same pair the About page's map is centred on.
		"geo": map[string]any{
			"@type":     "GeoCoordinates",
			"latitude":  innLatitude,
			"longitude": innLongitude,
		},
	}
	if len(cards) > 0 {
		business["numberOfRooms"] = len(cards)
		// The cheapest and dearest nightly starting price on the calendar
		// today, which is what the room cards say. Absent when no season prices
		// anything, because then there is no price to state.
		if from, to, ok := priceSpan(cards); ok {
			business["priceRange"] = from + "-" + to
		}
	}
	if id := s.innID(); id != "" {
		business["@id"] = id
	}
	if s.siteURL != "" {
		business["url"] = s.siteURL
		business["logo"] = s.absolute("/logo.svg")
	}
	if meta.Image != "" {
		business["image"] = meta.Image
	}
	// The two facts somebody asks for by name. One settings read, on the one
	// page carrying the full description of the house.
	if terms, ok := s.terms(ctx); ok {
		business["checkinTime"] = terms.CheckinTime
		business["checkoutTime"] = terms.CheckoutTime
	}

	meta.LD = append(meta.LD, marshalLD(business))
	return meta
}

// priceSpan is the range of nightly starting prices across the rooms, as whole
// dollars. Rooms no season prices are left out rather than counted as free.
func priceSpan(cards []RoomCard) (from, to string, ok bool) {
	var low, high int64
	for _, card := range cards {
		if card.FromCents == nil {
			continue
		}
		cents := *card.FromCents
		if !ok || cents < low {
			low = cents
		}
		if !ok || cents > high {
			high = cents
		}
		ok = true
	}
	if !ok {
		return "", "", false
	}
	return fmt.Sprintf("$%d", low/100), fmt.Sprintf("$%d", high/100), true
}

func (s *siteMeta) rooms(ctx context.Context, meta headMeta) headMeta {
	meta.Title = title("Rooms")
	meta.Tab = "Rooms"
	var paras []string
	meta.Description, paras = s.copyFor(ctx, "rooms")
	meta.Doc = &bodyDoc{Heading: "The rooms", Paras: paras}

	cards, ok := s.cards(ctx)
	if !ok {
		return meta
	}
	meta.Image = s.leadPhoto(cards)
	meta.Doc.section("", roomItems(cards))
	if len(cards) > 0 {
		meta.Preload = roomPhotoPreload(cards[0].Photos, roomCardSizes)
	}

	items := make([]any, 0, len(cards))
	for i, card := range cards {
		items = append(items, map[string]any{
			"@type":    "ListItem",
			"position": i + 1,
			"url":      s.absolute("/rooms/" + card.Slug),
			"item":     s.roomLD(card, false),
		})
	}

	meta.LD = append(meta.LD, marshalLD(map[string]any{
		"@context":        "https://schema.org",
		"@type":           "ItemList",
		"name":            "Rooms at " + innName,
		"numberOfItems":   len(items),
		"itemListElement": items,
	}))
	s.crumbs(&meta, crumb{"Home", "/"}, crumb{"Rooms", "/rooms"})
	return meta
}

// crumb is one step of the trail, as a name and a path.
type crumb struct {
	Name string
	Path string
}

// crumbs publishes the trail to this page, which is what a search result shows
// in place of a bare URL and what tells a reader with no navigation where the
// page sits. Absent without a SITE_URL: a ListItem's item is an absolute URL,
// and a trail of relative ones is no trail.
func (s *siteMeta) crumbs(meta *headMeta, trail ...crumb) {
	if s.siteURL == "" || len(trail) == 0 {
		return
	}
	items := make([]any, 0, len(trail))
	for i, step := range trail {
		items = append(items, map[string]any{
			"@type":    "ListItem",
			"position": i + 1,
			"name":     step.Name,
			"item":     s.absolute(step.Path),
		})
	}
	meta.LD = append(meta.LD, marshalLD(map[string]any{
		"@context":        "https://schema.org",
		"@type":           "BreadcrumbList",
		"itemListElement": items,
	}))
}

func (s *siteMeta) room(ctx context.Context, meta headMeta, slug string) headMeta {
	// /rooms/:slug is one segment; anything deeper is no route at all, which
	// needs no database to know.
	if strings.Contains(slug, "/") {
		return s.noSuchRoom(meta)
	}
	cards, ok := s.cards(ctx)
	if !ok {
		meta.Title = title("Rooms")
		meta.Tab = "Rooms"
		return meta
	}

	for _, card := range cards {
		if card.Slug != slug {
			continue
		}

		meta.Title = title(card.Name)
		meta.Tab = card.Name
		// The room's own description, or nothing. Whatever the room page shows
		// a visitor is what this says, including the seed's PLACEHOLDER text if
		// that is still what is in the database — the fix for that is the owner
		// writing a description, not this file hiding it.
		meta.Description = summarise(card.Description)
		if len(card.Photos) > 0 {
			meta.Image = s.absolute(card.Photos[0].URL)
		}
		sizes := galleryManySizes
		if len(card.Photos) == 1 {
			sizes = galleryOneSizes
		}
		meta.Preload = roomPhotoPreload(card.Photos, sizes)
		meta.LD = append(meta.LD, marshalLD(s.roomLD(card, true)))
		s.crumbs(&meta, crumb{"Home", "/"}, crumb{"Rooms", "/rooms"},
			crumb{card.Name, "/rooms/" + card.Slug})

		// The whole description, not the cut-down one: the tag is a search
		// result's worth and this is the page.
		meta.Doc = &bodyDoc{Heading: card.Name, Paras: paragraphs(card.Description)}
		if line := roomFacts(card); line != "" {
			meta.Doc.Paras = append(meta.Doc.Paras, line)
		}
		if len(card.Amenities) > 0 {
			meta.Doc.Sections = append(meta.Doc.Sections, bodySection{
				Heading: "In this room",
				Paras:   []string{strings.Join(card.Amenities, ", ")},
			})
		}
		return meta
	}

	// No such room. Only said here, with the rooms read: a database that could
	// not be reached (above) says nothing about whether the room exists.
	return s.noSuchRoom(meta)
}

// noSuchRoom is the head for a room slug that names no room. The API answers
// 404 for it and so does the document, which still carries the shell so the
// page can say so and offer the rooms that do exist.
func (s *siteMeta) noSuchRoom(meta headMeta) headMeta {
	meta.Title = title("Rooms")
	meta.Tab = "Room not found"
	meta.NoIndex = true
	meta.NotFound = true
	meta.Canonical = ""
	return meta
}

// roomLD is one room as schema.org sees it. The `context` flag adds @context,
// which belongs on a block that stands alone and not on one nested inside a
// list that already has it.
func (s *siteMeta) roomLD(card RoomCard, standalone bool) map[string]any {
	room := map[string]any{
		// Product as well, because offers is not a property of HotelRoom (it
		// is a Place) and a validator rejects it there. schema.org's own hotel
		// guide multi-types the room exactly this way to sell it.
		"@type": []any{"HotelRoom", "Product"},
		"name":  card.Name,
		// Which house this room is in. Without it seven HotelRooms sit at no
		// address at all, and the offer on each is an offer from nobody.
		"containedInPlace": s.innRef(),
	}
	if standalone {
		room["@context"] = "https://schema.org"
	}
	if card.Description != "" {
		room["description"] = card.Description
	}
	if card.MaxOccupancy > 0 {
		room["occupancy"] = map[string]any{
			"@type":       "QuantitativeValue",
			"maxValue":    card.MaxOccupancy,
			"unitCode":    "C62",
			"unitText":    "person",
			"description": "Maximum occupancy",
		}
	}
	if len(card.Amenities) > 0 {
		features := make([]any, 0, len(card.Amenities))
		for _, amenity := range card.Amenities {
			features = append(features, map[string]any{
				"@type": "LocationFeatureSpecification",
				"name":  amenity,
				"value": true,
			})
		}
		room["amenityFeature"] = features
	}
	// Only real photographs. The per-room placeholder SVG is a UI fallback
	// standing in for a picture that does not exist, and offering it to a
	// crawler as `photo` would put a line drawing in an image search result.
	if photos := s.absolutePhotos(card.Photos); len(photos) > 0 {
		room["photo"] = photos
		// The Product half's name for the same pictures.
		room["image"] = photos
	}
	if url := s.absolute("/rooms/" + card.Slug); url != "" {
		room["url"] = url
	}
	// The cheapest night currently on the calendar, which is exactly what the
	// card shows as "from". A room no season prices has no FromCents and gets
	// no offer, because it cannot be sold at all.
	//
	// And it says what the figure is: one night, the cheapest, before tax. A
	// bare price reads as the cost of the stay.
	if card.FromCents != nil {
		price := dollars(*card.FromCents)
		room["offers"] = map[string]any{
			"@type":         "Offer",
			"price":         price,
			"priceCurrency": "USD",
			"availability":  "https://schema.org/InStock",
			"description":   "Nightly rate from, before tax",
			"priceSpecification": map[string]any{
				"@type":         "UnitPriceSpecification",
				"price":         price,
				"priceCurrency": "USD",
				"unitCode":      "DAY",
				"referenceQuantity": map[string]any{
					"@type":    "QuantitativeValue",
					"value":    1,
					"unitCode": "DAY",
				},
				"valueAddedTaxIncluded": false,
			},
		}
	}
	return room
}

func (s *siteMeta) restaurant(ctx context.Context, meta headMeta) headMeta {
	meta.Title = title("Restaurant")
	meta.Tab = "Restaurant"
	var paras []string
	meta.Description, paras = s.copyFor(ctx, "restaurant")
	meta.Doc = &bodyDoc{Heading: "The restaurant", Paras: paras}

	if s.ops == nil {
		return meta
	}
	sections, err := s.ops.PublicMenu(ctx)
	if err != nil {
		s.warn("menu", err)
		return meta
	}
	for _, course := range sections {
		if len(course.Items) == 0 {
			continue
		}
		dishes := make([]bodyItem, 0, len(course.Items))
		for _, item := range course.Items {
			dish := bodyItem{Name: item.Name, Text: item.Description}
			// Zero is a market-price special or a side inside a set menu, and
			// "$0.00" would be a lie the kitchen then has to explain.
			if item.PriceCents > 0 {
				dish.Meta = "$" + dollars(item.PriceCents)
			}
			dishes = append(dishes, dish)
		}
		meta.Doc.Sections = append(meta.Doc.Sections, bodySection{
			Heading: course.Name,
			Paras:   trimmed(course.Description),
			Items:   dishes,
		})
	}

	restaurant := map[string]any{
		"@context":         "https://schema.org",
		"@type":            "Restaurant",
		"name":             "The restaurant at the Beal House",
		"address":          postalAddress(),
		"telephone":        innPhone,
		"containedInPlace": s.innRef(),
	}
	if id := s.innID(); id != "" {
		restaurant["@id"] = strings.TrimSuffix(s.siteURL, "/") + "/#restaurant"
	}
	if url := s.absolute("/restaurant"); url != "" {
		restaurant["url"] = url
	}

	// A menu nobody has entered is no `hasMenu` at all. An empty Menu object
	// tells a search engine the restaurant serves nothing, which is worse than
	// telling it nothing about the menu (decision #12).
	if courses := menuLD(sections); courses != nil {
		restaurant["hasMenu"] = courses
	}

	meta.LD = append(meta.LD, marshalLD(restaurant))
	return meta
}

// menuLD renders the menu the restaurant page just rendered, from the same
// rows, so the structured copy and the printed one cannot disagree — which is
// the whole reason the menu is data and not a PDF.
func menuLD(sections []console.MenuSection) map[string]any {
	courses := make([]any, 0, len(sections))
	for _, section := range sections {
		if len(section.Items) == 0 {
			continue
		}
		items := make([]any, 0, len(section.Items))
		for _, item := range section.Items {
			dish := map[string]any{"@type": "MenuItem", "name": item.Name}
			if item.Description != "" {
				dish["description"] = item.Description
			}
			// Zero is "no price of its own" — a market-price special, or a side
			// inside a prix fixe — and an Offer of $0.00 would be a lie the
			// kitchen then has to explain.
			if item.PriceCents > 0 {
				dish["offers"] = map[string]any{
					"@type":         "Offer",
					"price":         dollars(item.PriceCents),
					"priceCurrency": "USD",
				}
			}
			// The same three claims the printed menu shows an icon for, in the
			// vocabulary a search engine reads. Only what was ticked: an
			// unmarked dish says nothing here either, exactly as it says
			// nothing on the page.
			if diets := suitableForDiet(item); len(diets) > 0 {
				dish["suitableForDiet"] = diets
			}
			items = append(items, dish)
		}
		course := map[string]any{
			"@type":       "MenuSection",
			"name":        section.Name,
			"hasMenuItem": items,
		}
		if section.Description != "" {
			course["description"] = section.Description
		}
		courses = append(courses, course)
	}
	if len(courses) == 0 {
		return nil
	}
	return map[string]any{"@type": "Menu", "hasMenuSection": courses}
}

// suitableForDiet maps the three flags on a dish to schema.org's RestrictedDiet
// vocabulary, which is a fixed set of URLs rather than free text.
//
// Vegan does not imply vegetarian here, for the same reason the column does not:
// this reports what the kitchen ticked and nothing it did not, and a dish marked
// only vegan is a true statement that needs no help from us.
func suitableForDiet(item console.MenuItem) []any {
	var out []any
	if item.GlutenFree {
		out = append(out, "https://schema.org/GlutenFreeDiet")
	}
	if item.Vegan {
		out = append(out, "https://schema.org/VeganDiet")
	}
	if item.Vegetarian {
		out = append(out, "https://schema.org/VegetarianDiet")
	}
	return out
}

func (s *siteMeta) events(ctx context.Context, meta headMeta) headMeta {
	meta.Title = title("Events")
	meta.Tab = "Events"
	var paras []string
	meta.Description, paras = s.copyFor(ctx, "events")
	meta.Doc = &bodyDoc{Heading: "Events", Paras: paras}

	if s.ops == nil {
		return meta
	}
	list, err := s.ops.PublicEvents(ctx, console.Today())
	if err != nil {
		s.warn("events", err)
		return meta
	}

	happening := make([]bodyItem, 0, len(list))
	for _, event := range list {
		happening = append(happening, bodyItem{
			Name: event.Title,
			Meta: event.HappensOn,
			Text: event.Description,
		})
	}
	meta.Doc.section("", happening)

	for _, event := range list {
		// An event with no date is one the owner is still drafting the details
		// of. schema.org requires startDate on an Event, and a dated listing
		// with no date is the kind of thing that gets a whole site's structured
		// data ignored.
		if event.HappensOn == "" {
			continue
		}

		block := map[string]any{
			"@context":  "https://schema.org",
			"@type":     "Event",
			"name":      event.Title,
			"startDate": event.HappensOn,
			// The same house as everywhere else, by @id — and with its name
			// and address written out, because a search engine does not follow
			// an @id to the home page, and an Event whose location has no
			// address is not eligible to be shown as one.
			"location":            s.innPlace(),
			"eventAttendanceMode": "https://schema.org/OfflineEventAttendanceMode",
			"eventStatus":         "https://schema.org/EventScheduled",
			"organizer":           s.innOrganizer(),
		}
		if event.Description != "" {
			block["description"] = event.Description
		}
		if photos := s.absoluteEventPhotos(event.Photos); len(photos) > 0 {
			block["image"] = photos
			if meta.Image == "" {
				meta.Image = photos[0].(string)
			}
		}
		meta.LD = append(meta.LD, marshalLD(block))
	}
	return meta
}

func (s *siteMeta) localArea(ctx context.Context, meta headMeta) headMeta {
	meta.Title = title("Local area")
	meta.Tab = "Local area"
	var paras []string
	meta.Description, paras = s.copyFor(ctx, "local-area")
	meta.Doc = &bodyDoc{Heading: "The local area", Paras: paras}

	if s.ops == nil {
		return meta
	}
	// The one query this page did not already make. It is what the page is: a
	// list of places with distances, and the long-tail search this inn can
	// actually win is somebody asking what is near Littleton.
	places, err := s.ops.Attractions(ctx)
	if err != nil {
		s.warn("local attractions", err)
		return meta
	}

	nearby := make([]bodyItem, 0, len(places))
	for _, place := range places {
		nearby = append(nearby, bodyItem{
			Name: place.Name,
			URL:  place.URL,
			Meta: place.Distance,
			Text: place.Description,
		})
	}
	meta.Doc.section("", nearby)
	return meta
}

// about carries the address and telephone in words, so it carries them as
// structured data too.
//
// ContactPage naming the inn by @id rather than describing it again: two full
// descriptions at two URLs is how a search engine ends up with two entries for
// one house.
func (s *siteMeta) about(ctx context.Context, meta headMeta) headMeta {
	meta.Title = title("About us")
	meta.Tab = "About us"
	var paras []string
	meta.Description, paras = s.copyFor(ctx, "about")
	// The address and telephone are in the footer of every served body, so this
	// page needs no second copy of them here.
	meta.Doc = &bodyDoc{Heading: "About us", Paras: paras}

	block := map[string]any{
		"@context": "https://schema.org",
		"@type":    "ContactPage",
		"name":     title("About us"),
		"about":    s.innRef(),
	}
	if url := s.absolute("/about"); url != "" {
		block["url"] = url
	}

	meta.LD = append(meta.LD, marshalLD(block))
	return meta
}

// policyPage is indexable on purpose, unlike the booking flow it belongs to. A
// guest looking for the cancellation terms after they have booked should be
// able to find them, and being asked to agree to something unfindable is the
// thing this page exists to stop.
func (s *siteMeta) policyPage(ctx context.Context, meta headMeta) headMeta {
	meta.Title = title("Policies")
	meta.Tab = "Policies"
	var paras []string
	meta.Description, paras = s.copyFor(ctx, "policies")
	meta.Doc = &bodyDoc{Heading: innName + " policies", Paras: paras}

	// The numbers, not the prose. The page's sentences live in Policies.tsx and
	// a second copy of them here is exactly the drift this file refuses
	// everywhere else; the figures are settings, which both sides read. They are
	// also the half somebody actually asks for — what time is check-in, how late
	// can I cancel — and the half a model can answer from.
	terms, ok := s.terms(ctx)
	if !ok {
		return meta
	}
	meta.Doc.section("", []bodyItem{
		{Name: "Check-in", Meta: "From " + terms.CheckinTime},
		{Name: "Check-out", Meta: "By " + terms.CheckoutTime},
		{Name: "Shortest stay", Meta: nights(terms.MinStayNights)},
		{Name: "Longest stay", Meta: nights(terms.MaxStayNights)},
		{Name: "Deposit", Meta: fmt.Sprintf("%d%% of the total at booking, the balance %d days before arrival",
			terms.DepositPercent, terms.BalanceLeadDays)},
		{Name: "Free cancellation", Meta: fmt.Sprintf("Up to %d days before arrival", terms.FreeCancellationLeadDays)},
		{Name: "NH Meals & Rooms tax", Meta: terms.TaxRatePercent + "%"},
		{Name: "Card processing retained on a refund", Meta: terms.RefundProcessingPercent + "%"},
	})
	return meta
}

// nights renders a count the way the policies page does, because "1 nights" is
// the sort of thing a person notices and a model repeats.
func nights(n int) string {
	if n == 1 {
		return "1 night"
	}
	return fmt.Sprintf("%d nights", n)
}

// copyFor is the owner's prose for a page, read once and returned twice over:
// cut to a sentence for the meta description, and whole for the body the server
// renders (prerender.go).
//
// Both empty when they have not written any, which emits no meta description at
// all and renders no paragraph. That is the same choice the page makes, and it
// is the right one: an invented sentence about the food would sit in search
// results long after somebody stopped remembering it was invented.
//
// One call rather than one per consumer, because this runs on every document
// the fallback serves and the second read would be pure cost.
func (s *siteMeta) copyFor(ctx context.Context, slug string) (description string, paras []string) {
	description, paras, _ = s.copyAndPhotos(ctx, slug)
	return description, paras
}

// copyAndPhotos is copyFor plus the page's photographs, which the same read
// already returned — for the home page, whose first photograph is the backdrop
// the head preloads.
func (s *siteMeta) copyAndPhotos(ctx context.Context, slug string) (description string, paras []string, photos []console.Photo) {
	if s.ops == nil {
		return "", nil, nil
	}
	page, err := s.ops.PageFor(ctx, slug)
	if err != nil {
		s.warn("page copy for "+slug, err)
		return "", nil, nil
	}
	if !page.Written {
		return "", nil, page.Photos
	}
	// The body, not the heading: a heading is two or three words and a
	// description wants a sentence. Falls back to the heading for a page that
	// has one and no body.
	description = summarise(page.Body)
	if description == "" {
		description = summarise(page.Heading)
	}
	return description, paragraphs(page.Body), page.Photos
}

// cards is the rooms index read model — the same one GET /api/rooms answers
// with, so the head and the page it is attached to describe the same seven
// rooms at the same prices.
func (s *siteMeta) cards(ctx context.Context) ([]RoomCard, bool) {
	if s.q == nil {
		return nil, false
	}
	cards, err := roomCards(ctx, s.q)
	if err != nil {
		s.warn("rooms", err)
		return nil, false
	}
	return cards, true
}

// leadPhoto is the first real photograph on the site, for a page that has no
// single subject of its own. Empty until the owner has uploaded one, which
// means no og:image rather than a placeholder line drawing in a link preview.
func (s *siteMeta) leadPhoto(cards []RoomCard) string {
	for _, card := range cards {
		if len(card.Photos) > 0 {
			return s.absolute(card.Photos[0].URL)
		}
	}
	return ""
}

func (s *siteMeta) absolutePhotos(photos []Photo) []any {
	out := make([]any, 0, len(photos))
	for _, p := range photos {
		if url := s.absolute(p.URL); url != "" {
			out = append(out, url)
		}
	}
	return out
}

func (s *siteMeta) absoluteEventPhotos(photos []console.Photo) []any {
	out := make([]any, 0, len(photos))
	for _, p := range photos {
		if url := s.absolute(p.Path); url != "" {
			out = append(out, url)
		}
	}
	return out
}

// absolute turns a stored path into a URL a crawler can fetch, and returns
// nothing at all when there is no origin to build one from.
//
// Empty rather than relative on purpose: og:image and the canonical link are
// both defined as absolute, and a relative value in either is not a smaller
// version of the right answer — it is a tag that gets ignored, or worse,
// resolved against whatever origin scraped the page.
func (s *siteMeta) absolute(path string) string {
	if s.siteURL == "" || path == "" {
		return ""
	}
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return strings.TrimSuffix(s.siteURL, "/") + path
}

// pageEdits is when each page's prose was last saved, keyed by slug, for the
// sitemap's <lastmod>.
//
// One query for all of them rather than one per page. A slug with no row has
// never been written and is absent rather than zero, which is what keeps an
// unwritten page from claiming it changed at the epoch.
func (s *siteMeta) pageEdits(ctx context.Context) map[string]time.Time {
	edited := map[string]time.Time{}
	if s.q == nil {
		return edited
	}
	rows, err := s.q.ListPageCopy(ctx)
	if err != nil {
		s.warn("page copy timestamps", err)
		return edited
	}
	for _, row := range rows {
		edited[row.Slug] = row.UpdatedAt
	}
	return edited
}

// terms is the policy figures for the served policies page, from the same
// settings row GET /api/policies answers with.
func (s *siteMeta) terms(ctx context.Context) (policyTerms, bool) {
	if s.q == nil {
		return policyTerms{}, false
	}
	terms, err := policyTermsFor(ctx, s.q)
	if err != nil {
		s.warn("policy terms", err)
		return policyTerms{}, false
	}
	return terms, true
}

func (s *siteMeta) warn(what string, err error) {
	// A page still has to render. Structured data is the part of the document
	// nobody can see, and failing the request over it would take the visible
	// page down with it.
	slog.Warn("serving a page without its "+what, "err", err)
}

// marshalLD serialises a block, escaping <, > and & into \u sequences on the
// way — which is what makes it safe inside a <script> element no matter what
// the owner typed into the console.
func marshalLD(block map[string]any) template.JS {
	encoded, err := json.Marshal(block)
	if err != nil {
		slog.Warn("dropping a JSON-LD block", "err", err)
		return ""
	}
	return template.JS(encoded)
}

// dollars renders integer cents for schema.org, which wants a decimal string.
// Integer division and a zero-padded remainder, so no float exists here either.
func dollars(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// summarise is the owner's prose cut down to a meta description.
//
// The first paragraph only — blank lines separate paragraphs in page copy, and
// a description that runs two of them together reads as one confused sentence.
// The cut lands on a word boundary, because a search engine truncating it again
// mid-word is the look this is meant to avoid.
func summarise(body string) string {
	paragraph := strings.TrimSpace(body)
	if cut := strings.Index(paragraph, "\n\n"); cut >= 0 {
		paragraph = strings.TrimSpace(paragraph[:cut])
	}
	paragraph = strings.Join(strings.Fields(paragraph), " ")

	if len([]rune(paragraph)) <= metaDescriptionLimit {
		return paragraph
	}

	runes := []rune(paragraph)[:metaDescriptionLimit]
	for i := len(runes) - 1; i > 0; i-- {
		if unicode.IsSpace(runes[i]) {
			return strings.TrimRight(string(runes[:i]), " ,;:—-") + "…"
		}
	}
	return string(runes) + "…"
}

// imagePreload is one <link rel="preload" as="image">.
type imagePreload struct {
	Href string
	Type string
	// SrcSet is `imagesrcset="…" imagesizes="…"`, built and escaped in Go.
	// html/template reads any attribute with "src" in its name as a URL and
	// would percent-encode the spaces a srcset is made of.
	SrcSet template.HTMLAttr
}

// backdropPreload preloads the first of the home page's photographs, at the
// same candidates and sizes the slideshow's <picture> offers (Home.tsx), so the
// browser reuses the file rather than fetching a second rung. WebP when it was
// written, because that is the <source> a browser that can read it takes.
func backdropPreload(photos []console.Photo) *imagePreload {
	if len(photos) == 0 {
		return nil
	}
	return photoPreload(photos[0].Path, photos[0].Ladder, "100vw")
}

// The `sizes` the room photographs are drawn at, copied from the components
// that draw them. A preload at different sizes picks a different rung of the
// ladder, and the browser then downloads the photograph twice: change these
// with the components, never apart from them.
const (
	// The first card on /rooms (web/src/routes/Rooms.tsx, Card).
	roomCardSizes = "(min-width: 1024px) 444px, (min-width: 640px) calc(50vw - 68px), calc(100vw - 64px)"
	// A room page's gallery (web/src/components/Gallery.tsx): one photograph
	// fills the column, and the first of several sits beside the thumbnails.
	galleryOneSizes  = "(min-width: 1024px) 1024px, 100vw"
	galleryManySizes = "(min-width: 640px) 66vw, 100vw"
)

// roomPhotoPreload preloads the photograph the rooms page or a room's page
// paints largest (A11Y-7). Both pages draw it only after the bundle has run
// and the API has answered, so on a phone it arrived a second and more after
// everything else; this starts it with the stylesheet. Nothing for a room
// with no photograph, whose placeholder is a few hundred bytes of SVG.
func roomPhotoPreload(photos []Photo, sizes string) *imagePreload {
	if len(photos) == 0 {
		return nil
	}
	return photoPreload(photos[0].URL, photos[0].Ladder, sizes)
}

// photoPreload is one photograph's preload, with the candidates and sizes its
// <picture> offers (components/Photo.tsx): WebP when it was written, because
// that is the <source> a browser that can read it takes.
func photoPreload(href string, ladder media.Ladder, sizes string) *imagePreload {
	preload := &imagePreload{Href: href}
	srcset := ladder.JPEG
	if ladder.WebP != "" {
		srcset, preload.Type = ladder.WebP, "image/webp"
	}
	if srcset != "" {
		preload.SrcSet = template.HTMLAttr(`imagesrcset="` + template.HTMLEscapeString(srcset) +
			`" imagesizes="` + template.HTMLEscapeString(sizes) + `"`)
	}
	return preload
}

// headTemplate is the injected block.
//
// html/template rather than string concatenation because every value in it is
// the owner's: a page heading typed on a phone reaches an HTML attribute here,
// and page copy is deliberately plain text with no markdown parser precisely so
// that there is no way to put markup on the public site from the console. This
// is the other half of that promise.
var headTemplate = template.Must(template.New("head").Parse(
	`<title>` + tabTitle + `{{with .Tab}} · {{.}}{{end}}</title>` +
		`{{with .Description}}<meta name="description" content="{{.}}">{{end}}` +
		`{{if .NoIndex}}<meta name="robots" content="noindex, nofollow">{{end}}` +
		`{{with .Preload}}<link rel="preload" as="image" href="{{.Href}}"{{with .Type}} type="{{.}}"{{end}}` +
		`{{with .SrcSet}} {{.}}{{end}} fetchpriority="high">{{end}}` +
		`{{with .Canonical}}<link rel="canonical" href="{{.}}">{{end}}` +
		`<meta property="og:site_name" content="` + innName + `">` +
		`<meta property="og:type" content="website">` +
		`<meta property="og:title" content="{{.Title}}">` +
		`{{with .Description}}<meta property="og:description" content="{{.}}">{{end}}` +
		`{{with .Canonical}}<meta property="og:url" content="{{.}}">{{end}}` +
		`{{with .Image}}<meta property="og:image" content="{{.}}">` +
		`<meta name="twitter:card" content="summary_large_image">{{end}}` +
		`{{range .LD}}<script type="application/ld+json">{{.}}</script>{{end}}`,
))

func (m headMeta) render() ([]byte, error) {
	var out strings.Builder
	if err := headTemplate.Execute(&out, m); err != nil {
		return nil, err
	}
	return []byte(out.String()), nil
}

// canonicalPath normalises the request path before it is matched or published.
// A trailing slash and an escaped byte both address the same page, and a
// canonical link that disagrees with itself between two spellings of one
// address is worse than none.
func canonicalPath(raw string) string {
	if unescaped, err := url.PathUnescape(raw); err == nil {
		raw = unescaped
	}
	if raw != "/" {
		raw = strings.TrimSuffix(raw, "/")
	}
	if raw == "" {
		raw = "/"
	}
	return raw
}
