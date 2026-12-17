package httpx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"bealhouse/internal/admin"
	"bealhouse/internal/console"
	"bealhouse/internal/media"
)

// The cookies the console runs on.
//
// Both are HttpOnly, so no script on any page — including one injected into the
// admin bundle — can read them; both are SameSite=Strict, so no other site can
// cause the browser to send them at all; and both are scoped to /api/admin, so
// they never ride along on a guest's request to a public endpoint and cannot
// end up in a log line about a room search.
//
// Secure is set from the request rather than hardcoded. Hardcoded on, the
// cookie is silently dropped over plain HTTP and nobody can sign in on a
// laptop; hardcoded off, it would travel in the clear on a deployment that has
// TLS. The condition is the same isHTTPS the HSTS header uses.
const (
	sessionCookie  = "bh_admin"
	ceremonyCookie = "bh_admin_ceremony"

	// adminCookiePath keeps both cookies off every route that is not the
	// console's own API.
	adminCookiePath = "/api/admin"
)

// adminDeps is what the console's routes need.
type adminDeps struct {
	console     *admin.Console
	behindProxy bool
	siteURL     string

	// ops is everything the console does once somebody is signed in. Nil with
	// no database, which leaves the operational routes answering 503 while the
	// sign-in above them still works — so the owner gets a console that says
	// what is wrong rather than a screen of empty boxes.
	ops *console.Ops

	// media stores uploaded photographs. Nil when no directory could be
	// prepared, which leaves the upload route answering 503 with a sentence.
	media *media.Store

	// pushKey is the VAPID public key a browser subscribes against. Public by
	// design — it can do nothing on its own — and empty on a deployment with no
	// keys, which is how the console knows to say notifications are off rather
	// than offering a button that subscribes against nothing.
	pushKey string
}

// setCookie writes one of the console's cookies with the whole policy in one
// place, so a new call site cannot quietly ship a weaker one.
func setCookie(w http.ResponseWriter, r *http.Request, behindProxy bool, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     adminCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   isHTTPS(r, behindProxy),
		SameSite: http.SameSiteStrictMode,
	})
}

func clearCookie(w http.ResponseWriter, r *http.Request, behindProxy bool, name string) {
	setCookie(w, r, behindProxy, name, "", -1)
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// forbiddenAdmin is the one refusal the console's auth ever gives.
//
// It matches admin.ErrDenied's reasoning: a caller must not be able to tell an
// expired session from a forged one, or a spent invitation from an invented
// one, because the difference is exactly what tells them which guesses are
// worth repeating.
func forbiddenAdmin(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not signed in"})
}

// deniedEnrollment is the same refusal, worded for the page it lands on.
//
// Enrollment is the one anonymous surface where "not signed in" is true of
// everybody and tells the owner nothing about the link in their hand. This
// still says exactly one thing to expired, already spent, forged and
// never-existed alike — the wording changes, not what it distinguishes.
func deniedEnrollment(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, map[string]string{
		"error": "that invitation is not valid; it may have expired or already been used",
	})
}

// identityKey is where RequireAdmin leaves who the caller is.
type identityKey struct{}

// currentAdmin reads what requireAdmin established. Only meaningful behind it.
func currentAdmin(r *http.Request) admin.Identity {
	id, _ := r.Context().Value(identityKey{}).(admin.Identity)
	return id
}

