package email

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
)

// The messages a guest reads are the owner's words, not ours.
//
// Room descriptions, photos, rate seasons and the accessibility notice are all
// data the owner edits rather than code somebody deploys, and email copy is no
// different: a sentence that reads badly to the person whose inn it is has to
// be fixable that afternoon. So the templates ship as a starting point, and
// the words that replace them live in `email_templates` — a row per message the owner has
// actually written, with the shipped file standing in for every message they
// have not.
//
// Two things are deliberately outside the editor. **The layout**, because it
// holds the letterhead and the table scaffolding that survives Outlook, and one
// bad edit there breaks every message at once rather than the one on screen.
// And **the payload**: what a template can say about a booking is fixed by the
// struct in data.go, so the console can show the owner the exact list of fields
// each message has to work with.

// Store is where owner-edited copy is read from. *db.Queries satisfies it.
//
// An interface rather than the concrete handle so a Renderer can be built
// without a database — which is what a deploy with no DATABASE_URL, and every
// test that only cares about the shipped copy, actually has.
type Store interface {
	GetEmailTemplate(ctx context.Context, name string) (db.EmailTemplate, error)
}

// custom returns the owner's compiled copy for one message, or nil when the
// shipped file is in force.
//
// Read per send rather than cached. A seven-room inn sends a handful of
// messages a day, so the query costs nothing, and what it buys is that saving
// an edit in admin changes the very next message instead of waiting for a
// restart — which is most of the reason the copy is data at all.
//
// A row that will not parse is returned as an error, so the send fails and the
// job retries rather than the guest getting a half-rendered email. It should be
// unreachable: Parse is what the console must call before saving, and this is
// the same function.
func (r *Renderer) custom(ctx context.Context, name string) (*template.Template, error) {
	if r.store == nil {
		return nil, nil
	}

	row, err := r.store.GetEmailTemplate(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		// The ordinary case for a message nobody has edited yet.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("email: loading the saved copy for %q: %w", name, err)
	}

	return Parse(name, row.Subject, row.Body)
}

// Parse compiles one message's subject and body into a renderable set.
//
// **Exported because it is the check the admin console has to run before it
// saves.** Copy that does not compile fails at send time, and send time is
// after a guest's card has been charged: the confirmation then sits in the
// queue failing on backoff, with nothing in front of the owner to say the
// sentence they typed an hour ago is why. Refusing the save is the only place
// that error is cheap.
//
// The two halves are parsed into one set under the names Render looks for, so
// an edit and a shipped file are the same shape by the time anything executes
// them.
func Parse(name, subject, body string) (*template.Template, error) {
	set := template.New(name)

	if _, err := set.New(name + "_subject").Parse(subject); err != nil {
		return nil, fmt.Errorf("email: the subject line for %q does not compile: %w", name, err)
	}
	if _, err := set.New(name + "_body").Parse(body); err != nil {
		return nil, fmt.Errorf("email: the body for %q does not compile: %w", name, err)
	}

	// Compiling is half the check. html/template decides how each value is
	// escaped the first time a template runs, and copy can compile and still
	// fail there: a {{template}} that names nothing, an {{if}} whose branches
	// leave the markup in different places. So each half is run once here,
	// against no booking, and only an escaping failure counts — what running
	// it against nothing does otherwise is no guide to a real send, which
	// carries a payload (P7-SERVER-2).
	for _, part := range []struct{ block, what string }{
		{name + "_subject", "subject line"},
		{name + "_body", "body"},
	} {
		var escaping *template.Error
		if err := set.ExecuteTemplate(io.Discard, part.block, data{}); errors.As(err, &escaping) {
			return nil, fmt.Errorf("email: the %s for %q does not compile: %w", part.what, name, err)
		}
	}
	return set, nil
}

// Shipped returns the copy a message ships with: the two halves of its file in
// internal/email/templates.
//
// What the console prefills the editor with for a message nobody has edited,
// and what "reset to the original" shows before the row is deleted. Recovered
// from the parse tree rather than by cutting the file up with string search,
// because the body contains `{{end}}`s of its own and the first one is not the
// one that closes the block.
//
// Template comments do not survive the round trip — the parser drops them. That
// is the right way round: those comments are notes to whoever writes the copy
// next, and they live in the repository where that person is.
func Shipped(name string) (subject, body string, err error) {
	set, err := pristine()
	if err != nil {
		return "", "", err
	}
	return shipped(set, name)
}

// pristine parses the shipped files afresh, for reading their words back.
//
// Never the Renderer's own set. html/template escapes a template the first time
// it runs it by rewriting the parse tree in place, so once the live renderer
// has sent a message its tree prints every action with the escaper's calls
// added — `{{.Data.Code | _html_template_htmlescaper}}` — which the editor then
// showed as the shipped copy, and which no save or preview accepts (P4-UXC-1).
// A set nothing has executed still reads as the file was written.
func pristine() (*template.Template, error) {
	set, err := template.ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("email: parsing templates: %w", err)
	}
	return set, nil
}

