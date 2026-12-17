package email

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"
)

// resendEndpoint is the whole of Resend's surface that this system needs.
const resendEndpoint = "https://api.resend.com/emails"

// Resend delivers through Resend (decision #17).
//
// Written against net/http rather than the vendored SDK: one endpoint, one JSON
// body, one bearer token. The SDK would be a dependency to track and update for
// forty lines it does not save. That is the opposite call from internal/gateway,
// and deliberately — Stripe's SDK earns its place carrying webhook signature
// verification and a large typed object graph, and none of that is in play here.
//
// Like gateway.Stripe, this is written and has never made a request: the
// account is not set up yet. Everything around it — rendering, queueing, retry —
// is exercised against LogSender.
type Resend struct {
	apiKey string
	from   string
	client *http.Client

	// replyTo is where a guest's reply goes. Several messages end "simply reply
	// to this message", and the from address is often a send-only one; without
	// this, those replies bounce or land in a mailbox nobody reads. Empty sends
	// no Reply-To and replies go to from.
	replyTo string

	// endpoint is resendEndpoint everywhere but the tests, which point it at an
	// httptest server. This code cannot be exercised against the real thing
	// until the account exists, and the request it builds — the bearer header,
	// the body shape, what it does with a rejection — is exactly what wants
	// checking before then.
	endpoint string
}

// NewResend builds a sender.
//
// from must be a verified sender on a domain whose DNS carries Resend's DKIM,
// and reads best in display form: `The Beal House <bookings@thebealhouse.com>`.
// Resend rejects anything else, which is a 422 on the first send rather than
// something that fails quietly later. replyTo is the inn's own mailbox, and may
// be empty.
func NewResend(apiKey, from, replyTo string) *Resend {
	return &Resend{
		apiKey:   apiKey,
		from:     from,
		replyTo:  replyTo,
		endpoint: resendEndpoint,

		// Bounded on its own rather than left to the caller's context. This runs
		// inside a job the runner is waiting on, and a provider that accepts a
		// connection and then says nothing must cost this message a retry rather
		// than block the queue behind it.
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

// resendRequest is Resend's create-email body.
type resendRequest struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	ReplyTo string   `json:"reply_to,omitempty"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`

	// Text is sent whenever there is one. Left out, the provider makes its own
	// from the HTML, or sends none; either way it is not the text this
	// package checked.
	Text string `json:"text,omitempty"`
}

// Send delivers one rendered message.
//
// Every failure is returned, so the runner retries with backoff. That is right
// for the ones worth retrying — a timeout, a 429, a bad afternoon at Resend —
// and it is also what happens to a permanently rejected message, which will
// fail forever with its reason in the job's last_error. That is the same stance
// Handler already takes on an unknown template, and for the same reason:
// discarding a message a guest is waiting for is the worse failure, and a job
// stuck loudly is one somebody can see.
func (r *Resend) Send(ctx context.Context, to string, msg Message) error {
	body, err := json.Marshal(resendRequest{
		From:    r.from,
		To:      []string{to},
		ReplyTo: r.replyTo,
		Subject: msg.Subject,
		HTML:    msg.HTML,
		Text:    msg.Text,
	})
	if err != nil {
		return fmt.Errorf("email: encoding the request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("email: building the request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Content-Type", "application/json")
	// Resend's own header for this. A send it has already accepted under this
	// key, within a day, is answered with the original rather than sent again.
	if msg.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", msg.IdempotencyKey)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("email: sending: %w", err)
	}
	defer resp.Body.Close()

	// Capped, and read whether or not it is wanted. Draining lets the connection
	// go back to the pool, and the cap is because an error body is the one thing
	// here whose size nothing on this side controls.
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The body carries Resend's own reason — an unverified domain, a
		// malformed from, a rate limit. It is worth more than the status alone
		// and contains nothing secret; the key travels in a header, not here.
		//
		// **The recipient is deliberately not in this string.** An error from
		// here becomes the job's last_error and an Error-level log line, and
		// Error-level lines are forwarded to Sentry once a DSN is configured —
		// a third party the privacy policy does not name. The job row already
		// carries the envelope, so an operator who needs the address has it
		// beside the error rather than inside it.
		//
		// Nor is any address the provider quoted back: a validation error can
		// name the one it refused, so addresses are taken out of the body.
		return fmt.Errorf("email: resend returned %s: %s",
			resp.Status, redactAddresses(bytes.TrimSpace(payload)))
	}

	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(payload, &out)

	// Logged because it is the only handle on a delivery afterwards: an owner
	// asking whether a guest was really emailed is answered by this id in
	// Resend's dashboard, which can also be searched by address. The address
	// and the subject are not logged: the journal keeps every line as long as
	// it keeps anything, and an owner's notice is subjected with the guest's
	// name. The key carries the queued message's own id, which the queue's
	// line about the same message logs beside its template and booking.
	slog.Info("email accepted by the provider", "id", out.ID, "key", msg.IdempotencyKey)
	return nil
}

// emailAddress is anything shaped like an address, loosely: a provider's
// error is prose, and redacting a little too much costs nothing.
var emailAddress = regexp.MustCompile("[^\\s\"'<>(),;:`\\[\\]]+@[^\\s\"'<>(),;:`\\[\\]]+")

// redactAddresses replaces every address in a provider's answer.
func redactAddresses(b []byte) []byte {
	return emailAddress.ReplaceAll(b, []byte("[address]"))
}
