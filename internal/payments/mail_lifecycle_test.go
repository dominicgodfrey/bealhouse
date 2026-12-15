package payments

import (
	"context"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/email"
)

// These walk a stay through its life and read what the guest is told at each
// step, rendered through the shipped templates, against what the database says
// at that moment. The payload tests beside them check the fields; these check
// the sentences those fields end up in, which is where a guest is misled.

// sent is one queued message as a guest would read it.
type sent struct {
	Template string
	To       string
	Subject  string
	Text     string // the body with the markup taken out, whitespace folded
}

var (
	tags   = regexp.MustCompile(`(?s)<!--.*?-->|<[^>]+>`)
	spaces = regexp.MustCompile(`\s+`)
)

// mailFor renders every message queued for one booking, in the order queued.
func mailFor(t *testing.T, ctx context.Context, tx pgx.Tx, code string) []sent {
	t.Helper()

	r, err := email.New(email.Brand{SiteURL: "https://example.test"}, nil)
	if err != nil {
		t.Fatalf("building the renderer: %v", err)
	}

	rows, err := tx.Query(ctx, `
		SELECT payload->>'template', payload->>'to', payload->'data'
		FROM jobs
		WHERE kind = $1 AND payload->'data'->>'Code' = $2
		ORDER BY id`, email.JobKind, code)
	if err != nil {
		t.Fatalf("reading queued mail: %v", err)
	}
	type row struct {
		template, to string
		data         map[string]any
	}
	var found []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.template, &x.to, &x.data); err != nil {
			t.Fatalf("scanning queued mail: %v", err)
		}
		found = append(found, x)
	}
	rows.Close()

	out := make([]sent, 0, len(found))
	for _, x := range found {
		msg, err := r.Render(ctx, x.template, x.data)
		if err != nil {
			t.Fatalf("rendering %s: %v", x.template, err)
		}
		text := html.UnescapeString(tags.ReplaceAllString(msg.HTML, " "))
		out = append(out, sent{
			Template: x.template,
			To:       x.to,
			Subject:  msg.Subject,
			Text:     strings.TrimSpace(spaces.ReplaceAllString(text, " ")),
		})
	}
	return out
}

func templatesOf(mail []sent) []string {
	out := make([]string, 0, len(mail))
	for _, m := range mail {
		out = append(out, m.Template)
	}
	return out
}

// A payment that arrives after the room has gone to somebody else is sent back
// in full (decision #24). The guest did nothing: they paid, and the inn could
// not keep the room for them. Their only message about it must say so, rather
// than read like a cancellation they asked for — "we are sorry not to be
// seeing you this time" to somebody who was about to come.
func TestAGuestWhoseRoomWasLostIsToldWhy(t *testing.T) {
	ctx, q, tx := setup(t)
	made := held(t, ctx, tx)

	sweepHold(t, ctx, q, tx, made.Code)
	if _, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          day(stayStart),
		Checkout:         day(stayEnd),
		Guests:           2,
		Guest:            booking.Guest{Name: "Grace Hopper", Email: "grace@example.com", Phone: "603-555-0101"},
		AcceptedPolicies: true,
	}); err != nil {
		t.Fatalf("selling the room to somebody else: %v", err)
	}
	if _, err := RecordCharge(ctx, tx, deposit(made, "pi_too_late")); err != nil {
		t.Fatalf("recording the payment: %v", err)
	}

	mail := mailFor(t, ctx, tx, made.Code)
	if got := templatesOf(mail); len(got) != 1 || got[0] != email.CancellationRefund {
		t.Fatalf("queued %v, want only the one cancellation notice", got)
	}
	text := mail[0].Text
	if !strings.Contains(text, email.Money(made.Quote.DepositCents)) {
		t.Errorf("the notice does not name the %s going back: %s", email.Money(made.Quote.DepositCents), text)
	}
	if !strings.Contains(text, "no longer free") {
		t.Errorf("the notice does not say the room had gone: %s", text)
	}
	if strings.Contains(text, "sorry not to be seeing you") {
		t.Errorf("the notice reads like a cancellation the guest asked for: %s", text)
	}
}