func contextWithIdentity(ctx context.Context, id admin.Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// requireAdmin refuses anything without a live session.
//
// Nothing behind this reads a user id from the request. The only thing that
// says who the caller is, anywhere in the console, is the session cookie
// resolved here — which is what stops one owner's console being pointed at
// another account by editing a path.
func requireAdmin(console *admin.Console, behindProxy bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if console == nil {
				forbiddenAdmin(w)
				return
			}

			id, err := console.Authenticate(r.Context(), cookieValue(r, sessionCookie))
			if err != nil {
				forbiddenAdmin(w)
				return
			}

			// The session rolled forward, so the cookie rolls with it. Not on
			// every request: the session is touched at most once an hour, and
			// the cookie follows the row rather than the request.
			if id.Renewed {
				setCookie(w, r, behindProxy, sessionCookie, cookieValue(r, sessionCookie),
					maxAgeUntil(id.ExpiresAt))
			}

			ctx := contextWithIdentity(r.Context(), id)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// sameSiteOnly is the second lock against a cross-site request forging an
// action inside a live console.
//
// SameSite=Strict on the cookie is the first, and on every browser in use it is
// enough on its own. This is here because "enough on every browser in use" is a
// statement with a date on it, and because the two checks fail in different
// ways:
//
//   - Sec-Fetch-Site is set by the browser and cannot be set by page script. A
//     request that announces itself as cross-site is refused outright.
//   - A JSON content type cannot be produced by an HTML form, which is the one
//     cross-origin request shape that needs no CORS preflight. Requiring it on
//     writes means any forged request has to pass a preflight this server never
//     answers.
//
// GET and HEAD are exempt: they change nothing, and the console's reads are
// behind the session anyway.
func sameSiteOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "cross-site requests are not accepted here",
			})
			return
		}

		// A content type that is present has to be JSON. A POST has to carry
		// one even with no body — the SPA's request() always sends it — because
		// POST is the one write a page on another site can send without a
		// preflight, and fetch with mode 'no-cors' and a Blob body sends it with
		// no Content-Type at all. DELETE and the rest cannot cross origins
		// without a preflight, so an absent header there is left alone.
		ct := r.Header.Get("Content-Type")
		if ct != "" || r.Method == http.MethodPost {
			if mediaType := strings.TrimSpace(strings.Split(ct, ";")[0]); !strings.EqualFold(mediaType, "application/json") {
				writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{
					"error": "this endpoint takes application/json",
				})
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

// adminUnavailable answers when the console has no origin to verify a signature
// against.
//
// Registered rather than left absent, so a deploy that forgot SITE_URL gets a
// sentence explaining itself instead of the SPA's index.html and a login page
// that never works.
func adminUnavailable(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "the admin console is not configured on this deployment",
	})
}

// mountAdmin registers the console's API.
//
// **Every group below applies one of the two cross-site rules, and which one is
// the only thing that differs.** sameSiteOnly is the default and covers
// everything that sends JSON; uploadsAreSameSite covers the single route that
// sends a file and therefore cannot. They are applied per group rather than once
// at the top so that adding a route without one is a visible omission in this
// function rather than an invisible inheritance — and so the upload's weaker
// rule cannot leak onto a neighbour by being installed above it.
func mountAdmin(api chi.Router, d adminDeps, limit func(http.Handler) http.Handler) {
	api.Route("/admin", func(ad chi.Router) {
		// Nothing the console answers is for a cache. Its reads are guest
		// names, emails, phones and notes; its refusals and sign-in answers are
		// about one browser's session. Set before any route so no group can be
		// mounted without it — the unconfigured 503 included.
		ad.Use(noStore)

		if d.console == nil {
			ad.Use(sameSiteOnly)
			ad.HandleFunc("/*", adminUnavailable)
			return
		}

		// Sign-in is the one anonymous surface here, so it carries its own
		// tight allowance. Not because a passkey can be guessed — it cannot —
		// but because each call writes a challenge row, and an endpoint that
		// writes on an unauthenticated request is one somebody will point a
		// loop at.
		ad.Group(func(auth chi.Router) {
			auth.Use(sameSiteOnly)
			auth.Use(limit)

			auth.Post("/auth/login/begin", adminLoginBegin(d))
			auth.Post("/auth/login/finish", adminLoginFinish(d))
			auth.Post("/auth/enroll/begin", adminEnrollBegin(d))
			auth.Post("/auth/enroll/finish", adminEnrollFinish(d))
		})

		// Signing out needs no session: a caller holding a cookie that has
		// already expired still wants it cleared, and answering 401 would leave
		// a dead cookie in the browser forever.
		ad.Group(func(out chi.Router) {
			out.Use(sameSiteOnly)
			out.Post("/auth/logout", adminLogout(d))
		})

		// Uploading a photograph, which is the one write here that sends a file
		// rather than JSON. Behind the session like everything else; the rule
		// above it is the one difference, and uploadsAreSameSite says what that
		// costs.
		ad.Group(func(up chi.Router) {
			up.Use(uploadsAreSameSite)
			up.Use(requireAdmin(d.console, d.behindProxy))

			if d.media == nil {
				up.Post("/photos", mediaUnavailable)
			} else {
				up.Post("/photos", uploadPhoto(d.media))
			}
		})

		ad.Group(func(in chi.Router) {
			in.Use(sameSiteOnly)
			in.Use(requireAdmin(d.console, d.behindProxy))

			in.Get("/me", adminMe(d))
			in.Get("/devices", adminDevices(d))
			in.Get("/passkeys", adminPasskeys(d))
			in.Post("/passkeys/invite", adminInvite(d))
			in.Delete("/passkeys/{id}", adminRevokePasskey(d))
			in.Post("/sessions/revoke-all", adminRevokeAllSessions(d))

			// Notifications for this browser. Subscribing is a POST because it
			// writes, and unsubscribing is one too rather than a DELETE with a
			// body — the endpoint is several hundred characters and belongs
			// nowhere near a URL.
			in.Get("/push", adminPushSettings(d))
			in.Post("/push/subscribe", adminPushSubscribe(d))
			in.Post("/push/unsubscribe", adminPushUnsubscribe(d))

			// Everything the console actually does, mounted inside this group
			// so being behind the session is a property of where it sits rather
			// than of each of forty handlers remembering to check.
			mountConsole(in, d.ops)
		})
	})
}

