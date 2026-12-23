package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	stripe "github.com/stripe/stripe-go/v86"

	"bealhouse/internal/payments"
)

// standIn is the card processor in the money invariants
// (money_invariants_test.go): what it was asked to take and give back, what
// really happened, and what it has still to tell the inn about it.
//
// The chaos suite's pocket (stripe_pocket_test.go) is the faithful one: its
// events are Stripe's own fixtures, and a fixed list of scripts goes through
// it. This one is for hundreds of thousands of made-up sequences, so it is the
// opposite trade: only the events the inn acts on, but it can be copied whole
// at any moment, to try every next step from the same place, and any call can
// go wrong in each way a network call can.
type standIn struct {
	payments []tillPayment
	refunds  []tillRefund
	events   []tillEvent

	// answers is Stripe's idempotency: the first answer again for the same
	// request, for about a day.
	answers map[string]tillAnswer

	// saved is what the card on file does when it is charged at T-7.
	saved cardMood

	// calls is what the operation now running asked for; reset between
	// operations. trouble is what goes wrong with call number troubleAt.
	calls     []tillCall
	trouble   trouble
	troubleAt int

	// known are the bookings of this run. A charge for any other booking is
	// committed test data of somebody else's.
	known map[string]bool

	// before runs as a call goes out, whatever is about to go wrong with it.
	// during runs while it is in flight, after the processor has done the work
	// and before it answers. powerCut stops the server at that moment.
	before   func(tillCall, trouble)
	during   func(tillCall)
	powerCut func()
}

// cardMood is how a saved card answers an off-session charge.
type cardMood int

const (
	cardPays cardMood = iota
	cardRefuses
	cardSettlesLate // a bank debit: accepted now, paid or refused days later
)

// trouble is what happens to one call.
type trouble int

const (
	noTrouble       trouble = iota
	requestLost             // never arrived: an error, and nothing done
	answerLost              // done, and the answer lost on the way back
	diesAfterCall           // done, and the server dies before it can write it down
	eventFirst              // done, and its event is delivered before the answer
	cancelFirst             // the guest cancels while the charge is in flight
	othersCancel            // every other guest does
	bankFirst               // the refund fails at the bank before the answer is back
	handFirst               // the same money is given back by hand as the refund goes out
	handHeard               // and the inn hears of it before the answer
	undoneThenLost          // what was given back by hand is undone; then as answerLost
	diesAfterCommit         // written down, and the server dies before going on
)

type tillPayment struct {
	ID, Code, Kind string
	Cents          int64
	State          string // open, paid, refused, settling
	Customer, Card string
	Keep           bool // the card is kept for T-7
	OffSession     bool
	Returned       int64 // refunded from it and not failed
	Disputed       bool  // the guest's bank has it, and no refund is possible
}

type tillRefund struct {
	ID, Payment, Code string
	Request           string // empty for one made by hand in Stripe's dashboard
	Cents             int64
	State             string // sent, arrived, failed
	Undone            bool   // failed because somebody undid it in the dashboard
}

// tillEvent is one delivery: what it reports, and whether the inn has answered
// it with a 200 yet.
type tillEvent struct {
	ID, Type string
	Object   string // the payment or refund it is about
	Code     string
	Took     bool
	Missed   bool // answered with a 200 and not written down, so never sent again
	Age      int  // days since it was first sent
	body     []byte
}

type tillAnswer struct {
	params, id string
	err        error
}

// tillCall is one request the inn made, and what it heard back.
type tillCall struct {
	What    string // charge, refund
	From    string // the payment a refund is taken from
	Code    string
	ID      string
	Request string
	Cents   int64
	Heard   error
	Died    bool
}

var (
	errLine     = errors.New("till: connection reset by peer")
	errStranger = errors.New("till: a booking this run did not make")
)

func newTill() *standIn {
	return &standIn{answers: map[string]tillAnswer{}, known: map[string]bool{}}
}

