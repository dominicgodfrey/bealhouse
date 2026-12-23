package email

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/jobs"
	"bealhouse/internal/stay"
)

// JobKind is the durable job that renders and sends one message.
const JobKind = "email.send"

// Sender delivers a rendered message. Resend implements this; so does LogSender.
//
// An interface rather than a concrete client because the thing that must be
// testable is the queue-and-retry behaviour around sending, not the HTTP call
// itself — and because a provider outage should be a swapped implementation,
// not a rewrite.
type Sender interface {
	Send(ctx context.Context, to string, msg Message) error
}

// LogSender writes messages to the log instead of sending them.
//
// The default in dev until Resend is configured. Deliberately loud rather than
// a silent no-op: an inn that thinks it is emailing guests and is not would find
// out from a guest, and the log line is what makes that visible in dev. Never
// used outside dev; see HeldSender.
type LogSender struct{}

func (LogSender) Send(_ context.Context, to string, msg Message) error {
	slog.Info("email NOT sent (no provider configured)",
		"to", to, "subject", msg.Subject)
	return nil
}

// ErrNoProvider is what HeldSender answers every send with.
var ErrNoProvider = errors.New("email: no provider configured; " +
	"the message stays queued until RESEND_API_KEY and EMAIL_FROM are set")

// HeldSender refuses every send, so the message stays in the queue.
//
// What a production deploy runs with no provider configured, in place of
// LogSender. LogSender reports success, and success deletes the job: on a laptop
// that is the point, but on the live box it would throw away every
// confirmation for as long as the key was missing, and putting the key back
// would resend none of them. Failing instead keeps each one queued with its
// reason in last_error, logged at Error level on every retry, and the backlog
// goes out on its own once the key is set and the server restarted.
type HeldSender struct{}

func (HeldSender) Send(context.Context, string, Message) error { return ErrNoProvider }

// Envelope is what an email.send job carries.
//
// The template name and its data rather than rendered HTML: a message that sits
// in the queue through a deploy should go out in the shape the current
// templates describe, not the one they had when it was queued.
type Envelope struct {
	To       string `json:"to"`
	Template string `json:"template"`
	Data     any    `json:"data,omitempty"`

	// ID names this one message for its whole life in the queue, retries
	// included, and is what the provider's idempotency key is built from. Set
	// by Queue; a message queued before it existed has none and is sent
	// without a key, as everything was before.
	ID string `json:"id,omitempty"`

	// NotAfter is when the message stops being true, for one that is about a
	// particular day: "leaving us today" is false the day after. A message
	// still in the queue by then is dropped rather than sent. Nil never
	// expires.
	//
	// Normally a message goes out within a minute and this never matters. It
	// is for the backlog: a provider down for an afternoon, or a deploy with no
	// key (HeldSender), keeps every message until it can send, and then sends
	// all of them at once.
	NotAfter *time.Time `json:"not_after,omitempty"`

	// Stay, when set, is the booking code of a stay this message assumes is
	// still going ahead — a confirmation, a request to pay, a refused balance
	// to settle. If that stay has been cancelled by the time the message would
	// go, it is dropped: "your room is still yours" or "pay this now",
	// arriving after "your booking has been cancelled", is the system
	// contradicting itself to a guest. Same backlog as NotAfter.
	Stay string `json:"stay,omitempty"`

	// Refunds, when set, are the processor's refunds a message says have gone
	// back to the guest's card. If any of them has failed by the time the
	// message would go, it is dropped: the inn deals with a refund that did
	// not arrive itself, and the guest is not told money is coming that is
	// not (decision #34).
	Refunds []string `json:"refunds,omitempty"`
}

// StayStatus is how the sender learns whether a stay a message is about is
// still going ahead. *db.Queries satisfies it. Optional: a Renderer whose store
// does not, which is every test with a fake store, sends regardless.
type StayStatus interface {
	GetBookingForPayment(ctx context.Context, code string) (db.GetBookingForPaymentRow, error)
}

