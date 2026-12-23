package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
)

// pocket is a Stripe account small enough to hold in a test: the payments
// and refunds the server asked for, what a guest's card then did to them, and
// every event Stripe would have sent about it, in the shapes Stripe sends.
//
// It stands where gateway.Stripe stands — it is the payments.Gateway — so the
// state machine above it runs exactly as in production. What it adds over the
// repo's Fake is the other half of the conversation: the events. Every one is
// built from the fixture stripe-mock serves for that object (testdata/stripe),
// with only the fields a real payment sets overwritten, and goes through the
// real webhook handler with a real signature.
//
// It behaves the way Stripe does where that has bitten someone: an
// idempotency key answers with its first response for as long as it lives and
// refuses different parameters; a refund cannot take more than an intent has
// left; an off-session charge that needs the guest comes back as a card error
// naming the intent; and refunds that fail do so later, by event.
type pocket struct {
	t   *testing.T
	seq int

	intents map[string]*pIntent
	refunds map[string]*pRefund
	keys    map[string]keyed

	// outbox is what Stripe has sent and nobody has delivered yet, and record
	// is everything it ever sent, which it goes on listing (Events).
	outbox []pEvent
	record []pEvent

	// down is Stripe answering nothing.
	down bool

	// offSession is what the saved card does at T-7: "succeeded",
	// "authentication_required", "insufficient_funds" or "processing", which is
	// a saved bank debit: settleDebit is what the bank says days later.
	offSession string

	// loseAnswers makes every refund go through at Stripe and its answer get
	// lost on the way back.
	loseAnswers bool

	// refundsFail makes every refund that settles fail rather than arrive.
	refundsFail bool

	// beforeCharge runs inside the T-7 charge, after the job has decided to
	// charge and before Stripe answers: the window a guest's cancellation can
	// land in.
	beforeCharge func()

	// during, when set, is called with what Stripe has just sent while a
	// gateway call is still in flight — the webhook winning the race against
	// the caller that is about to record the same thing.
	during func()

	// codes are the bookings this run made. A charge for any other is
	// somebody else's committed test data, not this run's to touch.
	codes map[string]bool
}

type pIntent struct {
	ID, Code, Kind     string
	Amount, Received   int64
	Status             string
	Customer, PM       string
	Charge             string
	SaveCard, MOTO     bool
	LastError          map[string]any
	Created            int64
	RefundedFromIntent int64

	// Disputed is an open dispute on the charge. Stripe has already taken the
	// money back, and refuses any refund of it.
	Disputed bool
}

type pRefund struct {
	ID, Intent, Charge, Code string
	Amount                   int64
	Status, FailureReason    string
}

type keyed struct {
	params string
	result string
	err    error
}

// pEvent is one delivery Stripe would make: its id, type, and unsigned body.
type pEvent struct {
	ID, Type string
	Body     []byte
}

func newPocket(t *testing.T) *pocket {
	return &pocket{
		t:          t,
		intents:    map[string]*pIntent{},
		refunds:    map[string]*pRefund{},
		keys:       map[string]keyed{},
		offSession: "succeeded",
		codes:      map[string]bool{},
	}
}

var errNotThisRun = errors.New("pocket: a booking this run did not make")

func (p *pocket) id(prefix string) string {
	p.seq++
	return fmt.Sprintf("%s_chaos%05d", prefix, p.seq)
}

