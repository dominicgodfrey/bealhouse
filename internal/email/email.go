// Package email renders the messages the inn sends.
//
// Rendering only. Nothing here talks to Resend or opens a socket: sending is
// build-order step 5 and goes through the durable job queue, because an email
// provider having a bad afternoon must delay a confirmation rather than fail a
// booking (ARCHITECTURE.md, "The job runner").
//
// **The shipped templates are a starting point, written to be edited.** They
// used to ship blank; the owner asked for real sentences to begin from. The
// words a guest reads are still the owner's, the same way room descriptions and
// photos are: an edit saved in the console overrides the file (custom.go).
package email

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html"
	"html/template"
	"strings"
)

//go:embed templates/*.html
var files embed.FS

// The messages the booking engine needs. Named as constants so a typo is a
// compile error rather than a send that silently never happens.
const (
	// BookingConfirmation follows a successful payment: the stay is confirmed
	// and the guest needs their reference, dates and what was charged.
	BookingConfirmation = "booking_confirmation"

	// BalanceReceipt confirms the T-7 charge went through.
	BalanceReceipt = "balance_receipt"

	// BalanceFailed tells a guest their balance could not be taken and the inn
	// needs to hear from them.
	BalanceFailed = "balance_failed"

	// CancellationRefund confirms a cancellation and states the refund, which
	// is computed from what was collected (decisions #9 and #26).
	CancellationRefund = "cancellation_refund"

	// OwnerNotification is the inn's own copy of a new booking.
	OwnerNotification = "owner_notification"

	// OwnerBalanceFailed tells the inn the T-7 charge was refused, so somebody
	// rings the guest before they arrive rather than at the door.
	OwnerBalanceFailed = "owner_balance_failed"

	// CheckoutReminder reaches the guest at the start of the day they leave:
	// the checkout time and the inn's goodbye. Sent by the checkout.remind scan
	// rather than by anything the guest did, and only on the day itself.
	CheckoutReminder = "checkout_reminder"

	// PaymentRequest asks a guest to pay for a booking the owner took over the
	// telephone. The room is already theirs and nothing about it expires, so it
	// is an invoice rather than a countdown — unlike everything the booking flow
	// sends, which is all attached to a hold.
	PaymentRequest = "payment_request"

	// RefundSent tells a guest money has gone back to their card, for a refund
	// no other message announces: a goodwill or partial refund from the
	// console, or a second payment sent back (decision #30). Queued in the
	// transaction that records the refund as sent, and dropped if that refund
	// has failed by the time it would go (decision #34).
	RefundSent = "refund_sent"

	// OwnerRefundFailed tells the inn a refund the processor accepted came back
	// undelivered, so somebody gets the money to the guest another way. The
	// guest is not emailed about it (decision #34).
	OwnerRefundFailed = "owner_refund_failed"
)

// Names lists every template, so a test can render them all without a list that
// drifts from the directory.
func Names() []string {
	return []string{
		BookingConfirmation,
		BalanceReceipt,
		BalanceFailed,
		CancellationRefund,
		OwnerNotification,
		OwnerBalanceFailed,
		CheckoutReminder,
		PaymentRequest,
		RefundSent,
		OwnerRefundFailed,
	}
}

// Brand is the letterhead every message shares.
type Brand struct {
	// InnName is the fallback when there is no logo, and the alt text when
	// there is. An email that renders as a blank box in a client with images
	// switched off is worse than one that just says the name.
	InnName string

	// LogoURL must be absolute and publicly reachable. Mail clients do not
	// resolve relative paths, Gmail strips data: URIs from <img>, and CID
	// attachments trip spam heuristics — so a hosted file it is.
	//
	// Empty renders the inn's name as text instead, which is what a deploy with
	// no SITE_URL gets: the asset ships in the bundle, so the only thing that
	// can be missing is an origin to address it by.
	LogoURL string

	// SiteURL is the public origin, used to build links back into the site.
	SiteURL string

	// Phone is the inn's number as a guest dials it, for the footer. Several
	// messages say "give us a ring", and one with no number anywhere in it is
	// asking the guest to go and look one up. Empty leaves it out.
	Phone string

	// Address is the inn's street address on one line, as the site's footer
	// writes it: "2 West Main Street, Littleton, NH 03561". The footer of every
	// message carries it beside the name, the way the site's does. Empty
	// leaves it out.
	Address string
}

// SiteLabel is the public origin as the footer prints it: the host without
// its scheme or a trailing slash, "thebealhouse.com", the way the inn writes
// its address on paper. The link itself still goes to SiteURL.
func (b Brand) SiteLabel() string {
	s := strings.TrimPrefix(strings.TrimPrefix(b.SiteURL, "https://"), "http://")
	return strings.TrimSuffix(s, "/")
}