// stayOff reports whether the stay a message assumes is still on has since
// been cancelled, or expired unpaid.
//
// The statuses are written out rather than imported from internal/booking,
// which imports this package to send its own messages.
func (r *Renderer) stayOff(ctx context.Context, code string) (bool, error) {
	lookup, ok := r.store.(StayStatus)
	if !ok || code == "" {
		return false, nil
	}
	b, err := lookup.GetBookingForPayment(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		// Nothing to contradict. The message is sent, which is what it would
		// have been had this check not existed.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("email: checking booking %s is still on: %w", code, err)
	}
	return !stay.IsLive(b.Status), nil
}

// owed names, for each message that says what a stay still owes, the field that
// says it, and whether the message is about nothing else.
//
// By template rather than on the envelope, so that a new caller cannot forget
// it and a message queued by an older version is held to it too.
var owed = map[string]struct {
	field string
	only  bool
}{
	BookingConfirmation: {"BalanceDue", false},
	CheckoutReminder:    {"Outstanding", false},
	BalanceFailed:       {"Outstanding", true},
	OwnerBalanceFailed:  {"Outstanding", true},
	PaymentRequest:      {"Amount", true},
}

// refreshOwed puts what the stay owes now in place of what it owed when the
// message was queued, and reports whether that leaves nothing to say: a request
// for money that has since been paid is dropped, and a letter that is also about
// something else goes without the figure, which is how it says a stay is paid.
//
// Only ever a figure the message already carries. One queued with none says the
// stay is paid, and nothing makes a paid stay owe again.
func (r *Renderer) refreshOwed(ctx context.Context, env Envelope) (paid bool, err error) {
	lookup, ok := r.store.(StayStatus)
	says, about := owed[env.Template]
	data, isMap := env.Data.(map[string]any)
	if !ok || !about || !isMap {
		return false, nil
	}
	// The code from the data, not env.Stay: the departure note names no Stay,
	// since it is still true of a stay cancelled partway.
	code, _ := data["Code"].(string)
	if figure, _ := data[says.field].(string); code == "" || figure == "" {
		return false, nil
	}
	b, err := lookup.GetBookingForPayment(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("email: reading what %s owes: %w", code, err)
	}
	left := stay.Owed(b.Status, b.TotalCents, b.AmountPaidCents)
	if left == 0 {
		data[says.field] = ""
		return says.only, nil
	}
	data[says.field] = Money(left)
	return false, nil
}

// RefundStatus is how the sender learns whether a refund a message announces
// has since failed. *db.Queries satisfies it. Optional, like StayStatus.
type RefundStatus interface {
	AnyRefundFailed(ctx context.Context, stripeIDs []string) (bool, error)
}

// refundFailed reports whether any of the refunds a message announces has
// come back undelivered since it was queued.
func (r *Renderer) refundFailed(ctx context.Context, ids []string) (bool, error) {
	lookup, ok := r.store.(RefundStatus)
	if !ok || len(ids) == 0 {
		return false, nil
	}
	failed, err := lookup.AnyRefundFailed(ctx, ids)
	if err != nil {
		return false, fmt.Errorf("email: checking the refunds are still sent: %w", err)
	}
	return failed, nil
}

// Queue schedules a message. It never sends inline.
//
// Which is the whole point (ARCHITECTURE.md): a booking is confirmed by a
// database transaction, and an email provider having a bad afternoon must delay
// the confirmation rather than fail the booking that earned it.
func Queue(ctx context.Context, q *db.Queries, env Envelope) error {
	if strings.TrimSpace(env.To) == "" {
		return fmt.Errorf("email: no recipient for %q", env.Template)
	}
	if env.Template == "" {
		return fmt.Errorf("email: no template for %q", env.To)
	}
	if env.ID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return fmt.Errorf("email: naming %q: %w", env.Template, err)
		}
		env.ID = hex.EncodeToString(id[:])
	}

	// No unique key: two confirmations for two different bookings are two
	// genuinely separate sends, and the callers that must not double-send —
	// the webhook path — are already idempotent upstream of here.
	if _, err := jobs.Enqueue(ctx, q, jobs.Job{Kind: JobKind, Payload: env}); err != nil {
		return fmt.Errorf("email: queueing %q: %w", env.Template, err)
	}
	return nil
}

