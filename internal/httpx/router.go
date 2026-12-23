// Package httpx wires the HTTP surface: the JSON API under /api and the
// embedded SPA on everything else.
package httpx

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/admin"
	"bealhouse/internal/booking"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/media"
	"bealhouse/internal/payments"
)

// Deps are the collaborators the HTTP layer needs. Pool may be nil when the
// server is started without a DATABASE_URL.
type Deps struct {
	Pool *pgxpool.Pool
	SPA  fs.FS

	// Gateway is the card processor. Never nil: with no keys configured it is
	// gateway.Disabled, whose every operation fails and whose endpoints answer
	// 503. A nil check here would be a fourth way to express "payments are off"
	// and one more place to get it wrong.
	Gateway payments.Gateway

	// StripePublishableKey identifies the account to the card form in the
	// browser. Public by design — it can do nothing on its own — and served to
	// the page with the payment it belongs to.
	StripePublishableKey string

	// StripeWebhookSecret verifies that a delivery really came from Stripe.
	// Empty leaves the webhook route unregistered rather than unverified.
	StripeWebhookSecret string

	// OwnerEmail gets the inn's own copy of a confirmed booking. Empty sends
	// none.
	OwnerEmail string

	// Links signs the manage-booking capability that reaches a guest in their
	// confirmation (decision #19). Nil when no secret is configured, which
	// leaves the routes behind it registered and refusing rather than absent:
	// a guest clicking an old link is owed "this link is not valid", not a page
	// of JavaScript that never loads.
	Links *booking.Links

	// SiteURL is the public origin the manage link is built on. Emails cannot
	// carry a relative path.
	SiteURL string

	// BehindProxy says a trusted reverse proxy terminates TLS in front of this
	// server, which is the deployed shape (Caddy, decision #2). It decides
	// whether X-Forwarded-For and X-Forwarded-Proto are believed at all: on a
	// directly exposed port both are attacker-supplied, and believing them
	// would hand anyone a way around the rate limits below.
	BehindProxy bool

	// Console is admin authentication (decision #15). Nil when the deployment
	// has no origin to verify a passkey against, which leaves the routes
	// registered and answering 503 rather than absent — a console that cannot
	// be configured should say so, not serve the SPA's index.html to an API
	// call and let the owner debug a login page that never works.
	Console *admin.Console

	// Ops is everything the console does once somebody is signed in, and the
	// source of the marketing site's owner-managed content besides. Nil with no
	// database, which leaves both sets of routes answering 503.
	//
	// Separate from Console because they fail independently: a deployment with
	// a database and no SITE_URL can serve the restaurant menu perfectly well
	// while refusing every sign-in, and one with neither should say so twice
	// rather than once.
	Ops *console.Ops

	// PushPublicKey is the VAPID key a browser subscribes for notifications
	// against. Public by design, like the Stripe publishable key: it identifies
	// this server to a push service and can do nothing on its own. Empty when no
	// keys are configured, which is what tells the console to say notifications
	// are off rather than offer a switch that subscribes against nothing.
	PushPublicKey string

	// Media stores and serves the photographs the owner uploads (decision #16).
	// Nil when no directory could be prepared, which leaves both the upload
	// route and /media/* answering 503 with a sentence rather than 404 — a
	// photograph that fails should say why.
	Media *media.Store
}