// The T-7 charge that lands after the guest cancelled is sent back whole, and
// the guest hears about that money once more. The second message must be about
// the payment, not a second announcement of a cancellation they already have
// a message for — two "your booking has been cancelled" a few minutes apart,
// the second naming a different refund, reads as two mistakes.
func TestABalanceThatLandsAfterCancellingIsExplained(t *testing.T) {
	ctx, _, tx := setup(t)
	code, balance, _ := dueForCharge(t, ctx, tx)

	cancelled, err := Cancel(ctx, tx, code, day(stayStart-30))
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if _, err := RecordCharge(ctx, tx, Charge{
		BookingCode: code,
		StripeID:    "pi_balance_" + code,
		Kind:        KindBalance,
		AmountCents: balance,
	}); err != nil {
		t.Fatalf("recording the balance: %v", err)
	}

	mail := mailFor(t, ctx, tx, code)
	var notices []sent
	for _, m := range mail {
		if m.Template == email.CancellationRefund {
			notices = append(notices, m)
		}
	}
	if len(notices) != 2 {
		t.Fatalf("%d cancellation notices, want the cancellation's and the balance's", len(notices))
	}

	first, second := notices[0], notices[1]
	if !strings.Contains(first.Text, email.Money(cancelled.RefundCents)) {
		t.Errorf("the cancellation does not name its %s: %s", email.Money(cancelled.RefundCents), first.Text)
	}
	if !strings.Contains(second.Text, email.Money(balance)) {
		t.Errorf("the second notice does not name the %s balance: %s", email.Money(balance), second.Text)
	}
	if !strings.Contains(second.Text, "after") || !strings.Contains(second.Text, "in full") {
		t.Errorf("the second notice does not say the payment came after the cancellation and goes back in full: %s", second.Text)
	}
	if second.Subject == first.Subject {
		t.Errorf("both notices are titled %q", first.Subject)
	}
	if strings.Contains(second.Text, "sorry not to be seeing you") {
		t.Errorf("the second notice repeats the goodbye: %s", second.Text)
	}
}

// The messages that assume a stay is still going ahead say which stay, so a
// backlog clearing after it was cancelled drops them instead of sending a pay
// link or "your room is still yours" after "your booking has been cancelled".
// The ones that are true whatever happens next — a receipt, the cancellation —
// say none, and the owner's own copy of a new booking stays a record.
func TestMessagesThatAssumeTheStayIsOnNameIt(t *testing.T) {
	ctx, _, tx := setup(t)
	code, balance, _ := dueForCharge(t, ctx, tx)

	if _, err := RecordFailure(ctx, tx, Charge{
		BookingCode: code,
		StripeID:    "pi_refused_" + code,
		Kind:        KindBalance,
		AmountCents: balance,
		OffSession:  true,
		OwnerEmail:  "owner@example.test",
	}); err != nil {
		t.Fatalf("refusing the balance: %v", err)
	}

	rows, err := tx.Query(ctx, `
		SELECT payload->>'template', coalesce(payload->>'stay', '')
		FROM jobs WHERE kind = $1 AND payload->'data'->>'Code' = $2`, email.JobKind, code)
	if err != nil {
		t.Fatalf("reading queued mail: %v", err)
	}
	defer rows.Close()

	want := map[string]bool{
		email.BookingConfirmation: true,
		email.BalanceFailed:       true,
		email.OwnerBalanceFailed:  true,
	}
	seen := map[string]bool{}
	for rows.Next() {
		var template, stay string
		if err := rows.Scan(&template, &stay); err != nil {
			t.Fatalf("scanning: %v", err)
		}
		seen[template] = true
		if names := stay != ""; names != want[template] {
			t.Errorf("%s names stay %q; want it named: %v", template, stay, want[template])
		} else if names && stay != code {
			t.Errorf("%s names stay %q, want %q", template, stay, code)
		}
	}
	for template := range want {
		if !seen[template] {
			t.Errorf("no %s queued", template)
		}
	}
}
