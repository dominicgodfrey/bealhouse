package email

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
)

// stays is a store that also knows which bookings are still on.
type stays map[string]string

func (stays) GetEmailTemplate(context.Context, string) (db.EmailTemplate, error) {
	return db.EmailTemplate{}, pgx.ErrNoRows
}

func (s stays) GetBookingForPayment(_ context.Context, code string) (db.GetBookingForPaymentRow, error) {
	status, ok := s[code]
	if !ok {
		return db.GetBookingForPaymentRow{}, pgx.ErrNoRows
	}
	return db.GetBookingForPaymentRow{Code: code, Status: status, TotalCents: 32550}, nil
}

func handle(t *testing.T, r *Renderer, env Envelope) *recorder {
	t.Helper()
	payload, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	sender := &recorder{}
	if err := r.Handler(sender)(context.Background(), payload); err != nil {
		t.Fatalf("handling: %v", err)
	}
	return sender
}

// A queue that has been held — the provider down for a day, or a deploy with
// no key — sends everything at once when it clears. "Leaving us today" for a
// stay that left last week is not one of the things that should go.
func TestAMessagePastItsDayIsDropped(t *testing.T) {
	r := renderer(t, Brand{})
	yesterday := time.Now().Add(-24 * time.Hour)
	later := time.Now().Add(time.Hour)

	stale := handle(t, r, Envelope{
		To: "ada@example.com", Template: CheckoutReminder,
		Data: Sample(CheckoutReminder), NotAfter: &yesterday,
	})
	if len(stale.sent) != 0 {
		t.Errorf("a departure note past its day was sent")
	}

	fresh := handle(t, r, Envelope{
		To: "ada@example.com", Template: CheckoutReminder,
		Data: Sample(CheckoutReminder), NotAfter: &later,
	})
	if len(fresh.sent) != 1 {
		t.Errorf("a departure note still in its day was not sent")
	}
}

// A message that assumes the stay is going ahead is not sent once it is not:
// a pay link, or "your room is still yours", landing after "your booking has
// been cancelled".
func TestAMessageForAStayCancelledSinceIsDropped(t *testing.T) {
	r, err := New(Brand{}, stays{
		"BH-GONE22": "cancelled",
		"BH-LIVE22": "confirmed",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	gone := Sample(PaymentRequest).(PaymentRequestData)
	gone.Code = "BH-GONE22"
	if got := handle(t, r, Envelope{
		To: "ada@example.com", Template: PaymentRequest, Data: gone, Stay: gone.Code,
	}); len(got.sent) != 0 {
		t.Error("a pay link for a cancelled stay was sent")
	}

	live := Sample(PaymentRequest).(PaymentRequestData)
	live.Code = "BH-LIVE22"
	if got := handle(t, r, Envelope{
		To: "ada@example.com", Template: PaymentRequest, Data: live, Stay: live.Code,
	}); len(got.sent) != 1 {
		t.Error("a pay link for a stay still on was not sent")
	}

	// The cancellation itself is never held back by this: it carries no Stay.
	if got := handle(t, r, Envelope{
		To: "ada@example.com", Template: CancellationRefund, Data: Sample(CancellationRefund),
	}); len(got.sent) != 1 {
		t.Error("a message about no stay in particular was not sent")
	}
}

// refunds is a store that also knows which refunds have come back undelivered.
type refunds map[string]bool

func (refunds) GetEmailTemplate(context.Context, string) (db.EmailTemplate, error) {
	return db.EmailTemplate{}, pgx.ErrNoRows
}

func (f refunds) AnyRefundFailed(_ context.Context, ids []string) (bool, error) {
	for _, id := range ids {
		if f[id] {
			return true, nil
		}
	}
	return false, nil
}

// "A refund is on its way" for a refund that has since failed is not sent
// (decision #34): the inn deals with that guest itself.
func TestARefundEmailForARefundThatFailedIsDropped(t *testing.T) {
	r, err := New(Brand{}, refunds{"re_failed": true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if got := handle(t, r, Envelope{
		To: "ada@example.com", Template: RefundSent, Data: Sample(RefundSent),
		Refunds: []string{"re_fine", "re_failed"},
	}); len(got.sent) != 0 {
		t.Error("a refund email was sent for a refund that failed")
	}

	if got := handle(t, r, Envelope{
		To: "ada@example.com", Template: RefundSent, Data: Sample(RefundSent),
		Refunds: []string{"re_fine"},
	}); len(got.sent) != 1 {
		t.Error("a refund email for a refund still sent was not sent")
	}
}

// Every message that says what a stay still owes says what it owes when it
// goes, not when it was queued. A new one that names an amount owed has to be
// listed beside the others, or it can ask for money that has been paid.
func TestEveryMessageNamingWhatIsOwedIsReadAgain(t *testing.T) {
	for _, name := range Names() {
		data := reflect.TypeOf(Sample(name))
		if data == nil {
			continue
		}
		for _, field := range []string{"BalanceDue", "Outstanding"} {
			if _, has := data.FieldByName(field); has && owed[name].field != field {
				t.Errorf("%s names %s and is not read again before it goes", name, field)
			}
		}
		if says, listed := owed[name]; listed {
			if _, has := data.FieldByName(says.field); !has {
				t.Errorf("%s has no field %s to read again", name, says.field)
			}
		}
	}
}