func NewRouter(d Deps) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(recoverPanics)
	r.Use(secureHeaders(d.BehindProxy))
	// Ahead of routing, so no handler can be reached with a NUL in a path
	// parameter (nul.go).
	r.Use(nulIsNotAnAddress)
	// Anything served under a host that is not SITE_URL's — the staging
	// address once the site has moved — is marked noindex (offsite.go).
	r.Use(noindexOffSite(d.SiteURL))
	// A HEAD is answered by the GET route at the same address (SWEEP-7).
	// Without this only the SPA fallback answered HEAD; every route registered
	// with Get — /api/health, robots.txt, sitemap.xml, llms.txt, /media — gave
	// 405, which an uptime monitor probing with HEAD reports as the site being
	// down. The GET handler runs as usual and net/http drops the body. The
	// same-site guards already count HEAD as a read, so no write is reachable.
	r.Use(middleware.GetHead)

	// A slow or stuck handler must not hold a connection forever. Shorter than
	// the server's WriteTimeout so the handler is the thing that gives up, and
	// the client gets an answer rather than a dropped socket.
	r.Use(middleware.Timeout(20 * time.Second))

	// What this layer contributes to the mail payments queues, gathered once so
	// the webhook and its dev stand-in cannot be given different answers.
	letters := letterhead{ownerEmail: d.OwnerEmail, links: d.Links, siteURL: d.SiteURL}

	reads := newLimiter(apiRate, apiBurst)
	owners := newLimiter(consoleRate, consoleBurst)
	bookings := newLimiter(bookingRate, bookingBurst)
	paying := newLimiter(paymentRate, paymentBurst)
	inquiries := newLimiter(inquiryRate, inquiryBurst)

	r.Route("/api", func(api chi.Router) {
		api.Use(visitorsOrConsole(rateLimit(reads, d.BehindProxy), rateLimit(owners, d.BehindProxy)))

		api.Get("/health", health(d.Pool))

		// Creating a booking is the one anonymous endpoint that takes inventory
		// off sale, so it carries a much tighter limit on top of the shared
		// one: the cost of abusing it is the owner's revenue rather than some
		// CPU. Bound to the route rather than to either branch below, so the
		// limit is a property of the endpoint and cannot be left off by
		// whichever arm someone edits next.
		makeBooking := databaseRequired
		if d.Pool != nil {
			// Booking needs to start its own transaction rather than borrow a
			// connection, because the booking and the hold that reserves its
			// room have to commit together or not at all.
			makeBooking = createBooking(d.Pool, d.Links)
		}
		// sameSiteOnly on all four anonymous writes, and ahead of the limiter.
		// Taking JSON is not enough on its own: a text/plain form posted from
		// any other site needs no preflight and can still carry a valid JSON
		// body, and every visitor it lands on would then take a hold from
		// their own address. Refused before the limiter so a forged post does
		// not spend the visitor's own allowance either.
		api.With(sameSiteOnly, rateLimit(bookings, d.BehindProxy)).Post("/bookings", makeBooking)

		// Opening a payment calls out to the processor on the inn's account, so
		// it gets its own allowance rather than sharing the readers' loose one.
		// It takes no inventory off sale, so it does not need booking's.
		openPayment := databaseRequired
		if d.Pool != nil {
			openPayment = createPaymentIntent(db.New(d.Pool), d.Gateway, d.StripePublishableKey, d.Links)
		}
		api.With(sameSiteOnly, rateLimit(paying, d.BehindProxy)).
			Post("/bookings/{code}/payment-intent", openPayment)

		// Standing in for the card form, and only ever that. The route exists
		// exactly when the processor is the fake — which needs STRIPE_FAKE set,
		// no Stripe variable configured, and ENV=dev — so it is registered by
		// the same decision that decided money cannot move, rather than by a
		// separate flag that could disagree with it.
		if fake, ok := d.Gateway.(*gateway.Fake); ok && d.Pool != nil {
			slog.Warn("registering the FAKE payment route at POST /api/dev/pay/{code}")
			api.With(rateLimit(paying, d.BehindProxy)).
				Post("/dev/pay/{code}", devPay(fake, d.Pool, d.StripeWebhookSecret, letters))
		}

		// Cancelling moves money, so it shares the payment allowance rather than
		// the readers' loose one. The signed link is the real gate; the limit is
		// what stops a leaked one being used to hammer the processor.
		cancel := databaseRequired
		if d.Pool != nil {
			cancel = cancelBooking(d.Pool, d.Links)
		}
		api.With(sameSiteOnly, rateLimit(paying, d.BehindProxy)).Post("/bookings/{code}/cancel", cancel)

		if d.Pool != nil {
			q := db.New(d.Pool)
			api.Get("/availability", searchAvailability(q))
			api.Get("/calendar", calendar(q))
			api.Get("/rooms", rooms(q))
			api.Get("/rooms/{slug}", room(q))
			api.Get("/bookings/{code}", getBooking(q))
			api.Get("/bookings/{code}/manage", manageBooking(q, d.Links))
			api.Get("/bookings/{code}/confirmation.pdf", confirmationPDF(q, d.Links))

			// The marketing site's owner-managed content. Reads, and the one
			// anonymous write that is not a booking — an events inquiry, which
			// takes no inventory off sale and spends nothing, but does put a
			// row in front of the owner and a notification on their phone, so
			// it carries its own small allowance on top of the readers'.
			api.Get("/menu", menu(d.Ops))
			api.Get("/events", events(d.Ops))
			api.Get("/copy/{slug}", pageCopy(d.Ops))
			api.Get("/attractions", attractions(d.Ops))
			api.With(sameSiteOnly, rateLimit(inquiries, d.BehindProxy)).Post("/inquiries", submitInquiry(d.Ops))

			// The booking and refund rules, read from settings and from
			// pricing rather than written into the copy — so the page a
			// guest is asked to agree to cannot drift from what the code
			// will actually do to their money.
			api.Get("/policies", policies(q))
		} else {
			// Better an honest 503 than a route that silently does not exist.
			api.Get("/availability", databaseRequired)
			api.Get("/calendar", databaseRequired)
			api.Get("/rooms", databaseRequired)
			api.Get("/rooms/{slug}", databaseRequired)
			api.Get("/bookings/{code}", databaseRequired)
			api.Get("/bookings/{code}/manage", databaseRequired)
			api.Get("/bookings/{code}/confirmation.pdf", databaseRequired)
			api.Get("/menu", databaseRequired)
			api.Get("/events", databaseRequired)
			api.Get("/copy/{slug}", databaseRequired)
			api.Get("/attractions", databaseRequired)
			api.Get("/policies", databaseRequired)
			api.With(sameSiteOnly, rateLimit(inquiries, d.BehindProxy)).Post("/inquiries", databaseRequired)
		}

		// The owner's console. Everything under it that reads or writes real
		// data sits behind a session; the four sign-in routes are the only
		// anonymous surface, and they carry their own allowance.
		mountAdmin(api, adminDeps{
			console:     d.Console,
			behindProxy: d.BehindProxy,
			siteURL:     d.SiteURL,
			ops:         d.Ops,
			media:       d.Media,
			pushKey:     d.PushPublicKey,
		}, rateLimit(newLimiter(adminRate, adminBurst), d.BehindProxy))

		api.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusNotFound, map[string]string{
				"error": "no such endpoint",
			})
		})
	})

	// The webhook, on the root router rather than under /api.
	//
	// It is Stripe's own route and answers to a signature rather than to this
	// server's rate limits or JSON conventions, so it does not belong in the
	// guest-facing API's middleware stack. It is also what actually confirms a
	// booking: the browser redirect does not, because a guest who pays and
	// closes the tab has still paid.
	//
	// Registered only when both a pool and a webhook secret exist. Without a
	// secret nothing could verify a delivery, and a route that accepted
	// unverified ones would let anyone confirm their own stay for free — so the
	// path is left to fall through to the 404 below, which is what makes Stripe
	// retry rather than record every event as delivered.
	if d.Pool != nil && d.StripeWebhookSecret != "" {
		r.Post("/webhooks/stripe", stripeWebhook(d.Pool, d.StripeWebhookSecret, letters))
	}

	// The owner's photographs, on the root router and *before* the SPA fallback
	// below (decision #16).
	//
	// Ahead of it because the fallback answers any GET it does not recognise
	// with index.html and a 200 — which for an <img> is a broken picture and no
	// error anywhere to say why. A missing photograph has to 404 and look like a
	// missing photograph.
	//
	// Outside /api because it is not one: no JSON, no rate limit, no session.
	// These are pictures of an inn on a public marketing page, and the CDN in
	// front of them (decision #16) should be able to serve them without ever
	// asking this process.
	if d.Media != nil {
		r.Get(media.URLPrefix+"*", serveMedia(d.Media))
	} else {
		r.Get(media.URLPrefix+"*", mediaUnavailable)
	}

	// What the marketing pages tell a crawler (decision #3).
	//
	// The head each page is served with, plus the two files that say which
	// pages exist and which to leave alone. All three read live data, because
	// the rooms are rows the owner edits — see meta.go.
	//
	// The read models come straight off the pool rather than through the rate
	// limiter under /api: this is one query on a page load a visitor is already
	// waiting for, and a crawler slowed to a 429 mid-crawl drops the page.
	pageMeta := &siteMeta{ops: d.Ops, siteURL: d.SiteURL}
	if d.Pool != nil {
		pageMeta.q = db.New(d.Pool)
	}

	// Ahead of the SPA fallback for the same reason /media/* is: served by the
	// fallback, robots.txt would be a page of HTML answering 200, and a crawler
	// parsing that as a rule set behaves unpredictably.
	r.Get("/robots.txt", robotsTXT(d.SiteURL))
	r.Get("/sitemap.xml", sitemapXML(pageMeta))
	r.Get("/llms.txt", llmsTXT(pageMeta))

	// Everything that is not /api is the SPA. No CORS, no second origin.
	//
	// Reads only. A POST to an unrouted path is not a client-side route that
	// needs index.html, it is a caller who thinks an endpoint exists — and
	// answering it with the page and a 200 is worse than answering nothing.
	// `POST /webhooks/stripe` is the case this is written for, and it still
	// matters now that the route exists: it is registered only when a webhook
	// secret is configured, so a deploy that forgets one must 404 and have
	// Stripe retry rather than answer index.html and have it record every
	// payment as delivered.
	//
	// The old WordPress site's addresses are answered first (legacy.go), so a
	// link to the inn's previous site lands on the page that replaced it.
	spa := legacy(serveSPA(d.SPA, pageMeta))
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			spa(w, r)
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{
				"error": "no such endpoint",
			})
		}
	})

	return r
}

