package gateway

import (
	"encoding/json"
	"errors"
	"fmt"

	stripe "github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"

	"bealhouse/internal/payments"
)

// SignatureHeader is where Stripe puts the signature it wants verified.
const SignatureHeader = "Stripe-Signature"

// ErrBadSignature means the delivery did not come from Stripe, or was altered
// on the way, or is old enough to be a replay.
//
// The webhook promotes a hold into a confirmed stay, so an unverified request
// reaching that code is somebody confirming their own booking for free. This is
// the only thing standing between the two.
var ErrBadSignature = errors.New("gateway: the webhook signature did not verify")

// ErrNotOurs is a verified payment event that this site did not open: one
// taken in the dashboard, by a Payment Link or by anything else on the same
// Stripe account. It carries no booking to apply it to, and asking Stripe to
// send it again would not give it one.
var ErrNotOurs = errors.New("gateway: the payment was not opened by this site")

// Action is what a delivery asks the server to do.
type Action string

const (
	// Charged is money that arrived: record it and let the state machine work
	// out what it means for the room.
	Charged Action = "charged"

	// Failed is a card that said no, or a debit that will not arrive.
	Failed Action = "failed"

	// RefundMade is money given back from the processor's own dashboard: write
	// it down, or the site goes on counting it as held.
	RefundMade Action = "refund_made"

	// RefundFailed is a refund the processor accepted and later could not
	// deliver, or that was undone in its dashboard: take it off what the ledger
	// counts as returned, and tell the inn.
	RefundFailed Action = "refund_failed"

	// Ignored is an event type this system does not act on. Answered 200 all
	// the same — the delivery was genuine and there is nothing to retry.
	Ignored Action = "ignored"
)

// Delivery is a verified webhook, in the vocabulary of internal/payments.
type Delivery struct {
	Action Action

	// Charge is filled for Charged and Failed. Its EventID is what makes the
	// event and the payment one fact, committed together inside RecordCharge's
	// own transaction.
	Charge payments.Charge

	// OutsideRefund is filled for RefundMade, RefundFailure for RefundFailed.
	OutsideRefund payments.OutsideRefund
	RefundFailure payments.RefundFailure
}

// ParseWebhook verifies a delivery and translates it.
//
// **The payload must be the raw request body, byte for byte.** The signature is
// computed over exactly what was sent, so anything that re-encodes the JSON
// first — decoding into a map and back, a middleware that pretty-prints —
// produces a body that will not verify. Read it before anything else touches it.
//
// Verification includes Stripe's timestamp tolerance, which is what stops a
// delivery captured off the wire being replayed a week later.
func ParseWebhook(payload []byte, signature, secret string) (Delivery, error) {
	if secret == "" {
		// Refusing is the only safe answer. An empty secret verifies nothing,
		// and a handler that accepted deliveries on that basis would confirm
		// stays for anyone who found the URL.
		return Delivery{}, fmt.Errorf("%w: no webhook secret is configured", ErrBadSignature)
	}

	// Verified and decoded in two steps, rather than with ConstructEvent, so
	// that "this did not come from Stripe" stays distinguishable from "this came
	// from Stripe and says something unexpected". ConstructEvent folds both into
	// one error, and the first is a 401 while the second is not — debugging a
	// webhook that reports an auth failure because of a dashboard setting is a
	// bad afternoon nobody should have to have.
	if err := webhook.ValidatePayload(payload, signature, secret); err != nil {
		return Delivery{}, fmt.Errorf("%w: %v", ErrBadSignature, err)
	}

	event, err := ReadEvent(payload)
	if err != nil {
		return Delivery{}, err
	}
	return event.Delivery()
}

