package booking

import (
	"context"
	"strings"
	"testing"

	"bealhouse/internal/email"
)

// letterbox is an email.Sender that keeps what it was given.
type letterbox struct{ mail []email.Message }

func (l *letterbox) Send(_ context.Context, _ string, msg email.Message) error {
	l.mail = append(l.mail, msg)
	return nil
}

// The departure note is queued at 7am saying what is still owed. If the guest
// settles at the desk before it leaves the queue, it goes out as the ordinary
// goodbye: not dropped, since it is also when checkout is, and not asking for
// money they have just handed over.
func TestADepartureNoteDoesNotAskForWhatWasPaidSince(t *testing.T) {
	ctx, q, b := setup(t)
	made := leaving(t, ctx, b)
	// Leaving today, so the note is still inside its day when it goes.
	if _, err := conn(t, b).Exec(ctx,
		"UPDATE bookings SET checkin = $2, checkout = $3 WHERE code = $1", made.Code, day(-2), day(0)); err != nil {
		t.Fatalf("moving the stay: %v", err)
	}
	if _, err := SendCheckoutEmails(ctx, q, b, day(0)); err != nil {
		t.Fatalf("the 7am scan: %v", err)
	}
	var payload []byte
	if err := conn(t, b).QueryRow(ctx, `
		SELECT payload FROM jobs WHERE kind = $1 AND payload->'data'->>'Code' = $2`,
		email.JobKind, made.Code).Scan(&payload); err != nil {
		t.Fatalf("reading the queued note: %v", err)
	}

	r, err := email.New(email.Brand{}, q)
	if err != nil {
		t.Fatalf("building the renderer: %v", err)
	}
	send := func() string {
		t.Helper()
		box := &letterbox{}
		if err := r.Handler(box)(ctx, payload); err != nil {
			t.Fatalf("handling: %v", err)
		}
		if len(box.mail) != 1 {
			t.Fatalf("%d departure notes went out, want 1", len(box.mail))
		}
		return strings.Join(strings.Fields(box.mail[0].Text), " ")
	}

	if text := send(); !strings.Contains(text, email.Money(made.Quote.TotalCents)+" is still open") {
		t.Errorf("the note does not name what is owed: %s", text)
	}

	if _, err := conn(t, b).Exec(ctx,
		"UPDATE bookings SET amount_paid_cents = total_cents WHERE code = $1", made.Code); err != nil {
		t.Fatalf("paying at the desk: %v", err)
	}
	if text := send(); strings.Contains(text, "still open") {
		t.Errorf("a guest who has settled is asked to settle before they leave: %s", text)
	}
}
