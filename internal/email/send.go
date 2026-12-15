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

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/jobs"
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
