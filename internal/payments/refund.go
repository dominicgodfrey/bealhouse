package payments

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/jobs"
)

// RefundJobKind returns money for a stay the inn could not honour.
const RefundJobKind = "payment.refund"

// refundPayload is what the job carries: the booking, how much of it, and which
// request this is.
//
// AmountCents is zero on decision #24's path, which returns everything still
// held and can therefore work out the figure from the ledger when the job runs —
// the version that stays right if a second payment landed in between.
//
// A guest's own cancellation cannot do that. What the inn keeps depends on which
// side of T-7 the guest cancelled (decision #9), and a job that recomputed that
// when it ran would give a different answer to a retry that happened to cross the
// boundary. So that amount is decided once, in the transaction that cancelled the
// stay, and carried.
//
// Request names this one refund. A booking can have several in flight — a
// goodwill refund from the console and then the guest's own cancellation, or a
// cancellation and then a balance that landed on the stay a moment too late —
// and each has to be sent, and each retried, as itself. It is written on every
// refund row the request produces, so a retry skips its own finished slices and
// nobody else's.
//
// From names a payment to take the money from before any other. It is set only
// for a payment that arrived on a stay already paid for (RecordCharge), whose
// excess goes back to the card that paid it twice rather than to whichever card
// paid first.
//
// Announce asks for the guest's refund_sent email once the request is sent
// (decision #34): set for a refund no other message names, which is the
// console's manual refund and a second payment sent back. A cancellation's
// refund is named in the cancellation's own letter and leaves it false, as
// does every job queued before the field existed.
//
// The job's row gains one more field, slices, the first time it runs: see
// planRefund, which writes it and reads it back.
type refundPayload struct {
	Code        string `json:"code"`
	AmountCents int64  `json:"amountCents,omitempty"`
	Request     string `json:"request,omitempty"`
	From        string `json:"from,omitempty"`
	Announce    bool   `json:"announce,omitempty"`
}

// legacyRequest stands in for a request id on a job queued before requests had
// one. At most one such job exists per booking — they were unique on the code —
// so one shared name is enough to tell its finished slices from a retry's.
const legacyRequest = "legacy"

// ErrNoRefundAmount refuses a refund of zero or less. A zero amount used to mean
// "everything still held" all the way down to the job, so a caller whose
// computed refund rounded to nothing would have returned the whole stay's
// money. Returning everything is now its own call, queueFullRefund, and an
// amount has to be an amount.
var ErrNoRefundAmount = errors.New("payments: a refund needs an amount above zero")

// QueueRefund schedules the money going back. The amount must be above zero
// (ErrNoRefundAmount); queueFullRefund is the one way to return everything.
//
// Called inside the transaction that decided it — the cancellation — so a stay
// that was cancelled without a refund queued behind it is not a state this
// system can reach. Every call is its own request and its own job: a second
// refund for a booking whose first is still queued, or still retrying, is a
// second refund, and is never folded into the first.
//
// The guest gets no email of its own for it: the caller's own message names
// the figure. QueueManualRefund is the one that tells them.
func QueueRefund(ctx context.Context, q *db.Queries, code string, amountCents int64) error {
	return queueRefund(ctx, q, code, amountCents, "", false)
}

// QueueManualRefund is the owner's refund from the console — a goodwill
// gesture, a no-show, a shortened stay — and the guest is emailed when it has
// been sent, since nothing else tells them (decision #34).
//
// A name, when given, is one the caller chose, for a request that may arrive
// twice: the owner's button pressed again after the answer to the first press
// was lost on the way back. RefundRequestKnown, asked under the booking's lock
// first, is what turns the second arrival into nothing. Empty makes one up, so
// every such call is its own refund.
//
// The name is kept apart from the ones newRefundRequest makes, so no caller's
// choice can ever land on a request this package named itself.
func QueueManualRefund(ctx context.Context, q *db.Queries, code string, amountCents int64, name string) error {
	if amountCents <= 0 {
		return ErrNoRefundAmount
	}
	if name == "" {
		return queueRefund(ctx, q, code, amountCents, "", true)
	}
	return queueRefundAs(ctx, q, code, amountCents, "", namedRequest(name), true)
}