// fixture is one of stripe-mock's objects, decoded afresh so no two events
// share a map.
func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "stripe", name+".json"))
	if err != nil {
		t.Fatalf("reading the %s fixture: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding the %s fixture: %v", name, err)
	}
	return out
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (p *pocket) intentObject(in *pIntent) map[string]any {
	o := fixture(p.t, "payment_intent")
	o["id"] = in.ID
	o["amount"] = in.Amount
	o["amount_received"] = in.Received
	o["amount_capturable"] = 0
	o["currency"] = "usd"
	o["status"] = in.Status
	o["client_secret"] = in.ID + "_secret_chaos"
	o["created"] = in.Created
	o["livemode"] = false
	o["customer"] = nilIfEmpty(in.Customer)
	o["payment_method"] = nilIfEmpty(in.PM)
	o["latest_charge"] = nilIfEmpty(in.Charge)
	o["metadata"] = map[string]any{"booking_code": in.Code, "kind": in.Kind}
	o["payment_method_types"] = []any{"card"}
	o["next_action"] = nil
	o["last_payment_error"] = nil
	o["canceled_at"] = nil
	if in.SaveCard {
		o["setup_future_usage"] = "off_session"
	} else {
		o["setup_future_usage"] = nil
	}
	if in.Status == "requires_action" {
		o["next_action"] = map[string]any{"type": "use_stripe_sdk", "use_stripe_sdk": map[string]any{"type": "three_d_secure_redirect"}}
	}
	if in.LastError != nil {
		o["last_payment_error"] = in.LastError
	}
	return o
}

func (p *pocket) chargeObject(in *pIntent, status string) map[string]any {
	o := fixture(p.t, "charge")
	o["id"] = in.Charge
	o["amount"] = in.Amount
	o["amount_captured"] = in.Received
	o["amount_refunded"] = in.RefundedFromIntent
	o["refunded"] = in.Received > 0 && in.RefundedFromIntent >= in.Received
	o["captured"] = status == "succeeded"
	o["paid"] = status == "succeeded"
	o["status"] = status
	o["currency"] = "usd"
	o["customer"] = nilIfEmpty(in.Customer)
	o["payment_intent"] = in.ID
	o["payment_method"] = nilIfEmpty(in.PM)
	o["metadata"] = map[string]any{"booking_code": in.Code, "kind": in.Kind}
	o["livemode"] = false
	if in.LastError != nil {
		o["failure_code"] = in.LastError["code"]
		o["failure_message"] = in.LastError["message"]
	}
	return o
}

func (p *pocket) refundObject(r *pRefund) map[string]any {
	o := fixture(p.t, "refund")
	o["id"] = r.ID
	o["amount"] = r.Amount
	o["currency"] = "usd"
	o["charge"] = r.Charge
	o["payment_intent"] = r.Intent
	o["status"] = r.Status
	o["metadata"] = map[string]any{}
	if r.Code != "" {
		o["metadata"] = map[string]any{"booking_code": r.Code}
	}
	if r.Status == "failed" {
		o["failure_reason"] = r.FailureReason
		o["failure_balance_transaction"] = "txn_" + r.ID
	}
	return o
}

// emit queues an event in Stripe's envelope.
func (p *pocket) emit(eventType string, object map[string]any, previous map[string]any, idempotencyKey string) {
	ev := fixture(p.t, "event")
	id := p.id("evt")
	ev["id"] = id
	ev["type"] = eventType
	ev["api_version"] = stripe.APIVersion
	ev["created"] = time.Now().Unix()
	ev["livemode"] = false
	ev["pending_webhooks"] = 1
	ev["request"] = map[string]any{"id": p.id("req"), "idempotency_key": nilIfEmpty(idempotencyKey)}
	data := map[string]any{"object": object}
	if previous != nil {
		data["previous_attributes"] = previous
	}
	ev["data"] = data

	body, err := json.Marshal(ev)
	if err != nil {
		p.t.Fatalf("encoding %s: %v", eventType, err)
	}
	p.outbox = append(p.outbox, pEvent{ID: id, Type: eventType, Body: body})
	p.record = append(p.record, pEvent{ID: id, Type: eventType, Body: body})
}

