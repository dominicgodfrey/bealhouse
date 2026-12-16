package email

import (
	"context"
	"strings"
	"testing"
)

func renderWith(t *testing.T, name string, payload any) Message {
	t.Helper()
	msg, err := renderer(t, Brand{}).Render(context.Background(), name, payload)
	if err != nil {
		t.Fatalf("rendering %s: %v", name, err)
	}
	return msg
}

// A one-night stay is "1 night", never "1 nights", in every message that
// counts them (EMAIL-8). Manual bookings can be a single night. The messages
// with a panel give the count as its own row, the way the confirmation always
// has (UXEMAIL-3), so there is no plural to get wrong there.
func TestOneNightIsSingular(t *testing.T) {
	for _, c := range []struct {
		name    string
		payload any
		want    string
	}{
		{CheckoutReminder, CheckoutReminderData{Nights: "1", CheckoutTime: "11am"}, "enjoyed your night with us"},
		{OwnerNotification, OwnerNotificationData{Nights: "1", PaidNow: "$10.00"}, "Nights: 1\n"},
		{PaymentRequest, PaymentRequestData{Nights: "1"}, "Nights: 1\n"},
		{BookingConfirmation, BookingConfirmationData{Nights: "1"}, "Nights: 1\n"},
	} {
		msg := renderWith(t, c.name, c.payload)
		if strings.Contains(msg.HTML, "1 nights") || strings.Contains(msg.Text, "1 nights") {
			t.Errorf("%s says \"1 nights\"", c.name)
		}
		if !strings.Contains(msg.HTML, c.want) && !strings.Contains(msg.Text, c.want) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}

	if msg := renderWith(t, CheckoutReminder, CheckoutReminderData{Nights: "3", CheckoutTime: "11am"}); !strings.Contains(msg.Text, "your 3 nights with us") {
		t.Error("three nights lost their plural")
	}
}

// A cancellation that returns nothing says nothing about returning money
// (EMAIL-9); one that returns something still says how much.
func TestAZeroRefundIsNotAnnounced(t *testing.T) {
	zero := renderWith(t, CancellationRefund, CancellationRefundData{Refunded: "$0.00"}).HTML
	if strings.Contains(zero, "$0.00") || strings.Contains(zero, "returning") {
		t.Error("a cancellation with no refund still says money is being returned")
	}

	some := renderWith(t, CancellationRefund, CancellationRefundData{Refunded: "$157.83"}).HTML
	if !strings.Contains(some, "We are returning <strong>$157.83</strong>") {
		t.Error("a real refund is no longer stated")
	}
}

// Money(0) is what the templates compare against to recognise a booking made
// in the console; if its spelling changes, the branches above stop matching.
func TestTheTemplatesZeroIsMoneysZero(t *testing.T) {
	if Money(0) != "$0.00" {
		t.Fatalf("Money(0) = %q; the templates compare against \"$0.00\"", Money(0))
	}
}

// A booking the owner made by phone has had nothing taken. Neither message may
// say it was paid for, or show a $0.00 payment row (EMAIL-10).
func TestABookingWithNothingTakenIsNotCalledPaid(t *testing.T) {
	owner := renderWith(t, OwnerNotification, OwnerNotificationData{PaidNow: "$0.00", Total: "$500.00", Nights: "2"}).HTML
	for _, bad := range []string{"just been paid for", "Nothing needs doing", "Taken today"} {
		if strings.Contains(owner, bad) {
			t.Errorf("the owner's copy of a console booking says %q", bad)
		}
	}
	if !strings.Contains(owner, "Nothing has been paid yet") {
		t.Error("the owner's copy of a console booking does not say it is unpaid")
	}

	paid := renderWith(t, OwnerNotification, OwnerNotificationData{PaidNow: "$250.00", Total: "$500.00", Nights: "2"}).HTML
	if !strings.Contains(paid, "just been paid for") || !strings.Contains(paid, "Taken today") {
		t.Error("the owner's copy of a paid booking lost its payment")
	}

	guest := renderWith(t, BookingConfirmation, BookingConfirmationData{PaidNow: "$0.00", Total: "$500.00", BalanceDue: "$500.00"}).HTML
	if strings.Contains(guest, "Paid today") {
		t.Error("the guest's confirmation of a console booking shows a $0.00 payment")
	}
	if !strings.Contains(guest, "The total of <strong>$500.00</strong> is still to pay") {
		t.Error("the guest's confirmation of a console booking does not say the total is outstanding")
	}
	if strings.Contains(guest, "balance") {
		t.Error("the guest's confirmation of a console booking calls the whole stay a balance")
	}
}

// The departure email tells a guest who still owes money to settle it before
// leaving, and never that there is nothing to do; paid in full, it keeps the
// usual words. The text part says the same as the HTML.
func TestTheDepartureEmailAsksForAnOpenBalance(t *testing.T) {
	owed := renderWith(t, CheckoutReminder, CheckoutReminderData{
		Nights: "2", CheckoutTime: "11am", Outstanding: "$162.75",
	})
	for _, part := range []struct{ name, body string }{{"HTML", owed.HTML}, {"text", owed.Text}} {
		if !strings.Contains(part.body, "$162.75") || !strings.Contains(part.body, "Please settle it with us before you") {
			t.Errorf("%s part of an owed stay's departure email does not ask for the balance:\n%s", part.name, part.body)
		}
		if strings.Contains(part.body, "no need to do") {
			t.Errorf("%s part tells a guest who owes money there is nothing to do", part.name)
		}
	}

	paid := renderWith(t, CheckoutReminder, CheckoutReminderData{Nights: "2", CheckoutTime: "11am"})
	for _, part := range []struct{ name, body string }{{"HTML", paid.HTML}, {"text", paid.Text}} {
		if !strings.Contains(part.body, "no need to do") {
			t.Errorf("%s part of a paid stay's departure email lost its usual words", part.name)
		}
		if strings.Contains(part.body, "balance") {
			t.Errorf("%s part of a paid stay's departure email mentions a balance", part.name)
		}
	}
}
