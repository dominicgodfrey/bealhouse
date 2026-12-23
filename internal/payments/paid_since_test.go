package payments

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
)

// letterbox is an email.Sender that keeps each message with who it went to.
type letterbox struct{ mail []letter }

type letter struct {
	to  string
	msg email.Message
}

func (l *letterbox) Send(_ context.Context, to string, msg email.Message) error {
	l.mail = append(l.mail, letter{to, msg})
	return nil
}

// sendQueued runs the booking's queued letters with one template through the
// real sender, against the real store: the backlog going out once the provider
// is back.
func sendQueued(t *testing.T, ctx context.Context, q *db.Queries, tx pgx.Tx, template, code string) []letter {
	t.Helper()
	r, err := email.New(email.Brand{}, q)
	if err != nil {
		t.Fatalf("building the renderer: %v", err)
	}
	queued := queuedMail(t, ctx, tx, template, code)
	if len(queued) != 1 {
		t.Fatalf("%d %s letters queued, want 1", len(queued), template)
	}
	payload, err := json.Marshal(queued[0])
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	box := &letterbox{}
	if err := r.Handler(box)(ctx, payload); err != nil {
		t.Fatalf("handling: %v", err)
	}
	return box.mail
}

// A letter about money still owed waits in the queue while the provider is
// down. By the time it goes, the owner has rung the guest and keyed a card in.
// "We tried to take the remaining $162.75 and the payment was declined", to a
// guest who has just paid it, is the same contradiction decision #33 drops for
// a stay cancelled since.
func TestARefusedBalancePaidSinceIsNotAskedForAgain(t *testing.T) {
	ctx, q, tx := setup(t)
	code, balance, total := dueForCharge(t, ctx, tx)

	if _, err := chargeBalances(ctx, q, tx, &offSession{decline: true, declined: "pi_declined"},
		day(0), "owner@example.test"); err != nil {
		t.Fatalf("the refused charge: %v", err)
	}

	// Still owed: both go.
	for _, template := range []string{email.BalanceFailed, email.OwnerBalanceFailed} {
		if got := sendQueued(t, ctx, q, tx, template, code); len(got) != 1 {
			t.Errorf("%s: sent %d times while the balance is owed, want 1", template, len(got))
		}
	}

	if _, err := RecordCharge(ctx, tx, Charge{
		BookingCode: code, StripeID: "pi_keyed_in", Kind: KindBalance, AmountCents: balance,
	}); err != nil {
		t.Fatalf("the card keyed in: %v", err)
	}
	if paid := state(t, ctx, q, code).AmountPaidCents; paid != total {
		t.Fatalf("paid %d of %d", paid, total)
	}

	for _, template := range []string{email.BalanceFailed, email.OwnerBalanceFailed} {
		for _, l := range sendQueued(t, ctx, q, tx, template, code) {
			t.Errorf("%s: sent to %s after the balance was paid, subject %q", template, l.to, l.msg.Subject)
		}
	}
}