// Events is GET /v1/events: every event of the types the server acts on,
// delivered or not.
func (p *pocket) Events(_ context.Context, _ time.Time) ([]gateway.Event, error) {
	if p.down {
		return nil, errors.New("pocket: Stripe is not answering")
	}
	var out []gateway.Event
	for _, ev := range p.record {
		if !slices.Contains(gateway.EventTypes, ev.Type) {
			continue
		}
		read, err := gateway.ReadEvent(ev.Body)
		if err != nil {
			return nil, err
		}
		out = append(out, read)
	}
	return out, nil
}

// take hands over everything Stripe has sent since the last call.
func (p *pocket) take() []pEvent {
	out := p.outbox
	p.outbox = nil
	return out
}

// remember answers an idempotent request the way Stripe does: the first
// response again for the same parameters, an error for different ones.
func (p *pocket) remember(key, params string, make func() (string, error)) (string, error) {
	if k, ok := p.keys[key]; ok {
		if k.params != params {
			return "", fmt.Errorf("pocket: idempotency_error: key %q reused with different parameters", key)
		}
		return k.result, k.err
	}
	result, err := make()
	p.keys[key] = keyed{params: params, result: result, err: err}
	return result, err
}

// CreateIntent is POST /v1/payment_intents for the browser or the console.
func (p *pocket) CreateIntent(_ context.Context, in payments.IntentRequest) (payments.Intent, error) {
	key := fmt.Sprintf("intent:%s:%d", in.BookingCode, in.AmountCents)
	if in.Kind == payments.KindBalance {
		key = fmt.Sprintf("intent:balance:%s:%d", in.BookingCode, in.AmountCents)
	}
	if in.MOTO {
		key = fmt.Sprintf("intent:moto:%s:%d", in.BookingCode, in.AmountCents)
	}
	params := fmt.Sprintf("%+v", in)

	id, err := p.remember(key, params, func() (string, error) {
		pi := &pIntent{
			ID: p.id("pi"), Code: in.BookingCode, Kind: in.Kind, Amount: in.AmountCents,
			Status: "requires_payment_method", SaveCard: in.SaveCard, MOTO: in.MOTO,
			Created: time.Now().Unix(),
		}
		if in.SaveCard {
			pi.Customer = p.id("cus")
		}
		p.intents[pi.ID] = pi
		p.emit("payment_intent.created", p.intentObject(pi), nil, key)
		return pi.ID, nil
	})
	if err != nil {
		return payments.Intent{}, err
	}
	pi := p.intents[id]
	return payments.Intent{ID: pi.ID, ClientSecret: pi.ID + "_secret_chaos", CustomerID: pi.Customer}, nil
}

// pay is the guest (or the owner, for a keyed-in card) completing a payment
// in the browser with one of Stripe's documented test cards.
//
//   - "4242" succeeds.
//   - "3155" asks for 3-D Secure, which the guest completes; then it succeeds.
//   - "3ds-fail" asks for 3-D Secure, which the guest fails.
//   - "0002" is declined.
func (p *pocket) pay(intentID, card string) {
	pi := p.intents[intentID]
	if pi == nil {
		p.t.Fatalf("pocket: no intent %s", intentID)
	}
	if pi.Status == "succeeded" {
		p.t.Fatalf("pocket: %s has already succeeded; Stripe refuses to confirm it again", intentID)
	}
	pm := p.id("pm")

	fail := func(code, decline, message string, withCharge bool) {
		pi.Status = "requires_payment_method"
		pi.PM = ""
		pi.LastError = map[string]any{
			"type": "card_error", "code": code, "decline_code": nilIfEmpty(decline), "message": message,
		}
		if withCharge {
			pi.Charge = p.id("ch")
			p.emit("charge.failed", p.chargeObject(pi, "failed"), nil, "")
		}
		p.emit("payment_intent.payment_failed", p.intentObject(pi), nil, "")
	}
	succeed := func() {
		pi.Status = "succeeded"
		pi.PM = pm
		pi.Received = pi.Amount
		pi.LastError = nil
		pi.Charge = p.id("ch")
		if pi.SaveCard {
			attached := map[string]any{"id": pm, "object": "payment_method", "type": "card", "customer": pi.Customer}
			p.emit("payment_method.attached", attached, nil, "")
		}
		p.emit("charge.succeeded", p.chargeObject(pi, "succeeded"), nil, "")
		p.emit("payment_intent.succeeded", p.intentObject(pi), map[string]any{"status": "requires_confirmation"}, "")
	}

	switch card {
	case "4242":
		succeed()
	case "3155":
		pi.Status = "requires_action"
		p.emit("payment_intent.requires_action", p.intentObject(pi), nil, "")
		succeed()
	case "3ds-fail":
		pi.Status = "requires_action"
		p.emit("payment_intent.requires_action", p.intentObject(pi), nil, "")
		fail("payment_intent_authentication_failure", "",
			"The provided PaymentMethod has failed authentication.", false)
	case "0002":
		fail("card_declined", "generic_decline", "Your card was declined.", true)
	default:
		p.t.Fatalf("pocket: no test card %q", card)
	}
}

