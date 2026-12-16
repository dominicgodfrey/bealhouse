package email

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// One inn, one shape (UXEMAIL-3). Every guest letter is the greeting, what
// happened, the stay in a panel, what to do next, at most one button, and the
// same sign-off; every notice to the inn is a headline and the stay in the same
// panel. These pin that down for each message and for each branch inside one,
// so an edit to one template that drifts from the rest fails here.

// shapes is every message's sample plus the branches the sample does not take.
func shapes() map[string]struct {
	name    string
	payload any
} {
	out := map[string]struct {
		name    string
		payload any
	}{}
	for _, name := range Names() {
		out[name] = struct {
			name    string
			payload any
		}{name, Sample(name)}
	}
	add := func(label, name string, p any) {
		out[label] = struct {
			name    string
			payload any
		}{name, p}
	}

	paidInFull := Sample(BookingConfirmation).(BookingConfirmationData)
	paidInFull.PaidNow, paidInFull.BalanceDue, paidInFull.BalanceChargeOn = paidInFull.Total, "", ""
	add("confirmation paid in full", BookingConfirmation, paidInFull)
	phone := Sample(BookingConfirmation).(BookingConfirmationData)
	phone.PaidNow, phone.BalanceDue, phone.BalanceChargeOn, phone.ManageURL = Money(0), phone.Total, "", ""
	add("confirmation by phone, no link", BookingConfirmation, phone)

	cancel := Sample(CancellationRefund).(CancellationRefundData)
	nothing := cancel
	nothing.Refunded = Money(0)
	add("cancelled, nothing back", CancellationRefund, nothing)
	lost := cancel
	lost.RoomLost = true
	add("room lost", CancellationRefund, lost)
	after := cancel
	after.PaidAfterCancelling = true
	add("paid after cancelling", CancellationRefund, after)

	owing := Sample(CheckoutReminder).(CheckoutReminderData)
	owing.Outstanding = Money(16275)
	add("checkout owing", CheckoutReminder, owing)

	refused := Sample(PaymentRequest).(PaymentRequestData)
	refused.BalanceRefused = true
	add("payment request after a refusal", PaymentRequest, refused)

	ownerPhone := Sample(OwnerNotification).(OwnerNotificationData)
	ownerPhone.PaidNow = Money(0)
	add("owner, phone booking", OwnerNotification, ownerPhone)
	return out
}

var (
	button = regexp.MustCompile(`background-color:#33201c;">\s*<a href=`)

	// The inn writes without contractions, on the site and here. A possessive
	// ("the guest's card") is not one.
	contraction = regexp.MustCompile(`(?i)\b(\w+n't|\w+'(re|ll|ve|m|d)|(it|that|there|here|what|let|who)'s)\b`)

	// The greys the templates used before they took the site's palette. Each
	// is under 4.5:1 on the paper or the ground, which is AA's line for text
	// this size (#78716c 4.3:1 on the sheet, #7a625c 4.0:1 under the footer),
	// and each is a second palette beside the inn's.
	offPalette = []string{"#78716c", "#7a625c", "#57534e", "#1c1917", "#ffffff"}

	guestSubject = regexp.MustCompile(`^[A-Z][^:]*: SAMPLE$`)
	ownerSubject = regexp.MustCompile(`^[A-Z][a-z ]+: Sample Guest, Friday, June 12, 2026 \(SAMPLE\)$`)
)