// RefundRequestKnown reports whether a refund QueueNamedRefund was given this
// name for is already queued or already sent.
func RefundRequestKnown(ctx context.Context, q *db.Queries, code, name string) (bool, error) {
	known, err := q.RefundRequestKnown(ctx, db.RefundRequestKnownParams{
		JobKind: RefundJobKind,
		Code:    code,
		Request: namedRequest(name),
	})
	if err != nil {
		return false, fmt.Errorf("payments: looking for refund request %q on %s: %w", name, code, err)
	}
	return known, nil
}

func namedRequest(name string) string { return "named-" + name }

// queueRefund is QueueRefund taking the money from one payment first, and
// telling the guest once it is sent when announce is set.
func queueRefund(ctx context.Context, q *db.Queries, code string, amountCents int64, from string, announce bool) error {
	if amountCents <= 0 {
		return ErrNoRefundAmount
	}
	request, err := newRefundRequest()
	if err != nil {
		return err
	}
	return queueRefundAs(ctx, q, code, amountCents, from, request, announce)
}

// queueFullRefund schedules everything still held going back, worked out from
// the ledger when the job runs so a payment that lands in between is included.
// It is the penalty-free path of decision #24: the inn could not honour the
// stay. On the wire it is the zero amount the job has always read as "all".
func queueFullRefund(ctx context.Context, q *db.Queries, code string) error {
	request, err := newRefundRequest()
	if err != nil {
		return err
	}
	return queueRefundAs(ctx, q, code, 0, "", request, false)
}

// queueRefundAs queues one refund request under the name given.
func queueRefundAs(ctx context.Context, q *db.Queries, code string, amountCents int64, from, request string, announce bool) error {
	added, err := jobs.Enqueue(ctx, q, jobs.Job{
		Kind: RefundJobKind,
		Payload: refundPayload{
			Code: code, AmountCents: amountCents, Request: request, From: from, Announce: announce,
		},
		UniqueKey: RefundJobKind + ":" + code + ":" + request,
	})
	if err != nil {
		return fmt.Errorf("payments: queueing the refund for %s: %w", code, err)
	}
	// Unreachable with a fresh request id, and checked because the callers tell
	// a guest or an owner that this money is on its way. A refund that was not
	// queued must not be reported as one that was.
	if !added {
		return fmt.Errorf("payments: the refund for %s was not queued", code)
	}
	return nil
}