// ChargeOffSession is the T-7 charge: create and confirm in one call, with the
// guest not there.
func (p *pocket) ChargeOffSession(_ context.Context, in payments.OffSessionRequest) (payments.Intent, error) {
	if !p.codes[in.BookingCode] {
		return payments.Intent{}, errNotThisRun
	}
	if p.beforeCharge != nil {
		before := p.beforeCharge
		p.beforeCharge = nil
		before()
	}

	key := "balance:" + in.BookingCode
	id, err := p.remember(key, fmt.Sprintf("%+v", in), func() (string, error) {
		pi := &pIntent{
			ID: p.id("pi"), Code: in.BookingCode, Kind: payments.KindBalance, Amount: in.AmountCents,
			Customer: in.CustomerID, PM: in.PaymentMethodID, Created: time.Now().Unix(),
		}
		p.intents[pi.ID] = pi
		pi.Status = "requires_confirmation"
		p.emit("payment_intent.created", p.intentObject(pi), nil, key)

		switch p.offSession {
		case "succeeded":
			pi.Status = "succeeded"
			pi.Received = pi.Amount
			pi.Charge = p.id("ch")
			p.emit("charge.succeeded", p.chargeObject(pi, "succeeded"), nil, key)
			p.emit("payment_intent.succeeded", p.intentObject(pi), map[string]any{"status": "requires_confirmation"}, key)
			return pi.ID, nil

		case "authentication_required":
			// No charge is attempted: the bank wants the guest, who is not there.
			pi.Status = "requires_payment_method"
			pi.LastError = map[string]any{
				"type": "card_error", "code": "authentication_required", "decline_code": "authentication_required",
				"message": "Your card was declined. This transaction requires authentication.",
			}
			p.emit("payment_intent.payment_failed", p.intentObject(pi), nil, key)
			return pi.ID, &payments.Declined{IntentID: pi.ID, Reason: "Your card was declined. This transaction requires authentication."}

		case "insufficient_funds":
			pi.Status = "requires_payment_method"
			pi.Charge = p.id("ch")
			pi.LastError = map[string]any{
				"type": "card_error", "code": "card_declined", "decline_code": "insufficient_funds",
				"message": "Your card has insufficient funds.",
			}
			p.emit("charge.failed", p.chargeObject(pi, "failed"), nil, key)
			p.emit("payment_intent.payment_failed", p.intentObject(pi), nil, key)
			return pi.ID, &payments.Declined{IntentID: pi.ID, Reason: "Your card has insufficient funds."}

		case "processing":
			pi.Status = "processing"
			pi.Charge = p.id("ch")
			p.emit("payment_intent.processing", p.intentObject(pi), nil, key)
			return pi.ID, fmt.Errorf("%w: %s", payments.ErrProcessing, pi.ID)
		}
		p.t.Fatalf("pocket: unknown off-session outcome %q", p.offSession)
		return "", nil
	})
	if p.during != nil {
		p.during()
	}
	if err != nil {
		return payments.Intent{}, err
	}
	pi := p.intents[id]
	return payments.Intent{ID: pi.ID, CustomerID: pi.Customer, PaymentMethodID: pi.PM}, nil
}