func shipped(set *template.Template, name string) (subject, body string, err error) {
	for _, part := range []struct {
		block string
		into  *string
	}{
		{name + "_subject", &subject},
		{name + "_body", &body},
	} {
		t := set.Lookup(part.block)
		if t == nil || t.Tree == nil || t.Tree.Root == nil {
			return "", "", fmt.Errorf("email: no shipped template named %q", name)
		}
		*part.into = t.Tree.Root.String()
	}
	return subject, body, nil
}

// Copy is one message as the console should show it: the words in force, and
// whether they are the owner's or the ones that shipped.
type Copy struct {
	Name    string `json:"name"`
	Subject string `json:"subject"`
	Body    string `json:"body"`

	// Edited is false when nothing has been saved for this message and the
	// shipped copy — a starting draft written to be edited — is what guests
	// are currently receiving. The console needs to say that out
	// loud rather than presenting a placeholder as though it were finished.
	Edited bool `json:"edited"`

	// SampleSubject is the subject line as a guest reads it, rendered against
	// the sample booking the editor previews with. The console's list shows
	// this rather than Subject, which is template source: an owner who is not
	// technical was shown "Your booking at The Beal House{{if .Data}}:
	// {{.Data.Code}}{{end}}" as a summary of each message (WALK-8). Empty if
	// the copy will not render, and the list then falls back to Subject.
	SampleSubject string `json:"sampleSubject,omitempty"`

	// Fields is what this message can say about the booking, and it is the
	// whole of it: a name that is not in here renders as nothing, silently.
	//
	// Derived from the payload struct rather than written down beside the
	// editor, because a hand-kept list is one that drifts from the struct and
	// then tells the owner a field exists that does not. Somebody writing a
	// sentence needs this to be true, not approximately true.
	Fields []Field `json:"fields"`
}

// Field is one thing a template can mention.
type Field struct {
	Name string `json:"name"`

	// List is true for a field holding several values — the rooms on a booking.
	// A template has to range over it; printing it directly renders Go's own
	// idea of a slice, which is not a sentence anybody wants in an email.
	List bool `json:"list"`
}

// payload is the struct each message renders against.
//
// A switch rather than a map so adding a template without adding its payload
// here is a compile-time hole somebody notices, and so the zero values it
// returns cost nothing.
func payload(name string) any {
	switch name {
	case BookingConfirmation:
		return BookingConfirmationData{}
	case BalanceReceipt:
		return BalanceReceiptData{}
	case BalanceFailed:
		return BalanceFailedData{}
	case CancellationRefund:
		return CancellationRefundData{}
	case OwnerNotification:
		return OwnerNotificationData{}
	case OwnerBalanceFailed:
		return OwnerBalanceFailedData{}
	case CheckoutReminder:
		return CheckoutReminderData{}
	case PaymentRequest:
		return PaymentRequestData{}
	case RefundSent:
		return RefundSentData{}
	case OwnerRefundFailed:
		return OwnerRefundFailedData{}
	default:
		return nil
	}
}

// Fields lists what one message's copy can refer to.
//
// Read off the JSON tags rather than the Go field names, because the tags are
// what the payload actually carries: data crosses the jobs table as JSON and
// comes back as a map, so the name a template writes is the tag. They are the
// same string today by design, and reading the tag is what keeps that true if
// one ever changes.
func Fields(name string) []Field {
	p := payload(name)
	if p == nil {
		return nil
	}

	t := reflect.TypeOf(p)
	out := make([]Field, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if key == "" || key == "-" {
			key = f.Name
		}
		out = append(out, Field{Name: key, List: f.Type.Kind() == reflect.Slice})
	}
	return out
}

// Current returns the copy in force for every message, edited or not.
//
// The list of messages comes from Names() rather than from the table, because
// which messages exist is a property of the binary: a template added in a
// release has to appear in the editor immediately, with the shipped words in
// it, and not wait for somebody to insert a row.
func (r *Renderer) Current(ctx context.Context) ([]Copy, error) {
	set, err := pristine()
	if err != nil {
		return nil, err
	}

	out := make([]Copy, 0, len(Names()))
	for _, name := range Names() {
		subject, body, err := shipped(set, name)
		if err != nil {
			return nil, err
		}
		c := Copy{Name: name, Subject: subject, Body: body, Fields: Fields(name)}

		if r.store != nil {
			row, err := r.store.GetEmailTemplate(ctx, name)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				// Never edited. The shipped words stand.
			case err != nil:
				return nil, fmt.Errorf("email: loading the saved copy for %q: %w", name, err)
			default:
				c.Subject, c.Body, c.Edited = row.Subject, row.Body, true
			}
		}
		if msg, err := r.Preview(name, c.Subject, c.Body); err == nil {
			c.SampleSubject = msg.Subject
		}
		out = append(out, c)
	}
	return out, nil
}