// clone is the till as it stands, sharing nothing that changes.
func (s *standIn) clone() *standIn {
	return &standIn{
		payments: slices.Clone(s.payments), refunds: slices.Clone(s.refunds), events: slices.Clone(s.events),
		answers: maps.Clone(s.answers), known: maps.Clone(s.known), saved: s.saved,
	}
}

func (s *standIn) payment(id string) *tillPayment {
	for i := range s.payments {
		if s.payments[i].ID == id {
			return &s.payments[i]
		}
	}
	return nil
}

func (s *standIn) refund(id string) *tillRefund {
	for i := range s.refunds {
		if s.refunds[i].ID == id {
			return &s.refunds[i]
		}
	}
	return nil
}

// once is an idempotent request.
func (s *standIn) once(key, params string, do func() (string, error)) (string, error) {
	if a, ok := s.answers[key]; ok {
		if a.params != params {
			return "", fmt.Errorf("till: idempotency_error: %s with different parameters", key)
		}
		return a.id, a.err
	}
	id, err := do()
	s.answers[key] = tillAnswer{params: params, id: id, err: err}
	return id, err
}

// call wraps one request in whatever goes wrong with it.
func (s *standIn) call(c tillCall, do func() (string, error)) (string, error) {
	wrong := noTrouble
	if len(s.calls) == s.troubleAt {
		wrong = s.trouble
	}
	if s.before != nil {
		s.before(c, wrong)
	}
	if wrong == requestLost {
		c.Heard = errLine
		s.calls = append(s.calls, c)
		return "", errLine
	}
	id, err := do()
	c.ID, c.Heard = id, err
	if s.during != nil && (wrong == eventFirst || wrong == bankFirst) {
		s.during(c)
	}
	switch wrong {
	case answerLost, undoneThenLost:
		c.Heard, err = errLine, errLine
	case diesAfterCall:
		c.Died = true
		s.powerCut()
	}
	s.calls = append(s.calls, c)
	return id, err
}

// send queues one event for delivery.
func (s *standIn) send(eventType, code, objectID string, object map[string]any) {
	id := fmt.Sprintf("evt_%s_%d", code, len(s.events)+1)
	body, err := json.Marshal(map[string]any{
		"id": id, "object": "event", "type": eventType, "api_version": stripe.APIVersion,
		"created": time.Now().Unix(), "data": map[string]any{"object": object},
	})
	if err != nil {
		panic(err)
	}
	s.events = append(s.events, tillEvent{ID: id, Type: eventType, Object: objectID, Code: code, body: body})
}

func (s *standIn) report(eventType string, p *tillPayment) {
	received := int64(0)
	status := "requires_payment_method"
	if p.State == "paid" {
		received, status = p.Cents, "succeeded"
	}
	object := map[string]any{
		"id": p.ID, "object": "payment_intent", "currency": "usd",
		"amount": p.Cents, "amount_received": received, "status": status,
		"metadata": map[string]string{"booking_code": p.Code, "kind": p.Kind},
	}
	if p.Customer != "" {
		object["customer"] = p.Customer
	}
	if p.Card != "" {
		object["payment_method"] = p.Card
	}
	s.send(eventType, p.Code, p.ID, object)
}

const (
	evPaid     = "payment_intent.succeeded"
	evRefused  = "payment_intent.payment_failed"
	evReturned = "refund.failed"
	evStopped  = "payment_intent.canceled"
	evUndone   = "refund.updated" // sent for every change, and news only when it says canceled
	evByHand   = "refund.created" // sent for every refund, and news only for one made by hand
)

func (s *standIn) newPayment(code, kind string, cents int64) *tillPayment {
	n := 1
	for _, p := range s.payments {
		if p.Code == code {
			n++
		}
	}
	s.payments = append(s.payments, tillPayment{
		ID: fmt.Sprintf("pi_%s_%d", code, n), Code: code, Kind: kind, Cents: cents, State: "open",
	})
	return &s.payments[len(s.payments)-1]
}