// Refund is POST /v1/refunds. A card refund starts pending and settles later
// (settle), as in live mode.
func (p *pocket) Refund(_ context.Context, in payments.RefundRequest) (string, error) {
	key := fmt.Sprintf("refund:%s:%s:%s:%d", in.BookingCode, in.Request, in.IntentID, in.AmountCents)
	id, err := p.remember(key, fmt.Sprintf("%+v", in), func() (string, error) {
		pi := p.intents[in.IntentID]
		if pi == nil || pi.Status != "succeeded" {
			return "", fmt.Errorf("pocket: invalid_request_error: no succeeded payment %s to refund", in.IntentID)
		}
		if pi.Disputed {
			return "", fmt.Errorf("%w: pocket: invalid_request_error: refund_disputed_payment: %s is disputed", payments.ErrRefundRefused, pi.ID)
		}
		if in.AmountCents <= 0 || pi.RefundedFromIntent+in.AmountCents > pi.Received {
			return "", fmt.Errorf("%w: pocket: invalid_request_error: refund of %d is greater than the %d left on %s",
				payments.ErrRefundRefused, in.AmountCents, pi.Received-pi.RefundedFromIntent, pi.ID)
		}
		r := &pRefund{
			ID: p.id("re"), Intent: pi.ID, Charge: pi.Charge, Code: in.BookingCode,
			Amount: in.AmountCents, Status: "pending",
		}
		p.refunds[r.ID] = r
		pi.RefundedFromIntent += r.Amount
		p.emit("refund.created", p.refundObject(r), nil, key)
		p.emit("charge.refunded", p.chargeObject(pi, "succeeded"), map[string]any{"amount_refunded": pi.RefundedFromIntent - r.Amount}, key)
		return r.ID, nil
	})
	if p.during != nil {
		p.during()
	}
	if p.loseAnswers && err == nil {
		return "", errors.New("pocket: the connection dropped before Stripe's answer")
	}
	return id, err
}

// settle is the bank answering every pending refund: it arrives, or it
// fails and the money comes back to the inn's balance.
func (p *pocket) settle() {
	ids := make([]string, 0, len(p.refunds))
	for id := range p.refunds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := p.refunds[id]
		if r.Status != "pending" {
			continue
		}
		if !p.refundsFail {
			r.Status = "succeeded"
			p.emit("refund.updated", p.refundObject(r), map[string]any{"status": "pending"}, "")
			continue
		}
		r.Status = "failed"
		r.FailureReason = "expired_or_canceled_card"
		pi := p.intents[r.Intent]
		pi.RefundedFromIntent -= r.Amount
		p.emit("refund.updated", p.refundObject(r), map[string]any{"status": "pending"}, "")
		p.emit("refund.failed", p.refundObject(r), nil, "")
		p.emit("charge.refund.updated", p.refundObject(r), map[string]any{"status": "pending"}, "")
	}
}

// bounce is the bank sending back one refund of this amount, days after Stripe
// accepted it.
func (p *pocket) bounce(amount int64) {
	for _, r := range p.refunds {
		if r.Amount == amount && r.Status == "pending" {
			r.Status = "failed"
			r.FailureReason = "expired_or_canceled_card"
			p.intents[r.Intent].RefundedFromIntent -= r.Amount
			p.emit("refund.failed", p.refundObject(r), nil, "")
			return
		}
	}
	p.t.Fatalf("pocket: no refund of %d to send back", amount)
}