// Handler renders and sends one queued message.
//
// Returning an error hands the job back to the runner, which retries it with
// backoff — so a provider that is briefly down costs a delay rather than a lost
// confirmation. An unknown template is returned as an error too and will keep
// failing; that is correct, because the alternative is discarding a message a
// guest is waiting for.
func (r *Renderer) Handler(sender Sender) func(context.Context, []byte) error {
	return func(ctx context.Context, payload []byte) error {
		var env Envelope
		if err := json.Unmarshal(payload, &env); err != nil {
			return fmt.Errorf("email: decoding the envelope: %w", err)
		}

		// A message that has stopped being true is dropped, not sent. Logged
		// at Warn with the template and never the address, like a failure.
		if env.NotAfter != nil && !time.Now().Before(*env.NotAfter) {
			slog.Warn("email dropped: no longer true", "template", env.Template, "not_after", *env.NotAfter)
			return nil
		}
		off, err := r.stayOff(ctx, env.Stay)
		if err != nil {
			return err
		}
		if off {
			slog.Warn("email dropped: the stay it is about has been cancelled",
				"template", env.Template, "booking", env.Stay)
			return nil
		}

		paid, err := r.refreshOwed(ctx, env)
		if err != nil {
			return err
		}
		if paid {
			slog.Warn("email dropped: what it asks for has been paid",
				"template", env.Template, "booking", env.Stay)
			return nil
		}

		failed, err := r.refundFailed(ctx, env.Refunds)
		if err != nil {
			return err
		}
		if failed {
			slog.Warn("email dropped: the refund it announces has failed",
				"template", env.Template, "refunds", env.Refunds)
			return nil
		}

		msg, err := r.Render(ctx, env.Template, env.Data)
		if err != nil {
			return err
		}
		msg.IdempotencyKey = idempotencyKey(env, msg)
		// The template and not the recipient. The error is what reaches the
		// log at Error level, and from there Sentry; the address stays in the
		// job's own payload, where whoever is reading the failure can see it
		// without it having left the box.
		if err := sender.Send(ctx, env.To, msg); err != nil {
			return fmt.Errorf("email: sending %q: %w", env.Template, err)
		}
		// Which message, about which stay, by the template and the code and
		// never the address (the provider's own line has its id).
		slog.Info("email sent", "template", env.Template, "booking", env.Stay, "envelope", env.ID)
		return nil
	}
}

// idempotencyKey lets the provider recognise a retry of a send it already took.
//
// A retry happens whenever Send's answer is lost rather than negative: the
// provider accepted the message and then the client timed out, or the process
// died between Send returning and the job being deleted. Without a key the
// guest gets the message twice.
//
// The envelope's id alone would be enough for that, except that the provider
// refuses a known key arriving with a different body, and the body can change
// between attempts: the owner may save new copy while a message waits in the
// queue. That refusal would fail the job forever. So the rendered message is in
// the key too, and an edit between attempts makes a new key; the worst case is
// the duplicate this whole thing guards against, never a stuck message.
//
// Best-effort and nothing more: the provider holds a key for a day, which
// covers every retry that matters, and an envelope with no id gets no key.
func idempotencyKey(env Envelope, msg Message) string {
	if env.ID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(env.To + "\x00" + msg.Subject + "\x00" + msg.HTML))
	return "email/" + env.ID + "/" + hex.EncodeToString(sum[:8])
}