func adminLoginBegin(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		assertion, ceremony, err := d.console.BeginLogin(r.Context())
		if err != nil {
			serverError(w, r, err)
			return
		}

		setCookie(w, r, d.behindProxy, ceremonyCookie,
			base64.RawURLEncoding.EncodeToString(ceremony), 300)
		writeJSON(w, http.StatusOK, assertion)
	}
}

// ceremonyBodyLimit bounds what a phone sends back to finish a sign-in or an
// enrollment (SWEEP-5). The body is handed to the WebAuthn library, which reads
// it as it comes, and it arrives before anybody is authenticated. A passkey's
// answer is a few kilobytes even with an attestation certificate chain on it.
const ceremonyBodyLimit = 64 << 10

func adminLoginFinish(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, ceremonyBodyLimit)
		ceremony := ceremonyFrom(r)
		clearCookie(w, r, d.behindProxy, ceremonyCookie)

		session, id, err := d.console.FinishLogin(r.Context(), ceremony, r)
		if errors.Is(err, admin.ErrDenied) {
			forbiddenAdmin(w)
			return
		}
		if err != nil {
			serverError(w, r, err)
			return
		}

		signIn(w, r, d, session)
		writeJSON(w, http.StatusOK, meResponse{Name: id.Name})
	}
}

func adminEnrollBegin(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			badRequest(w, "expected a JSON body with an enrollment token")
			return
		}

		creation, ceremony, err := d.console.BeginEnrollment(r.Context(), body.Token)
		if errors.Is(err, admin.ErrDenied) {
			deniedEnrollment(w)
			return
		}
		if err != nil {
			serverError(w, r, err)
			return
		}

		setCookie(w, r, d.behindProxy, ceremonyCookie,
			base64.RawURLEncoding.EncodeToString(ceremony), 300)
		writeJSON(w, http.StatusOK, creation)
	}
}

func adminEnrollFinish(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, ceremonyBodyLimit)
		ceremony := ceremonyFrom(r)
		clearCookie(w, r, d.behindProxy, ceremonyCookie)

		session, id, err := d.console.FinishEnrollment(r.Context(), ceremony, r)
		if errors.Is(err, admin.ErrDenied) {
			deniedEnrollment(w)
			return
		}
		if err != nil {
			serverError(w, r, err)
			return
		}

		signIn(w, r, d, session)
		writeJSON(w, http.StatusOK, meResponse{Name: id.Name})
	}
}

func adminLogout(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.console != nil {
			if err := d.console.SignOut(r.Context(), cookieValue(r, sessionCookie)); err != nil {
				serverError(w, r, err)
				return
			}
		}
		clearCookie(w, r, d.behindProxy, sessionCookie)
		w.WriteHeader(http.StatusNoContent)
	}
}

type meResponse struct {
	Name string `json:"name"`
}

func adminMe(_ adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, meResponse{Name: currentAdmin(r).Name})
	}
}

func adminDevices(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		devices, err := d.console.Devices(r.Context(), currentAdmin(r).UserID, cookieValue(r, sessionCookie))
		if err != nil {
			serverError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, devices)
	}
}

func adminPasskeys(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		keys, err := d.console.Passkeys(r.Context(), currentAdmin(r).UserID)
		if err != nil {
			serverError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, keys)
	}
}

// adminInvite mints the link that enrols the second phone.
//
// Behind the session, so the only two ways to create one are an already-trusted
// phone and shell access to the server. The response carries the URL rather
// than the bare token because the owner is about to send it to themselves and a
// naked token is a thing people paste into the wrong box.
func adminInvite(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Label string `json:"label"`
		}
		// A missing body is fine; the label has a default.
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)

		enrollment, err := d.console.MintEnrollment(r.Context(), strings.TrimSpace(body.Label))
		if err != nil {
			serverError(w, r, err)
			return
		}

		slog.Info("an admin enrollment invitation was created", "label", enrollment.Label)

		writeJSON(w, http.StatusCreated, map[string]any{
			"url":       admin.EnrollURL(d.siteURL, enrollment.Token),
			"label":     enrollment.Label,
			"expiresAt": enrollment.ExpiresAt.Format(time.RFC3339),
		})
	}
}