// newRefundRequest names one refund request.
func newRefundRequest() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("payments: naming a refund request: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// RefundJob sends back the money one refund request asked for.
//
// Decision #24: a guest whose room was resold while they were paying gets the
// whole amount back, penalty-free. They did not change their mind, so decision
// #9's forfeit does not apply.
func RefundJob(beginner Beginner, gw Gateway) func(context.Context, []byte) error {
	return func(ctx context.Context, payload []byte) error {
		var in refundPayload
		if err := decodePayload(payload, &in); err != nil {
			return err
		}
		request := in.Request
		if request == "" {
			request = legacyRequest
		}
		return refund(ctx, beginner, gw, in.Code, request, in.AmountCents, in.From, in.Announce)
	}
}

// Refund sends back what one request asked for. Zero means everything still
// held.
//
// Each payment is refunded against the intent that took it, so a stay that paid
// a deposit and then a balance produces two refunds rather than one that Stripe
// would reject. The money is taken from what each intent still has — net of
// every refund already recorded against it, by this request or any other — in
// ledger order, filling each before moving on.
//
// That division is made once, before anything is sent, and kept on the job
// (planRefund). A retry sends the slices of it that are not on the ledger yet. A
// job that failed after refunding at Stripe but before recording it asks for the
// same slice again, and the gateway keys each call on the booking, the request,
// the intent and the amount, so it gets the same refund object back instead of
// sending the money twice.
//
// It never asks for more than is left. A request bigger than what remains — two
// refunds queued against the same money before either ran — sends what is left
// and says so in the log, rather than failing at the processor and retrying
// forever while every later refund for the booking waits behind it.
func Refund(ctx context.Context, beginner Beginner, gw Gateway, code, request string, targetCents int64) error {
	return refund(ctx, beginner, gw, code, request, targetCents, "", false)
}

// refund is Refund taking the money from one payment first, when from names
// one, and telling the guest when announce is set.
//
// The guest's email is queued with the request's last slice, in the
// transaction that records it, so it says what the whole request sent and
// goes exactly once: a retry sends only the slices not yet recorded, so its
// last one is still the request's last, and one that finds every slice
// already recorded queues nothing, because the record that finished it did.
//
// One payment the processor will not refund — it is disputed, or given back
// already — does not hold up the others: each slice is sent and recorded on its
// own, and what failed is returned at the end for the runner to try again. The
// guest is told only once nothing is left unsent. What was refused because the
// money has gone back by hand is cut to what is left first (cutRefund).
func refund(ctx context.Context, beginner Beginner, gw Gateway, code, request string, targetCents int64, from string, announce bool) error {
	parts, short, err := planRefund(ctx, beginner, code, request, targetCents, from)
	if err != nil {
		return err
	}
	if short > 0 {
		slog.Warn("a refund asked for more than is left to refund; sending what is left",
			"booking", code, "request", request, "short_cents", short)
	}

	var failures []error
	refused := map[string]bool{}
	for i, part := range parts {
		refundID, err := gw.Refund(ctx, RefundRequest{
			BookingCode: code,
			Request:     request,
			IntentID:    part.StripeID,
			AmountCents: part.AmountCents,
		})
		if err != nil {
			failures = append(failures, fmt.Errorf("payments: refunding %s: %w", code, err))
			refused[part.StripeID] = errors.Is(err, ErrRefundRefused)
			continue
		}

		// RecordRefund writes the row and leaves the stay alone: a refund that
		// came with a cancellation already cancelled it, and one that did not
		// (the console's manual refund) must not. The row's unique index is what
		// makes running the whole job again cost nothing.
		if _, err := recordRefund(ctx, beginner, Charge{
			BookingCode:   code,
			StripeID:      refundID,
			Kind:          KindRefund,
			AmountCents:   part.AmountCents,
			RefundOf:      part.StripeID,
			RefundRequest: request,
		}, announce && i == len(parts)-1 && len(failures) == 0); err != nil {
			failures = append(failures, err)
			continue
		}
		slog.Info("refunded", "booking", code,
			"amount_cents", part.AmountCents, "refund", refundID)
	}
	if len(failures) > 0 {
		cut, err := cutRefund(ctx, beginner, code, request, refused, announce)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if cut {
			return refund(ctx, beginner, gw, code, request, targetCents, from, announce)
		}
	}
	return errors.Join(failures...)
}

// collected is one payment, or one slice of one that has to go back. The JSON is
// how a slice is kept on its job.
type collected struct {
	StripeID    string `json:"of"`
	AmountCents int64  `json:"cents"`
}

// refunded is one refund already recorded.
type refunded struct {
	AmountCents int64

	// From is the intent it was taken from, and Request the request it belongs
	// to. Both empty on a refund recorded before migration 00028.
	From    string
	Request string
}

// ledger is what has been taken against a booking and what has already gone
// back, in the order the payments were made.
type ledger struct {
	charges []collected
	refunds []refunded

	// answered is every slice the processor has given an answer about, sent or
	// come back since. One that came back is not sent again by its request: the
	// inn has been told, and it counts as refundable once more.
	answered map[sliceKey]bool
}

// sliceKey is one request's slice of one payment. A request never has two.
type sliceKey struct{ request, of string }

// unsent is what is left of a request's slices.
func (l ledger) unsent(request string, slices []collected) []collected {
	var out []collected
	for _, s := range slices {
		if !l.answered[sliceKey{request, s.StripeID}] {
			out = append(out, s)
		}
	}
	return out
}

// left is what each payment still has to give back, in ledger order.
//
// A refund that names its intent comes off that intent. One recorded before
// refunds named their intent comes off the payments in ledger order, which is
// the order it was allocated in when it was sent.
func (l ledger) left() []collected {
	out := make([]collected, len(l.charges))
	copy(out, l.charges)

	for _, r := range l.refunds {
		if r.From == "" {
			continue
		}
		for i := range out {
			if out[i].StripeID == r.From {
				out[i].AmountCents -= r.AmountCents
				break
			}
		}
	}
	for _, r := range l.refunds {
		if r.From != "" {
			continue
		}
		owed := r.AmountCents
		for i := range out {
			if owed <= 0 {
				break
			}
			take := min(owed, out[i].AmountCents)
			if take > 0 {
				out[i].AmountCents -= take
				owed -= take
			}
		}
	}
	return out
}

// allocate divides what one request still has to send over the payments that
// can fund it, and reports how much of it there was no money left for.
//
// Payments are filled in ledger order rather than proportionally: a $600 refund
// of a $500 deposit and a $700 balance is $500 against the first intent and $100
// against the second, not $250 and $350. Whole intents refunded whole are easier
// to reconcile against a statement.
//
// A target of zero means everything still held, which is decision #24's
// penalty-free path: whatever the other requests have already sent stays sent,
// and this one returns the rest.
//
// from, when set, is filled first: a payment that arrived twice goes back to
// the card that paid it.
func (l ledger) allocate(request string, targetCents int64, from string) ([]collected, int64) {
	left := l.left()
	for i, c := range left {
		if from != "" && c.StripeID == from {
			left = append(append([]collected{c}, left[:i]...), left[i+1:]...)
			break
		}
	}

	var available int64
	for _, c := range left {
		if c.AmountCents > 0 {
			available += c.AmountCents
		}
	}

	want := available
	if targetCents > 0 {
		want = targetCents
		for _, r := range l.refunds {
			if r.Request == request {
				want -= r.AmountCents
			}
		}
	}
	if want <= 0 {
		return nil, 0
	}

	var short int64
	if want > available {
		short = want - available
		want = available
	}

	var parts []collected
	for _, c := range left {
		if want <= 0 {
			break
		}
		if c.AmountCents <= 0 {
			continue
		}
		part := min(c.AmountCents, want)
		want -= part
		parts = append(parts, collected{StripeID: c.StripeID, AmountCents: part})
	}
	return parts, short
}

// planRefund is what one request has still to send, and from which payments. The
// first time it is asked it decides that, and writes it on the request's own job
// before anything is sent; after that it only strikes off what has been done.
//
// Divided afresh on every try instead, the answer moves when the ledger does. An
// earlier refund coming back between two tries puts money back on a payment that
// had none left, and the slice whose answer was lost on the first try is asked
// for off that payment on the second: to the processor a different refund, so
// the guest is sent it twice, or a sum the payment cannot cover, refused for
// ever. For the same reason what other requests have planned and not yet sent
// counts as gone.
//
// Under the booking's row lock, which every decision about its money takes. A
// request with no job behind it has nowhere to keep the plan and is divided each
// time it is asked for; nothing in the application makes one.
func planRefund(ctx context.Context, beginner Beginner, code, request string, targetCents int64, from string) (parts []collected, short int64, err error) {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payments: planning the refund for %s: %w", code, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)

	found, err := lockedBooking(ctx, q, code)
	if err != nil {
		return nil, 0, err
	}
	l, err := readLedger(ctx, q, found.ID)
	if err != nil {
		return nil, 0, err
	}

	plans, err := refundPlans(ctx, q, found.Code)
	if err != nil {
		return nil, 0, err
	}
	for _, p := range plans {
		unsent := l.unsent(p.request, p.slices)
		if p.request == request {
			return unsent, 0, nil
		}
		for _, s := range unsent {
			l.refunds = append(l.refunds, refunded{AmountCents: s.AmountCents, From: s.StripeID, Request: p.request})
		}
	}

	parts, short = l.allocate(request, targetCents, from)
	if err := keepPlan(ctx, q, found.Code, request, parts); err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("payments: planning the refund for %s: %w", code, err)
	}
	return parts, short, nil
}

