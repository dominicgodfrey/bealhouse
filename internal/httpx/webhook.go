package httpx

import (
	"context"
	"errors"
	"fmt"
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
			//
			// Our own log does say, and at a level somebody hears about when it
			// carried a signature: that is what every genuine delivery looks
			// like when the endpoint's signing secret is not the one configured
			// here, after a move to a new domain most of all. No signature at
			// all is a stranger trying the address.
			level := slog.LevelWarn
			if r.Header.Get(gateway.SignatureHeader) != "" {
				level = slog.LevelError
			}
			slog.Log(r.Context(), level, "rejected an unverified webhook delivery",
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

		err = record(r.Context(), beginner, delivery, letters)
		if errors.Is(err, payments.ErrBookingNotFound) {
			logUnknownBooking(err)
		}
		if errors.Is(err, payments.ErrBookingNotFound) || errors.Is(err, payments.ErrPaymentNotOurs) {
			// 200: a redelivery would only find the same nothing.
			writeJSON(w, http.StatusOK, map[string]string{"status": string(gateway.Ignored)})
			return
		}
		if err != nil {
			// 500 on purpose. Stripe redelivers on any non-2xx, and a payment
			// this server failed to record is exactly what the redelivery is
			// for — recording is idempotent, so the retry costs nothing and
			// losing it costs a guest their room. A refund that failed before
			// the job wrote it down is the same: the redelivery finds it.
			slog.Error("failed to record a webhook; asking Stripe to retry",
				"err", err, "request_id", middleware.GetReqID(r.Context()))
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not record this event"})
			return
		}

		// 200 for everything that got this far, including a redelivery of work
		// already done. Asking Stripe to try again would only produce this same
		// answer, more slowly.
		writeJSON(w, http.StatusOK, map[string]string{"status": string(delivery.Action)})
	}
}

// record hands one translated event to the state machine. It is the one way an
// event is acted on, whether the webhook brought it or MissedEvents went and
// asked for it.
//
// An event naming a booking this database does not have comes back as
// ErrBookingNotFound, for the caller to log (logUnknownBooking).
func record(ctx context.Context, beginner payments.Beginner, d gateway.Delivery, letters letterhead) error {
	switch d.Action {
	case gateway.Charged:
		// Attached here rather than read inside payments: the confirmation and
		// the owner's copy are queued in the transaction that records the
		// money, and where the inn's own address comes from — and what a signed
		// link looks like — is this layer's business.
		letters.attach(&d.Charge)

		result, err := payments.RecordCharge(ctx, beginner, d.Charge)
		if err != nil {
			return unknownBooking(err, d.Charge.BookingCode, d.Charge.StripeID, d.Charge.EventID)
		}
		slog.Info("recorded a payment",
			"booking", result.Code, "outcome", result.Outcome, "event", d.Charge.EventID)

	case gateway.Failed:
		d.Charge.OwnerEmail = letters.ownerEmail
		if _, err := payments.RecordFailure(ctx, beginner, d.Charge); err != nil {
			return unknownBooking(err, d.Charge.BookingCode, d.Charge.StripeID, d.Charge.EventID)
		}
		slog.Info("recorded a declined payment", "booking", d.Charge.BookingCode)

	case gateway.RefundMade:
		result, err := payments.RecordOutsideRefund(ctx, beginner, d.OutsideRefund)
		if err != nil {
			return err
		}
		slog.Info("recorded a refund made in the Stripe dashboard", "booking", result.Code,
			"outcome", result.Outcome, "refund", d.OutsideRefund.RefundID, "amount_cents", d.OutsideRefund.AmountCents)

	case gateway.RefundFailed:
		d.RefundFailure.OwnerEmail = letters.ownerEmail
		if _, err := payments.RecordRefundFailure(ctx, beginner, d.RefundFailure); err != nil {
			return unknownBooking(err, d.RefundFailure.BookingCode, d.RefundFailure.RefundID, d.RefundFailure.EventID)
		}
	}
	return nil
}

// unknownBooking adds which booking and which event to an ErrBookingNotFound,
// and passes any other error on.
func unknownBooking(err error, code, object, event string) error {
	if errors.Is(err, payments.ErrBookingNotFound) {
		return fmt.Errorf("%w: %s (%s, %s)", err, code, object, event)
	}
	return err
}

// logUnknownBooking tells a person: money taken against a booking that is not
// here needs one. A sandbox booking's payment arriving after the switch to live
// keys is one way to get here, a booking lost to a restored backup another.
func logUnknownBooking(err error) {
	slog.Error("a Stripe event names a booking that does not exist", "err", err)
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