// settleDebit is the bank's answer, days later, to every balance debit still
// processing: "succeeded", "failed" (returned unpaid), or "canceled" (stopped
// at Stripe before it was posted).
func (p *pocket) settleDebit(how string) {
	for _, pi := range p.intents {
		if pi.Status != "processing" {
			continue
		}
		switch how {
		case "succeeded":
			pi.Status = "succeeded"
			pi.Received = pi.Amount
			p.emit("charge.succeeded", p.chargeObject(pi, "succeeded"), nil, "")
			p.emit("payment_intent.succeeded", p.intentObject(pi), map[string]any{"status": "processing"}, "")
		case "failed":
			pi.Status = "requires_payment_method"
			pi.LastError = map[string]any{
				"type": "invalid_request_error", "code": "payment_intent_payment_attempt_failed",
				"message": "The customer's bank account could not be debited.",
			}
			p.emit("charge.failed", p.chargeObject(pi, "failed"), nil, "")
			p.emit("payment_intent.payment_failed", p.intentObject(pi), nil, "")
		case "canceled":
			pi.Status = "canceled"
			p.emit("payment_intent.canceled", p.intentObject(pi), nil, "")
		default:
			p.t.Fatalf("pocket: a debit cannot settle as %q", how)
		}
	}
}

// dashboardRefund is the owner giving money back from Stripe's own dashboard.
// It carries none of this site's metadata.
func (p *pocket) dashboardRefund(intentID string, amount int64) {
	pi := p.intents[intentID]
	r := &pRefund{ID: p.id("re"), Intent: pi.ID, Charge: pi.Charge, Amount: amount, Status: "pending"}
	p.refunds[r.ID] = r
	pi.RefundedFromIntent += amount
	p.emit("refund.created", p.refundObject(r), nil, "")
	p.emit("charge.refunded", p.chargeObject(pi, "succeeded"), map[string]any{"amount_refunded": pi.RefundedFromIntent - amount}, "")
}

// cancelRefunds is the owner undoing every refund still in flight from Stripe's
// dashboard, which allows it for a card refund for half an hour. The status
// becomes canceled and the money is the inn's again.
func (p *pocket) cancelRefunds() {
	for _, r := range p.refunds {
		if r.Status != "pending" {
			continue
		}
		r.Status = "canceled"
		p.intents[r.Intent].RefundedFromIntent -= r.Amount
		o := p.refundObject(r)
		o["failure_reason"] = "merchant_request"
		p.emit("refund.updated", o, map[string]any{"status": "pending"}, "")
	}
}

// succeededIntents are the payments Stripe took for a booking, oldest first.
func (p *pocket) succeededIntents(code string) []*pIntent {
	var out []*pIntent
	for _, pi := range p.intents {
		if pi.Code == code && pi.Status == "succeeded" {
			out = append(out, pi)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// held is what Stripe says it holds for one booking: the payments that
// succeeded, and the refunds by status.
type heldMoney struct {
	charges        map[string]int64 // intent → amount received
	refundsLive    map[string]int64 // refund → amount, pending or succeeded
	refundsFailed  map[string]int64
	refundedByFrom map[string]int64 // intent → amount refunded and not failed
}

func (p *pocket) held(code string) heldMoney {
	out := heldMoney{
		charges: map[string]int64{}, refundsLive: map[string]int64{},
		refundsFailed: map[string]int64{}, refundedByFrom: map[string]int64{},
	}
	for _, pi := range p.intents {
		if pi.Code == code && pi.Status == "succeeded" {
			out.charges[pi.ID] = pi.Received
		}
	}
	for _, r := range p.refunds {
		if p.intents[r.Intent].Code != code {
			continue
		}
		if r.Status == "failed" || r.Status == "canceled" {
			out.refundsFailed[r.ID] = r.Amount
			continue
		}
		out.refundsLive[r.ID] = r.Amount
		out.refundedByFrom[r.Intent] += r.Amount
	}
	return out
}