func badRequest(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": reason})
}

// serverError logs the cause and tells the client nothing about it.
//
// The one exception is a database that cannot be reached, which is not a bug in
// the request and not something the caller can do anything about by retrying
// differently. It is the same condition databaseRequired reports, arriving
// later: configured, but not there. Answering 500 and "something went wrong"
// sends whoever is holding the phone looking for a mistake they did not make —
// the enrollment link, the token, the tunnel — when the answer is that Postgres
// is down and only the person at the machine can fix it.
//
// This leaks nothing new. /api/health already publishes "db":"down" to anyone
// who asks, deliberately, so that the binary stays diagnosable when the
// database is not.
func serverError(w http.ResponseWriter, r *http.Request, err error) {
	logRequestError(r, err)

	var connErr *pgconn.ConnectError
	if errors.As(err, &connErr) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "the database is unavailable; the server is running but cannot reach it",
		})
		return
	}

	writeJSON(w, http.StatusInternalServerError, map[string]string{
		"error": "something went wrong",
	})
}

// logRequestError is serverError's first half on its own, for the handlers that
// have already committed to a status code and a body by the time they fail.
func logRequestError(r *http.Request, err error) {
	slog.Error("request failed",
		"err", err,
		"path", r.URL.Path,
		"request_id", middleware.GetReqID(r.Context()),
	)
}

func databaseRequired(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "this endpoint needs a database; DATABASE_URL is not configured",
	})
}
