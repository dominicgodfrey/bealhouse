package httpx

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"bealhouse/internal/booking"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
)

// maxWebhookBody bounds what an unauthenticated caller can make this server
// read before the signature is checked. A PaymentIntent event is a few
// kilobytes; this is room for a very expanded one and nothing like room for a
// denial of service.
const maxWebhookBody = 256 << 10

// stripeWebhook serves POST /webhooks/stripe, which is what actually confirms a
// booking.
//
// Not the browser redirect (ARCHITECTURE.md, step 6 of the booking flow). A
// guest who pays and closes the tab has still paid, and their stay has to be
// confirmed whether or not they ever come back to the page.
//
// Registered on the **root** router rather than under /api, because that is
// where Stripe is configured to send it and because the SPA fallback answers
// GET and HEAD only — a POST to an unrouted path 404s, so an unregistered
// webhook is retried rather than recorded as delivered.
//
// The handler is deliberately thin: verify, translate, hand to the state
// machine, answer. Everything that decides anything lives in internal/payments
// and is tested against Postgres without any of this.
func stripeWebhook(beginner payments.Beginner, secret string, letters letterhead) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Read the raw body before anything else touches it. The signature is
		// computed over exactly these bytes, so a decode-and-re-encode anywhere
		// upstream makes every genuine delivery fail to verify.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
		if err != nil {
			badRequest(w, "the webhook body could not be read")
			return
		}

		delivery, err := gateway.ParseWebhook(body, r.Header.Get(gateway.SignatureHeader), secret)
		if errors.Is(err, gateway.ErrBadSignature) {
			// 401, and nothing about why. Whoever sent this either is not
			// Stripe or is replaying something old, and neither deserves help
			// telling the two apart.
			slog.Warn("rejected an unverified webhook delivery",
				"remote", clientIP(r, false), "err", err)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "signature verification failed"})
			return
		}
		if errors.Is(err, gateway.ErrNotOurs) {
			// Verified, and somebody else's: a charge taken in the dashboard, a
			// Payment Link. 200, because any other answer has Stripe redeliver
			// it for days and nothing here would ever make it ours.
			slog.Warn("ignored a payment this site did not open", "err", err)
			writeJSON(w, http.StatusOK, map[string]string{"status": string(gateway.Ignored)})
			return
		}
		if err != nil {
			// Verified, but unreadable. Not expected from Stripe at all, so it
			// is answered as an error for somebody to look at.
			slog.Error("could not read a verified webhook", "err", err)
			badRequest(w, "the webhook could not be understood")
			return
		}

		ctx := r.Context()

		switch delivery.Action {
		case gateway.Charged:
			// Attached here rather than read inside payments: the confirmation
			// and the owner's copy are queued in the transaction that records
			// the money, and where the inn's own address comes from — and what a
			// signed link looks like — is this layer's business.
			letters.attach(&delivery.Charge)

			result, err := payments.RecordCharge(ctx, beginner, delivery.Charge)
			if errors.Is(err, payments.ErrBookingNotFound) {
				unknownBooking(w, delivery.Charge)
				return
			}
			if err != nil {
				// 500 on purpose. Stripe redelivers on any non-2xx, and a
				// payment this server failed to record is exactly what the
				// redelivery is for — RecordCharge is idempotent, so the retry
				// costs nothing and losing it costs a guest their room.
				webhookFailed(w, r, err)
				return
			}
			slog.Info("recorded a payment",
				"booking", result.Code, "outcome", result.Outcome, "event", delivery.Charge.EventID)

		case gateway.Failed:
			_, err := payments.RecordFailure(ctx, beginner, delivery.Charge)
			if errors.Is(err, payments.ErrBookingNotFound) {
				unknownBooking(w, delivery.Charge)
				return
			}
			if err != nil {
				webhookFailed(w, r, err)
				return
			}
			slog.Info("recorded a declined payment", "booking", delivery.Charge.BookingCode)

		case gateway.RefundFailed:
			// 500 when the refund is not on the ledger yet: the job writes it
			// down after the processor answers, so this can arrive first, and
			// the redelivery finds it.
			delivery.RefundFailure.OwnerEmail = letters.ownerEmail
			_, err := payments.RecordRefundFailure(ctx, beginner, delivery.RefundFailure)
			if errors.Is(err, payments.ErrBookingNotFound) {
				slog.Error("a failed refund names a booking that does not exist",
					"booking", delivery.RefundFailure.BookingCode, "refund", delivery.RefundFailure.RefundID)
				writeJSON(w, http.StatusOK, map[string]string{"status": string(gateway.Ignored)})
				return
			}
			if err != nil {
				webhookFailed(w, r, err)
				return
			}
		}

		// 200 for everything that got this far, including a redelivery of work
		// already done. Asking Stripe to try again would only produce this same
		// answer, more slowly.
		writeJSON(w, http.StatusOK, map[string]string{"status": string(delivery.Action)})
	}
}

// letterhead is what this layer contributes to the messages payments queues:
// where the inn's own copy goes, and how to address a guest's manage link.
//
// One value rather than two more arguments on every handler that records a
// payment. Both are configuration, both are only ever read on the way into a
// Charge, and a webhook that grew a fifth positional string would be one where
// nobody notices two of them swapped.
type letterhead struct {
	ownerEmail string
	links      *booking.Links
	siteURL    string
}

// attach fills in the parts of a Charge that this layer owns.
func (l letterhead) attach(c *payments.Charge) {
	c.OwnerEmail = l.ownerEmail

	// Nil when no signing secret is configured, and left nil rather than made
	// into a function returning "": the template checks one thing, and the
	// difference between "no link" and "an empty link" is not worth teaching it.
	if l.links == nil || l.siteURL == "" {
		return
	}
	c.ManageURL = func(code string, expires time.Time) string {
		return l.links.URL(l.siteURL, code, expires)
	}
}

// unknownBooking answers 200 for a payment naming a booking this database does
// not have, and logs it as an error. Money taken against a booking that is not
// here needs a person, and a redelivery would only find the same nothing; a
// sandbox booking's payment arriving after the switch to live keys is the
// likely case.
func unknownBooking(w http.ResponseWriter, c payments.Charge) {
	slog.Error("a payment names a booking that does not exist",
		"booking", c.BookingCode, "payment", c.StripeID, "event", c.EventID)
	writeJSON(w, http.StatusOK, map[string]string{"status": string(gateway.Ignored)})
}

// webhookFailed answers 500 so the delivery is retried, and says nothing.
func webhookFailed(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("failed to record a webhook; asking Stripe to retry",
		"err", err, "request_id", middleware.GetReqID(r.Context()))
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not record this event"})
}
