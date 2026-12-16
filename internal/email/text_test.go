package email

import (
	"context"
	"strings"
	"testing"
)

// The plain-text part has to carry what the HTML carries: the reference, the
// figures, the dates and every address a guest may need to follow. Rendered for
// every message against its sample, the same payload the console previews.
func TestTheTextPartSaysWhatTheHTMLSays(t *testing.T) {
	r, err := New(Brand{SiteURL: "https://example.test", Phone: "(603) 444-2661"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			msg, err := r.Render(context.Background(), name, Sample(name))
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if strings.TrimSpace(msg.Text) == "" {
				t.Fatal("no text part")
			}
			if strings.Contains(msg.Text, "<") && !strings.Contains(msg.Text, "<https://") {
				t.Errorf("markup left in the text part:\n%s", msg.Text)
			}
			if strings.Contains(msg.Text, "{{") || strings.Contains(msg.Text, "&#") ||
				strings.Contains(msg.Text, "&amp;") {
				t.Errorf("template or entity left in the text part:\n%s", msg.Text)
			}

			// Every value in the payload that the HTML shows is in the text.
			for _, v := range sampleValues(Sample(name)) {
				if strings.Contains(msg.HTML, htmlEscaped(v)) && !strings.Contains(msg.Text, v) {
					t.Errorf("the HTML shows %q and the text part does not:\n%s", v, msg.Text)
				}
			}
			if !strings.Contains(msg.Text, "(603) 444-2661") {
				t.Errorf("the footer's telephone number is missing:\n%s", msg.Text)
			}
		})
	}
}

// A label and its value stay on one line, and a button keeps its address.
func TestTheTextPartReadsAsALetter(t *testing.T) {
	r, err := New(Brand{SiteURL: "https://example.test"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	data := Sample(BookingConfirmation).(BookingConfirmationData)
	data.ManageURL = "https://example.test/booking/SAMPLE?t=abc"
	msg, err := r.Render(context.Background(), BookingConfirmation, data)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	for _, want := range []string{
		"Dear Sample Guest,\n\nThank you. Your room is booked",
		"Reference: SAMPLE\n",
		"Room: The Cornice Room\n",
		"Total for the stay: $325.50\n",
		"The balance of $162.75 will be charged automatically to the same card on",
		"View or cancel your booking\n",
		"https://example.test/booking/SAMPLE?t=abc",
	} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("the text part is missing %q:\n%s", want, msg.Text)
		}
	}
	if n := strings.Count(msg.Text, data.ManageURL); n != 1 {
		t.Errorf("the manage link appears %d times, want once:\n%s", n, msg.Text)
	}

	// A link whose address is not written out beside it gets it in brackets.
	got := plainText(`<p>Please <a href="https://example.test/x">pay here</a>.</p>`)
	if want := "Please pay here <https://example.test/x>.\n"; got != want {
		t.Errorf("plainText = %q, want %q", got, want)
	}
}

func sampleValues(p any) []string {
	var out []string
	switch d := p.(type) {
	case BookingConfirmationData:
		out = append(out, d.Code, d.GuestName, d.Checkin, d.Checkout, d.PaidNow, d.Total, d.BalanceDue, d.BalanceChargeOn, d.ManageURL)
		out = append(out, d.Rooms...)
	case OwnerNotificationData:
		out = append(out, d.Code, d.GuestName, d.GuestEmail, d.Checkin, d.Checkout, d.PaidNow, d.Total)
		out = append(out, d.Rooms...)
	case OwnerBalanceFailedData:
		out = append(out, d.Code, d.GuestName, d.GuestEmail, d.Checkin, d.Checkout, d.Outstanding)
	case BalanceReceiptData:
		out = append(out, d.Code, d.GuestName, d.Amount, d.Total, d.Checkin, d.Checkout)
	case BalanceFailedData:
		out = append(out, d.Code, d.GuestName, d.Outstanding, d.Checkin, d.Checkout)
	case CancellationRefundData:
		out = append(out, d.Code, d.GuestName, d.Refunded, d.Checkin, d.Checkout)
	case CheckoutReminderData:
		out = append(out, d.Code, d.GuestName, d.CheckoutTime)
	case OwnerRefundFailedData:
		out = append(out, d.Code, d.GuestName, d.GuestEmail, d.Checkin, d.Checkout, d.Amount)
	case RefundSentData:
		out = append(out, d.Code, d.GuestName, d.Refunded, d.Checkin, d.Checkout)
	case PaymentRequestData:
		out = append(out, d.Code, d.GuestName, d.Checkin, d.Checkout, d.Amount, d.Total, d.PayURL)
		out = append(out, d.Rooms...)
	}
	return out
}

func htmlEscaped(s string) string {
	return strings.NewReplacer("&", "&amp;", "'", "&#39;", "<", "&lt;", ">", "&gt;", `"`, "&#34;").Replace(s)
}

// The footer prints the site as its host, and the text part does not repeat
// it in brackets beside itself, whether or not some other link in the message
// happens to contain the same origin (UXEMAIL-3).
func TestTheFooterSiteIsWrittenOnce(t *testing.T) {
	for name, msg := range renderSamples(t, letterheadRenderer(t)) {
		if strings.Contains(msg.Text, "example.test <https://example.test>") {
			t.Errorf("%s: the footer's site is written twice:\n%s", name, msg.Text)
		}
		if !strings.Contains(msg.Text, "(603) 444-2661 · example.test\n") {
			t.Errorf("%s: the footer's second line is not the telephone and the site:\n%s", name, msg.Text)
		}
	}
	if got := plainText(`<p><a href="https://example.test/">example.test</a></p>`); got != "example.test\n" {
		t.Errorf("plainText = %q", got)
	}
}