// paymentReport translates a payment that arrived, a card that said no, or a
// payment stopped at Stripe before it was taken.
func paymentReport(event stripe.Event) (Delivery, error) {
	var intent stripe.PaymentIntent
	if err := json.Unmarshal(event.Data.Raw, &intent); err != nil {
		return Delivery{}, fmt.Errorf("gateway: reading the payment in event %s: %w", event.ID, err)
	}

	charge := payments.Charge{
		// From the intent's metadata, which the server set when it opened the
		// payment. Never from anything a browser said.
		BookingCode: intent.Metadata[metadataBookingCode],
		Kind:        intent.Metadata[metadataKind],

		StripeID:  intent.ID,
		EventID:   event.ID,
		EventType: string(event.Type),
	}
	if charge.BookingCode == "" {
		return Delivery{}, fmt.Errorf("%w: event %s names no booking", ErrNotOurs, event.ID)
	}
	if charge.Kind == "" {
		// Older intents, or one created by hand in the dashboard. A deposit is
		// the wrong guess often enough to be worth refusing over: the ledger's
		// kind is what an owner reconciles against.
		return Delivery{}, fmt.Errorf("%w: event %s does not say which part of the money it is", ErrNotOurs, event.ID)
	}

	// Stopped matters for a balance alone: a bank debit cancelled on its way is
	// money that is not coming, and nobody else will say so. A guest's own
	// checkout payment stopped there was only ever an open form.
	if string(event.Type) == eventPaymentCanceled && charge.Kind != payments.KindBalance {
		return Delivery{Action: Ignored}, nil
	}

	if string(event.Type) != eventPaymentSucceeded {
		// What was attempted, since nothing was received. The row exists so a
		// disputed charge can be argued from the whole history (decision #28).
		charge.AmountCents = intent.Amount
		return Delivery{Action: Failed, Charge: charge}, nil
	}

	// What actually arrived, not what was asked for. If those differ the ledger
	// records the smaller number and RecordCharge declines to confirm the stay.
	charge.AmountCents = intent.AmountReceived

	// The card, for the T-7 charge. Present only when the payment was opened
	// with SaveCard, which is exactly the bookings that have a balance to come.
	if intent.Customer != nil {
		charge.CustomerID = intent.Customer.ID
	}
	if intent.PaymentMethod != nil {
		charge.PaymentMethodID = intent.PaymentMethod.ID
	}

	return Delivery{Action: Charged, Charge: charge}, nil
}

// refundReport translates what happened to a refund.
//
// Two things matter to the ledger. One made by hand in the dashboard is money
// the site did not know had gone back: it carries none of this site's metadata,
// and is found by the payment it was taken from. And any refund that did not
// reach the guest, this site's or not: Stripe says failed when the bank turned
// it away (ADV-REFUND-2), and canceled when somebody undid it in the dashboard,
// which it allows for half an hour and reports as an update.
//
// The site's own refunds are ignored when they are created, because the job
// that asked for one writes it down.
func refundReport(event stripe.Event) (Delivery, error) {
	var refund stripe.Refund
	if err := json.Unmarshal(event.Data.Raw, &refund); err != nil {
		return Delivery{}, fmt.Errorf("gateway: reading the refund in event %s: %w", event.ID, err)
	}

	// The booking, for a refund this site asked for, which carries it. One made
	// by hand carries nothing, and the payment it came off says whose it is.
	code := refund.Metadata[metadataBookingCode]
	made := payments.OutsideRefund{
		RefundID: refund.ID, AmountCents: refund.Amount,
		EventID: event.ID, EventType: string(event.Type),
	}
	if refund.PaymentIntent != nil {
		made.IntentID = refund.PaymentIntent.ID
	}
	if code == "" && made.IntentID == "" {
		return Delivery{}, fmt.Errorf("%w: refund event %s names no booking and no payment", ErrNotOurs, event.ID)
	}

	canceled := refund.Status == stripe.RefundStatusCanceled
	switch {
	case string(event.Type) == eventRefundFailed || refund.Status == stripe.RefundStatusFailed || canceled:
		failure := payments.RefundFailure{
			BookingCode: code, RefundID: refund.ID, Canceled: canceled,
			EventID: event.ID, EventType: string(event.Type),
			Reason: string(refund.FailureReason),
		}
		if code == "" {
			failure.Outside = &made
		}
		return Delivery{Action: RefundFailed, RefundFailure: failure}, nil

	case string(event.Type) == eventRefundCreated && code == "":
		return Delivery{Action: RefundMade, OutsideRefund: made}, nil
	}
	return Delivery{Action: Ignored}, nil
}