// CreateIntent opens a payment, under the keys gateway.Stripe uses.
func (s *standIn) CreateIntent(_ context.Context, in payments.IntentRequest) (payments.Intent, error) {
	key := fmt.Sprintf("intent:%s:%d", in.BookingCode, in.AmountCents)
	if in.Kind == payments.KindBalance {
		key = fmt.Sprintf("intent:balance:%s:%d", in.BookingCode, in.AmountCents)
	}
	if in.MOTO {
		key = fmt.Sprintf("intent:moto:%s:%d", in.BookingCode, in.AmountCents)
	}
	id, err := s.once(key, fmt.Sprintf("%+v", in), func() (string, error) {
		p := s.newPayment(in.BookingCode, in.Kind, in.AmountCents)
		p.Keep = in.SaveCard
		if in.SaveCard {
			p.Customer = "cus_" + in.BookingCode
		}
		return p.ID, nil
	})
	if err != nil {
		return payments.Intent{}, err
	}
	return payments.Intent{ID: id, ClientSecret: id + "_secret_x"}, nil
}

// pay is somebody at a card form finishing a payment, or being refused.
func (s *standIn) pay(id string, goesThrough bool) {
	p := s.payment(id)
	if !goesThrough {
		p.State = "refused"
		s.report(evRefused, p)
		return
	}
	p.State, p.Card = "paid", "pm_"+p.ID
	s.report(evPaid, p)
}

// ChargeOffSession is the T-7 charge.
func (s *standIn) ChargeOffSession(_ context.Context, in payments.OffSessionRequest) (payments.Intent, error) {
	if !s.known[in.BookingCode] {
		return payments.Intent{}, errStranger
	}
	c := tillCall{What: "charge", Code: in.BookingCode, Cents: in.AmountCents}
	id, err := s.call(c, func() (string, error) {
		return s.once("balance:"+in.BookingCode, fmt.Sprintf("%+v", in), func() (string, error) {
			p := s.newPayment(in.BookingCode, payments.KindBalance, in.AmountCents)
			p.OffSession, p.Customer, p.Card = true, in.CustomerID, in.PaymentMethodID
			switch s.saved {
			case cardRefuses:
				p.State = "refused"
				s.report(evRefused, p)
				return p.ID, &payments.Declined{IntentID: p.ID, Reason: "insufficient funds"}
			case cardSettlesLate:
				p.State = "settling"
				return p.ID, fmt.Errorf("%w: %s", payments.ErrProcessing, p.ID)
			}
			p.State = "paid"
			s.report(evPaid, p)
			return p.ID, nil
		})
	})
	if err != nil {
		return payments.Intent{}, err
	}
	return payments.Intent{ID: id, CustomerID: in.CustomerID, PaymentMethodID: in.PaymentMethodID}, nil
}

// stop is somebody cancelling a payment in Stripe's dashboard before it is made:
// a form still open, or a debit still settling.
func (s *standIn) stop(p *tillPayment) {
	p.State = "stopped"
	s.report(evStopped, p)
}

// settleDebit is the bank answering a debit, days after it was accepted.
func (s *standIn) settleDebit(p *tillPayment, goesThrough bool) {
	if goesThrough {
		p.State = "paid"
		s.report(evPaid, p)
		return
	}
	p.State = "refused"
	s.report(evRefused, p)
}

// Refund sends money back, never more than the payment has left.
func (s *standIn) Refund(_ context.Context, in payments.RefundRequest) (string, error) {
	c := tillCall{What: "refund", From: in.IntentID, Code: in.BookingCode, Request: in.Request, Cents: in.AmountCents}
	return s.call(c, func() (string, error) {
		key := fmt.Sprintf("refund:%s:%s:%s:%d", in.BookingCode, in.Request, in.IntentID, in.AmountCents)
		return s.once(key, fmt.Sprintf("%+v", in), func() (string, error) {
			p := s.payment(in.IntentID)
			if p == nil || p.State != "paid" || p.Code != in.BookingCode {
				return "", fmt.Errorf("till: no payment %s to refund on %s", in.IntentID, in.BookingCode)
			}
			if p.Disputed {
				return "", fmt.Errorf("%w: till: %s is disputed", payments.ErrRefundRefused, p.ID)
			}
			if in.AmountCents <= 0 || p.Returned+in.AmountCents > p.Cents {
				return "", fmt.Errorf("%w: till: refund of %d is more than the %d left on %s",
					payments.ErrRefundRefused, in.AmountCents, p.Cents-p.Returned, p.ID)
			}
			p.Returned += in.AmountCents
			r := tillRefund{
				ID: fmt.Sprintf("re_%s_%d", in.BookingCode, len(s.refunds)+1), Payment: p.ID,
				Code: in.BookingCode, Request: in.Request, Cents: in.AmountCents, State: "sent",
			}
			s.refunds = append(s.refunds, r)
			return r.ID, nil
		})
	})
}