// cutRefund makes the slices the processor refused, named by their payments, no
// bigger than what the ledger says those payments have left, and reports whether
// that changed any.
//
// The plan is made once, but money can be given back by hand in the processor's
// dashboard, which the site hears of only afterwards. A slice planned over that
// money would be refused for ever, and none of it sent. It cannot have gone
// through already, or the two would not both have fitted on the payment. So what
// is left is sent in its place, and with what went back by hand that is the
// figure the guest was told.
//
// Only what was refused, and never what merely got no answer. That slice may have
// gone through, whatever the ledger says fits: it can be behind the processor
// both ways, a refund by hand heard of and its undoing not yet. A smaller one in
// its place would be sent beside it, where the same one again is answered with
// its own refund, and written down.
func cutRefund(ctx context.Context, beginner Beginner, code, request string, refused map[string]bool, announce bool) (cut bool, err error) {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("payments: cutting the refund for %s: %w", code, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)

	found, err := lockedBooking(ctx, q, code)
	if err != nil {
		return false, err
	}
	l, err := readLedger(ctx, q, found.ID)
	if err != nil {
		return false, err
	}
	plans, err := refundPlans(ctx, q, found.Code)
	if err != nil {
		return false, err
	}

	has := map[string]int64{}
	for _, c := range l.left() {
		has[c.StripeID] = max(c.AmountCents, 0)
	}
	var parts []collected
	for _, p := range plans {
		if p.request != request {
			continue
		}
		for _, s := range l.unsent(request, p.slices) {
			fits := s.AmountCents
			if refused[s.StripeID] {
				fits = min(fits, has[s.StripeID])
			}
			cut = cut || fits < s.AmountCents
			if fits > 0 {
				parts = append(parts, collected{StripeID: s.StripeID, AmountCents: fits})
			}
		}
	}
	if !cut {
		return false, nil
	}
	if err := keepPlan(ctx, q, found.Code, request, parts); err != nil {
		return false, err
	}
	// Nothing left to send after all, so what has gone was the whole of it, and
	// no last slice will be recorded to tell the guest so.
	if len(parts) == 0 && announce {
		if err := refundSentMail(ctx, q, found, request); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("payments: cutting the refund for %s: %w", code, err)
	}
	slog.Warn("part of a refund had already been given back by hand; sending what is left",
		"booking", code, "request", request)
	return true, nil
}