// Message is a rendered email.
type Message struct {
	Subject string
	HTML    string

	// Text is the plain-text part: the same message read off HTML, so the two
	// can never say different things (plainText).
	Text string

	// IdempotencyKey, when set, is sent to the provider so a retried send it
	// already accepted is not delivered twice. See idempotencyKey.
	IdempotencyKey string
}

// Renderer renders templates against one brand.
type Renderer struct {
	brand     Brand
	templates *template.Template

	// store is where the owner's edits live, and is optional. Nil renders the
	// copy that shipped with the binary and nothing else, which is what a
	// deploy with no database gets.
	store Store
}

// New parses the shipped templates once. A parse failure is a programming error
// and is returned rather than panicking, so the server can report it and start
// without the ability to send instead of dying at boot.
//
// `store` may be nil. When it is not, an owner's edit for a message wins over
// the file for it — see custom.go for where that line is drawn.
func New(brand Brand, store Store) (*Renderer, error) {
	if brand.InnName == "" {
		brand.InnName = "The Beal House"
	}

	tmpl, err := template.ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("email: parsing templates: %w", err)
	}
	return &Renderer{brand: brand, templates: tmpl, store: store}, nil
}

// data is what every template is rendered against: the caller's own values
// under .Data, with the letterhead alongside so the layout can reach it.
type data struct {
	Brand Brand
	Data  any
}

// frame is what the layout is rendered against: the letterhead, the finished
// body, and the two halves of the frame only Outlook reads.
//
// Outlook on Windows lays mail out with Word, which ignores max-width, so the
// sheet that is 560 wide everywhere else runs the width of its reading pane.
// A table of fixed width inside a conditional comment is the one thing that
// holds it there, and every other client skips it as a comment. They are
// values rather than text in layout.html because html/template drops
// comments from a template's own source, this one included.
type frame struct {
	Brand        Brand
	Data         template.HTML
	OutlookOpen  template.HTML
	OutlookClose template.HTML
}

const (
	outlookOpen = `<!--[if mso]><table role="presentation" width="560" align="center" ` +
		`cellpadding="0" cellspacing="0" border="0"><tr><td><![endif]-->`
	outlookClose = `<!--[if mso]></td></tr></table><![endif]-->`
)

// Render produces one message.
//
// Each template file defines two blocks: `<name>_subject` and `<name>_body`.
// Keeping the subject beside the body is what stops the two describing
// different emails after somebody edits one of them, and it is why an owner's
// edit saves both halves or neither.
//
// The context is here for the lookup of that edit. A Renderer with no store
// never touches it.
func (r *Renderer) Render(ctx context.Context, name string, payload any) (Message, error) {
	// The owner's copy when they have written some, the shipped file when they
	// have not. Everything downstream of this is identical either way.
	set, err := r.custom(ctx, name)
	if err != nil {
		return Message{}, err
	}
	if set == nil {
		set = r.templates
	}

	return r.assemble(set, name, payload)
}

// assemble turns one template set and one payload into a finished message.
//
// Split out of Render so that the console's Preview reaches the same code with
// a set parsed from unsaved text. Two paths that each assembled a message would
// be two chances for the preview to show something the send does not — which is
// the one failure a preview cannot have.
func (r *Renderer) assemble(set *template.Template, name string, payload any) (Message, error) {
	in := data{Brand: r.brand, Data: payload}

	subject, err := render(set, name+"_subject", in)
	if err != nil {
		return Message{}, err
	}

	body, err := render(set, name+"_body", in)
	if err != nil {
		return Message{}, err
	}

	// The layout always comes from the shipped set, never from an edit. It
	// carries the letterhead and the table scaffolding that survives Outlook,
	// and one mistake in it would break every message the inn sends rather than
	// the one being edited.
	rendered, err := render(r.templates, "layout", frame{
		Brand:        r.brand,
		Data:         template.HTML(body),
		OutlookOpen:  outlookOpen,
		OutlookClose: outlookClose,
	})
	if err != nil {
		return Message{}, err
	}

	// The subject is a header, not markup, and it went through html/template
	// alongside the body — which turns O'Brien into O&#39;Brien on the way. The
	// escaping is undone here, where the string is known to be text: the only
	// context a subject has is a plain one, so unescaping is exactly the
	// inverse of what the template did to it.
	return Message{
		Subject: html.UnescapeString(strings.TrimSpace(subject)),
		HTML:    rendered,
		Text:    plainText(rendered),
	}, nil
}

func render(set *template.Template, block string, in any) (string, error) {
	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, block, in); err != nil {
		return "", fmt.Errorf("email: rendering %q: %w", block, err)
	}
	return buf.String(), nil
}