func TestEveryMessageHasTheInnsShape(t *testing.T) {
	r := letterheadRenderer(t)
	for label, s := range shapes() {
		msg, err := r.Render(context.Background(), s.name, s.payload)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		owner := strings.HasPrefix(s.name, "owner_")
		text := msg.Text

		for _, grey := range offPalette {
			if strings.Contains(strings.ToLower(msg.HTML), grey) {
				t.Errorf("%s: uses %s, which is not the inn's palette", label, grey)
			}
		}
		if strings.Contains(msg.HTML, "→") {
			t.Errorf("%s: writes its dates as an arrow rather than as rows", label)
		}
		if n := len(button.FindAllString(msg.HTML, -1)); n > 1 {
			t.Errorf("%s: has %d buttons; a letter asks for one thing at most", label, n)
		}
		if m := contraction.FindString(text); m != "" {
			t.Errorf("%s: says %q; the inn writes without contractions", label, m)
		}

		// Every message about a stay carries its panel. The departure note is
		// the one exception: it is a goodbye, read on the morning, and has
		// nothing in it a guest needs to look up.
		if s.name != CheckoutReminder {
			for _, want := range []string{
				"Reference: SAMPLE\n",
				"Arriving: Friday, June 12, 2026\n",
				"Leaving: Sunday, June 14, 2026\n",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s: the panel has no %q:\n%s", label, strings.TrimSpace(want), text)
				}
			}
			if !strings.Contains(msg.HTML, "background-color:#e9dccf;border:1px solid #d3b9a8") {
				t.Errorf("%s: the stay is not in the site's panel", label)
			}
		}

		if owner {
			if strings.Contains(text, "Dear ") || strings.Contains(text, "Warm regards") {
				t.Errorf("%s: a notice to the inn is written as a letter", label)
			}
			if !strings.Contains(text, "Guest: Sample Guest\n") {
				t.Errorf("%s: does not say whose stay it is", label)
			}
			if !ownerSubject.MatchString(msg.Subject) {
				t.Errorf("%s: subject %q is not \"What: guest, arrival (code)\"", label, msg.Subject)
			}
			continue
		}

		if !strings.HasPrefix(text, "The Beal House\n\nDear Sample Guest,\n\n") {
			t.Errorf("%s: does not open with the greeting:\n%s", label, text)
		}
		if !strings.Contains(text, "\nWarm regards,\nThe Beal House\n\nThe Beal House · ") {
			t.Errorf("%s: does not close with the sign-off before the footer:\n%s", label, text)
		}
		if s.name != CheckoutReminder && !guestSubject.MatchString(msg.Subject) {
			t.Errorf("%s: subject %q is not \"What happened: code\"", label, msg.Subject)
		}
	}
}

// Refund timing is said the same way in every letter that sends money back,
// and the same way Stripe says it.
func TestRefundTimingIsSaidOnce(t *testing.T) {
	r := letterheadRenderer(t)
	for label, s := range shapes() {
		msg, err := r.Render(context.Background(), s.name, s.payload)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if strings.Contains(msg.Text, "working days") {
			t.Errorf("%s: says \"working days\"; the others say 5 to 10 business days", label)
		}
		if strings.Contains(msg.Text, "returning") || strings.Contains(msg.Text, "sent ") && strings.Contains(msg.Text, "back to the card") {
			if !strings.Contains(msg.Text, "Banks usually take 5 to 10 business days to show it.") {
				t.Errorf("%s: sends money back without saying how long it takes", label)
			}
		}
	}
}

// Opening a message in the editor and saving it unchanged sends exactly what
// the shipped file sends, in every branch. The editor shows the shipped copy
// as text recovered from the parse tree, so this is what proves the round
// trip loses nothing: not the panel, not a range over the rooms, not a branch.
func TestShippedCopySavedUnchangedSendsTheSameMessage(t *testing.T) {
	r := letterheadRenderer(t)
	for label, s := range shapes() {
		want, err := r.Render(context.Background(), s.name, s.payload)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		subject, body, err := Shipped(s.name)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		set, err := Parse(s.name, subject, body)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		got, err := r.assemble(set, s.name, s.payload)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got.Subject != want.Subject || got.Text != want.Text {
			t.Errorf("%s: saved unchanged, it sends something else:\n%s\n%s\n--- want ---\n%s\n%s",
				label, got.Subject, got.Text, want.Subject, want.Text)
		}
	}
}