// refundPlan is how one request under way was divided.
type refundPlan struct {
	request string
	slices  []collected
}

// refundPlans is every refund of a booking that has been divided and not
// finished, oldest first.
func refundPlans(ctx context.Context, q *db.Queries, code string) ([]refundPlan, error) {
	rows, err := q.ListRefundPlans(ctx, db.ListRefundPlansParams{
		JobKind: RefundJobKind, Code: code, Unnamed: legacyRequest,
	})
	if err != nil {
		return nil, fmt.Errorf("payments: reading the refunds under way for %s: %w", code, err)
	}
	out := make([]refundPlan, len(rows))
	for i, r := range rows {
		out[i].request = r.Request
		if err := json.Unmarshal(r.Slices, &out[i].slices); err != nil {
			return nil, fmt.Errorf("payments: reading how refund %s of %s was divided: %w", r.Request, code, err)
		}
	}
	return out, nil
}

// keepPlan writes how a request is divided on its own job.
func keepPlan(ctx context.Context, q *db.Queries, code, request string, parts []collected) error {
	// An empty list and not null: nothing left to send is a plan too.
	kept, err := json.Marshal(append([]collected{}, parts...))
	if err != nil {
		return fmt.Errorf("payments: planning the refund for %s: %w", code, err)
	}
	if err := q.PlanRefund(ctx, db.PlanRefundParams{
		Slices: kept, JobKind: RefundJobKind, Code: code, Unnamed: legacyRequest, Request: request,
	}); err != nil {
		return fmt.Errorf("payments: planning the refund for %s: %w", code, err)
	}
	return nil
}

