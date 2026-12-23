package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/payments"
)

// The event types this system acts on. Everything else is genuine traffic that
// happens not to concern the inn, and is answered 200 rather than retried.
const (
	eventPaymentSucceeded = "payment_intent.succeeded"
	eventPaymentFailed    = "payment_intent.payment_failed"
	eventPaymentCanceled  = "payment_intent.canceled"
	eventRefundCreated    = "refund.created"
	eventRefundUpdated    = "refund.updated"
	eventRefundFailed     = "refund.failed"
)

// EventTypes is every type above: what the webhook endpoint is subscribed to in
// the Stripe dashboard (deploy/README.md, held to this list by a test) and what
// EventSource asks for.
var EventTypes = []string{
	eventPaymentSucceeded,
	eventPaymentFailed,
	eventPaymentCanceled,
	eventRefundCreated,
	eventRefundUpdated,
	eventRefundFailed,
}

// Event is one thing Stripe says happened. It is genuine — its signature was
// verified, or it was read from Stripe directly — and not yet acted on.
type Event struct {
	ID, Type string

	raw stripe.Event
}

// EventSource is a processor that can be asked what it has reported, for the
// deliveries its webhook never got through (httpx.MissedEvents).
type EventSource interface {
	// Events are the ones of EventTypes since a moment, oldest first.
	Events(ctx context.Context, since time.Time) ([]Event, error)
}

// Processor is what New hands back: the payments the inn makes, and what the
// processor has to say about them.
type Processor interface {
	payments.Gateway
	EventSource
}

// Events asks Stripe for its own record of what it reported.
//
// The whole window every time, and not only what Stripe counts as undelivered
// (delivery_success=false): that field is about deliveries to an endpoint, and
// an account whose endpoint was never registered has none to count.
func (s *Stripe) Events(ctx context.Context, since time.Time) ([]Event, error) {
	params := &stripe.EventListParams{
		CreatedRange: &stripe.RangeQueryParams{GreaterThanOrEqual: since.Unix()},
		Types:        stripe.StringSlice(EventTypes),
	}
	params.Limit = stripe.Int64(100)

	var out []Event
	for ev, err := range s.client.V1Events.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, fmt.Errorf("gateway: listing Stripe's events: %w", err)
		}
		out = append(out, asEvent(*ev))
	}
	// Stripe lists the newest first, and a refund reported ahead of the payment
	// it came from would be one nothing here has heard of yet.
	slices.Reverse(out)
	return out, nil
}

// Events is empty: the fake delivers its one kind of event itself.
func (*Fake) Events(context.Context, time.Time) ([]Event, error) { return nil, nil }

// Events is empty: with no processor there is nobody to ask, and nothing was
// ever opened for it to report.
func (Disabled) Events(context.Context, time.Time) ([]Event, error) { return nil, nil }

func asEvent(ev stripe.Event) Event {
	return Event{ID: ev.ID, Type: string(ev.Type), raw: ev}
}

// ReadEvent decodes an event's JSON. It verifies nothing: ParseWebhook does
// that first, for a body that arrived from outside.
func ReadEvent(body []byte) (Event, error) {
	var event stripe.Event
	if err := json.Unmarshal(body, &event); err != nil {
		return Event{}, fmt.Errorf("gateway: reading an event: %w", err)
	}
	if event.Object != "event" {
		// A v2 "thin" event notification, or something else entirely. It
		// carries no object to act on, and guessing is worse than refusing.
		return Event{}, fmt.Errorf("gateway: %q is not a webhook event this system understands", event.Object)
	}
	return asEvent(event), nil
}

// Delivery translates an event into what it asks the server to do.
func (e Event) Delivery() (Delivery, error) {
	// A mismatch is logged and worked with rather than refused.
	//
	// ConstructEvent would reject it outright, which means an endpoint left on
	// a different API version in the dashboard fails every delivery until
	// somebody notices — a launch day where no payment is ever recorded.
	// Against that: this reads five fields off a PaymentIntent — the id, two
	// metadata keys, amount_received, and the customer and payment method ids —
	// and those have been stable across API versions for years. If that ever
	// stops being true, this is where to reconsider.
	if e.raw.APIVersion != "" && e.raw.APIVersion != stripe.APIVersion {
		slog.Warn("webhook event was sent on a different Stripe API version",
			"event_version", e.raw.APIVersion, "sdk_expects", stripe.APIVersion, "event", e.ID)
	}

	switch e.Type {
	case eventPaymentSucceeded, eventPaymentFailed, eventPaymentCanceled:
		return paymentReport(e.raw)
	case eventRefundCreated, eventRefundUpdated, eventRefundFailed:
		return refundReport(e.raw)
	default:
		return Delivery{Action: Ignored}, nil
	}
}