// giveByHand is somebody at the inn giving money back in Stripe's dashboard,
// which knows nothing of bookings.
func (s *standIn) giveByHand(p *tillPayment, cents int64) {
	p.Returned += cents
	r := tillRefund{ID: fmt.Sprintf("re_%s_%d", p.Code, len(s.refunds)+1), Payment: p.ID, Code: p.Code, Cents: cents, State: "sent"}
	s.refunds = append(s.refunds, r)
	s.send(evByHand, r.Code, r.ID, r.object("pending"))
}

// everByHand is all that has gone back on a booking that way.
func (s *standIn) everByHand(code string) (sum int64) {
	for _, r := range s.refunds {
		if r.Code == code && r.Request == "" {
			sum += r.Cents
		}
	}
	return sum
}

func (s *standIn) timesByHand(code string) (n int) {
	for _, r := range s.refunds {
		if r.Code == code && r.Request == "" {
			n++
		}
	}
	return n
}

// object is a refund as Stripe describes it: with its booking only when the
// site asked for it.
func (r tillRefund) object(status string) map[string]any {
	o := map[string]any{
		"id": r.ID, "object": "refund", "amount": r.Cents, "currency": "usd", "status": status,
		"payment_intent": r.Payment, "metadata": map[string]string{},
	}
	if r.Request != "" {
		o["metadata"] = map[string]string{"booking_code": r.Code}
	}
	return o
}

// bank is a refund reaching the guest's card, or coming back.
func (s *standIn) bank(r *tillRefund, arrives bool) {
	if arrives {
		r.State = "arrived"
		return
	}
	r.State = "failed"
	s.payment(r.Payment).Returned -= r.Cents
	s.send(evReturned, r.Code, r.ID, r.object("failed"))
}

// undo is somebody at the inn cancelling a refund in Stripe's dashboard, this
// site's or their own, while it is still on its way.
func (s *standIn) undo(r *tillRefund) {
	r.State, r.Undone = "failed", true
	s.payment(r.Payment).Returned -= r.Cents
	s.send(evUndone, r.Code, r.ID, r.object("canceled"))
}

// dayPasses lapses the idempotency keys and ages what is undelivered.
func (s *standIn) dayPasses() {
	clear(s.answers)
	for i := range s.events {
		if !s.events[i].Took {
			s.events[i].Age++
		}
	}
}

// dump is everything that decides what the till does next, for telling two
// states apart. Bookings and refund requests are named by what the caller calls
// them, since the real names are random.
func (s *standIn) dump(names map[string]string) string {
	var b strings.Builder
	for _, p := range s.payments {
		fmt.Fprintf(&b, "%+v\n", p)
	}
	for _, r := range s.refunds {
		fmt.Fprintf(&b, "%+v\n", r)
	}
	for _, e := range s.events {
		fmt.Fprintf(&b, "%s %s %v %v %d\n", e.Type, e.Object, e.Took, e.Missed, e.Age)
	}
	keys := make([]string, 0, len(s.answers))
	for k, a := range s.answers {
		keys = append(keys, k+"="+a.id)
	}
	slices.Sort(keys)
	b.WriteString(strings.Join(keys, "\n"))
	out := b.String()
	for from, to := range names {
		out = strings.ReplaceAll(out, from, to)
	}
	return out
}