// readLedger reads the ledger for a booking.
//
// Read from payments rather than from amount_paid_cents, because a refund has to
// name the payment it reverses. The gross on the booking is a total; the
// processor needs the individual transactions.
func readLedger(ctx context.Context, q *db.Queries, bookingID int64) (ledger, error) {
	rows, err := q.ListPaymentsForBooking(ctx, bookingID)
	if err != nil {
		return ledger{}, fmt.Errorf("payments: listing payments: %w", err)
	}

	out := ledger{answered: map[sliceKey]bool{}}
	for _, r := range rows {
		if r.Kind == KindRefund {
			out.answered[sliceKey{r.RefundRequest, r.RefundOf}] = true
		}
		if r.Status != statusSucceeded {
			continue
		}
		if r.Kind == KindRefund {
			out.refunds = append(out.refunds, refunded{
				AmountCents: r.AmountCents,
				From:        r.RefundOf,
				Request:     r.RefundRequest,
			})
			continue
		}
		out.charges = append(out.charges, collected{StripeID: r.StripeID, AmountCents: r.AmountCents})
	}
	return out, nil
}

// cancellationMail tells a guest their stay is off and what is coming back.
//
// Queued inside the transaction that cancelled the booking — refundDue for a
// stay the inn could not honour, Cancel for a guest who changed their mind —
// rather than inside the refund job, which runs once per intent and would send
// one message per slice of the money.
//
// why says which of those letters it is. The guest who asked to cancel, the
// one whose room went to somebody else while they paid, and the one whose
// balance landed after they had already cancelled are each owed a different
// first sentence, and the template cannot tell them apart from the figures.
func cancellationMail(ctx context.Context, q *db.Queries, b db.GetBookingForPaymentRow, refunded int64, why cancelledBecause) error {
	return email.Queue(ctx, q, email.Envelope{
		To:       b.GuestEmail,
		Template: email.CancellationRefund,
		Data: email.CancellationRefundData{
			Code:      b.Code,
			GuestName: b.GuestName,
			Refunded:  email.Money(refunded),
			Checkin:   email.Day(b.Checkin.Time),
			Checkout:  email.Day(b.Checkout.Time),

			RoomLost:            why == roomLost,
			PaidAfterCancelling: why == paidAfterCancelling,
		},
	})
}

// refundSentMail tells a guest one refund request has gone back to their
// card, naming everything the request sent, in the transaction that recorded
// its last slice (decision #34).
//
// The envelope lists the request's refunds, so a refund that comes back
// undelivered before the message leaves drops it: the inn is told about that
// one, and the guest is not told money is coming that is not.
func refundSentMail(ctx context.Context, q *db.Queries, b db.GetBookingForPaymentRow, request string) error {
	rows, err := q.ListPaymentsForBooking(ctx, b.ID)
	if err != nil {
		return fmt.Errorf("payments: listing payments for %s: %w", b.Code, err)
	}
	var sent int64
	var ids []string
	for _, r := range rows {
		if r.Kind != KindRefund || r.Status != statusSucceeded || r.RefundRequest != request {
			continue
		}
		sent += r.AmountCents
		ids = append(ids, r.StripeID)
	}
	if sent <= 0 {
		return nil
	}

	return email.Queue(ctx, q, email.Envelope{
		To:       b.GuestEmail,
		Template: email.RefundSent,
		Refunds:  ids,
		Data: email.RefundSentData{
			Code:      b.Code,
			GuestName: b.GuestName,
			Refunded:  email.Money(sent),
			Checkin:   email.Day(b.Checkin.Time),
			Checkout:  email.Day(b.Checkout.Time),
		},
	})
}

// cancelledBecause is which cancellation message a guest gets.
type cancelledBecause int

const (
	// askedFor is a cancellation somebody chose: the guest from their link, or
	// the owner from the console on the guest's behalf.
	askedFor cancelledBecause = iota

	// roomLost is decision #24: the money arrived and the room had gone.
	roomLost

	// paidAfterCancelling is money landing on a stay already cancelled.
	paidAfterCancelling
)