func adminRevokePasskey(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := base64.RawURLEncoding.DecodeString(chi.URLParam(r, "id"))
		if err != nil {
			badRequest(w, "that is not a passkey id")
			return
		}

		err = d.console.RevokePasskey(r.Context(), currentAdmin(r).UserID, id)
		switch {
		case errors.Is(err, admin.ErrLastPasskey):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		case errors.Is(err, admin.ErrDenied):
			forbiddenAdmin(w)
		case err != nil:
			serverError(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// adminRevokeAllSessions signs every phone out, including this one.
//
// The button for a handset that has gone missing with the console open. It
// leaves the passkeys alone, so the owner signs straight back in on the phone
// they still have.
func adminRevokeAllSessions(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := d.console.SignOutEverywhere(r.Context(), currentAdmin(r).UserID); err != nil {
			serverError(w, r, err)
			return
		}
		clearCookie(w, r, d.behindProxy, sessionCookie)
		w.WriteHeader(http.StatusNoContent)
	}
}

// signIn writes the session cookie.
//
// MaxAge matches the session's own expiry, so a browser that drops the cookie
// and a server that refuses the row happen at roughly the same moment rather
// than leaving a cookie that is sent for months after it stopped working.
//
// **The session the cookie held until now is ended first** (SEC-7). Signing in
// again from a browser that already had a session replaces its cookie, and
// the row behind the old one would otherwise stay live for the rest of its
// window, with nothing that holds it but a copy taken earlier. Best effort: the
// new session is already open, and failing the sign-in over the old one would
// leave the owner with neither.
func signIn(w http.ResponseWriter, r *http.Request, d adminDeps, s admin.Session) {
	if old := cookieValue(r, sessionCookie); old != "" && old != s.Token && d.console != nil {
		if err := d.console.SignOut(r.Context(), old); err != nil {
			logRequestError(r, err)
		}
	}
	setCookie(w, r, d.behindProxy, sessionCookie, s.Token, maxAgeUntil(s.ExpiresAt))
}

// maxAgeUntil is a cookie's MaxAge for a session that ends at t. Never zero or
// less, which net/http would write as "delete this cookie" on a session that
// is still live for a few more seconds.
func maxAgeUntil(t time.Time) int {
	if secs := int(time.Until(t).Seconds()); secs > 0 {
		return secs
	}
	return 1
}

// ceremonyFrom reads the in-progress ceremony's id.
//
// From the cookie and never from the body: the browser proves which challenge
// is its own by holding the cookie the begin step set, and a body-supplied id
// would let anyone name somebody else's ceremony.
func ceremonyFrom(r *http.Request) []byte {
	raw := cookieValue(r, ceremonyCookie)
	if raw == "" {
		return nil
	}
	id, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil
	}
	return id
}

// adminPushSettings tells the console whether notifications are possible here,
// and what to subscribe against.
//
// The public key is safe to serve — it identifies this server to a push service
// and can do nothing on its own — and an empty one is the honest answer on a
// deployment with no keys, which is what stops the console offering a switch
// that would subscribe a phone against nothing.
func adminPushSettings(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{
			"publicKey":   d.pushKey,
			"configured":  d.pushKey != "",
			"subscribers": 0,
		}

		if d.ops != nil {
			n, err := d.ops.PushSubscriberCount(r.Context())
			if err != nil {
				serverError(w, r, err)
				return
			}
			out["subscribers"] = n
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// adminPushSubscribe records where this browser wants its notifications.
func adminPushSubscribe(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.ops == nil {
			databaseRequired(w, r)
			return
		}

		var sub console.PushSubscription
		if err := decodeBody(w, r, &sub); err != nil {
			consoleError(w, r, err)
			return
		}

		// From the session, never from the body. The rule the whole console
		// runs on: nothing behind the gate learns who the caller is from
		// anything the caller sent.
		id := currentAdmin(r)

		if err := d.ops.SavePushSubscription(r.Context(), id.UserID, sub); err != nil {
			consoleError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// adminPushUnsubscribe stops notifications reaching this browser.
func adminPushUnsubscribe(d adminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.ops == nil {
			databaseRequired(w, r)
			return
		}

		var body struct {
			Endpoint string `json:"endpoint"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			consoleError(w, r, err)
			return
		}

		if err := d.ops.ForgetPushSubscription(r.Context(), currentAdmin(r).UserID, body.Endpoint); err != nil {
			consoleError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// noStore keeps a response out of every cache: a shared one between the
// browser and this server, and the browser's own disk on a machine somebody
// else uses next (PRIV-3).
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
