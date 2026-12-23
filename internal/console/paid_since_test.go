package console_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/payments"
)

// letterbox is an email.Sender that keeps what it was given.
type letterbox struct{ mail []email.Message }

func (l *letterbox) Send(_ context.Context, _ string, msg email.Message) error {
	l.mail = append(l.mail, msg)
	return nil
}

// goesOut sends a booking's one queued letter of this kind the way the job
// runner does, against the real store, and hands back what left.
func goesOut(t *testing.T, tx pgx.Tx, template, code string) []email.Message {
	t.Helper()
	r, err := email.New(email.Brand{}, db.New(tx))
	if err != nil {
		t.Fatalf("building the renderer: %v", err)
	}
	queued := queuedMail(t, tx, template, code)
	if len(queued) != 1 {
		t.Fatalf("%d %s letters queued, want 1", len(queued), template)
	}
	payload, err := json.Marshal(queued[0])
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	box := &letterbox{}
	if err := r.Handler(box)(context.Background(), payload); err != nil {
		t.Fatalf("handling: %v", err)
	}
	return box.mail
}

// paidByPhone is the owner keying the guest's card in for the whole stay.
func paidByPhone(t *testing.T, tx pgx.Tx, code string, cents int64) {
	t.Helper()
	if _, err := payments.RecordCharge(context.Background(), tx, payments.Charge{
		BookingCode: code, StripeID: "pi_moto_" + code, Kind: payments.KindBalance, AmountCents: cents,
	}); err != nil {
		t.Fatalf("recording the payment: %v", err)
	}
}

// The owner takes a booking on the telephone and chooses "card": the stay is
// written, its confirmation queued, and the next screen is the card form. The
// runner sends mail when it next looks, so a guest who reads their card out promptly
// has often paid before the confirmation leaves. It must not then tell them the
// total is still to pay. The confirmation itself still has to go: it is the
// message they keep, and it carries the manage link.
func TestAPhoneBookingPaidBeforeItsConfirmationLeavesIsNotToldItOwes(t *testing.T) {
	o, tx := ops(t)
	in := manual(t, firstRoomSlug(t, tx), 60, 62)
	in.Payment = "card"
	made, err := o.CreateBooking(context.Background(), in)
	if err != nil {
		t.Fatalf("taking the booking: %v", err)
	}
	paidByPhone(t, tx, made.Code, made.Quote.TotalCents)

	mail := goesOut(t, tx, email.BookingConfirmation, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d confirmations went out, want 1", len(mail))
	}
	text := strings.Join(strings.Fields(mail[0].Text), " ")
	if strings.Contains(text, "still to pay") {
		t.Errorf("a guest who has paid in full is told money is still to pay:\n%s", mail[0].Text)
	}
	if !strings.Contains(text, "Your stay is paid in full.") {
		t.Errorf("the confirmation does not say the stay is paid:\n%s", mail[0].Text)
	}
}

// The bill the guest asked to have emailed, still in the queue when they ring
// back and pay by telephone, is not then sent.
func TestABillPaidByTelephoneMeanwhileIsNotSent(t *testing.T) {
	o, tx := ops(t)
	in := manual(t, firstRoomSlug(t, tx), 64, 66)
	in.Payment = "link"
	made, err := o.CreateBooking(context.Background(), in)
	if err != nil {
		t.Fatalf("taking the booking: %v", err)
	}
	if got := goesOut(t, tx, email.PaymentRequest, made.Code); len(got) != 1 {
		t.Fatalf("the bill went out %d times while the stay was owed, want 1", len(got))
	}
	paidByPhone(t, tx, made.Code, made.Quote.TotalCents)
	if got := goesOut(t, tx, email.PaymentRequest, made.Code); len(got) != 0 {
		t.Errorf("a bill for %s was sent after it was paid", email.Money(made.Quote.TotalCents))
	}
}
