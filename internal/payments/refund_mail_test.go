package payments

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/email"
)

// These are decision #34: a refund no other message names gets one short email
// once it is sent, and a refund some other letter already names gets nothing
// more.

// refundSent reads back the refund_sent emails queued for one booking.
func refundSent(t *testing.T, ctx context.Context, tx pgx.Tx, code string) []map[string]any {
	t.Helper()
	return queuedMail(t, ctx, tx, email.RefundSent, code)
}

// refundIDs is what a queued refund_sent envelope lists as the refunds it
// announces.
func refundIDs(t *testing.T, env map[string]any) []string {
	t.Helper()
	raw, _ := env["refunds"].([]any)
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		s, _ := r.(string)
		out = append(out, s)
	}
	return out
}

// The console's goodwill refund: queued with nothing said, and the guest is
// told once the processor has taken it, with the amount and the card it went
// to, in the same transaction that recorded it.
func TestAManualRefundTellsTheGuestOnceItIsSent(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := QueueManualRefund(ctx, q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	if got := refundSent(t, ctx, tx, made.Code); len(got) != 0 {
		t.Fatalf("%d refund emails before the refund was sent, want none", len(got))
	}

	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)

	mail := refundSent(t, ctx, tx, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d refund emails, want 1", len(mail))
	}
	if got := field(t, mail[0], "Refunded"); got != email.Money(2000) {
		t.Errorf("the email names %s, want %s", got, email.Money(2000))
	}
	if to, _ := mail[0]["to"].(string); to != "ada@example.com" {
		t.Errorf("sent to %q, want the guest", to)
	}
	id, _ := gw.lastID()
	if ids := refundIDs(t, mail[0]); len(ids) != 1 || ids[0] != id {
		t.Errorf("the email lists refunds %v, want [%s]", ids, id)
	}
	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 0 {
		t.Errorf("%d cancellation emails for a refund that cancelled nothing", len(got))
	}

	// The job running again — the runner lost its answer — sends nothing and
	// tells nobody anything twice.
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	if got := refundSent(t, ctx, tx, made.Code); len(got) != 1 {
		t.Errorf("%d refund emails after the job ran again, want 1", len(got))
	}
}

// The words a guest reads, through the shipped template.
func TestTheRefundEmailSaysWhereAndWhen(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if err := QueueManualRefund(ctx, q, made.Code, 2000, "goodwill-0001"); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	runQueuedRefunds(t, ctx, tx, &refunder{}, made.Code)

	var found bool
	for _, m := range mailFor(t, ctx, tx, made.Code) {
		if m.Template != email.RefundSent {
			continue
		}
		found = true
		for _, want := range []string{"$20.00", "the card you paid with", "5 to 10 business days"} {
			if !strings.Contains(m.Text, want) {
				t.Errorf("the refund email does not say %q: %s", want, m.Text)
			}
		}
	}
	if !found {
		t.Fatal("no refund email")
	}
}

// A refund across two payments goes back as two slices, and the guest gets
// one email naming all of it — including when the second slice failed at the
// processor and was only sent by the retry.
func TestARefundSentInSlicesIsAnnouncedOnceForTheWhole(t *testing.T) {
	ctx, q, tx := setup(t)
	code, balance, total := dueForCharge(t, ctx, tx)
	if _, err := ChargeBalances(ctx, q, tx, &offSession{}, day(0)); err != nil {
		t.Fatalf("charging the balance: %v", err)
	}
	target := total - balance + 500

	if err := QueueManualRefund(ctx, q, code, target, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}

	runQueuedRefunds(t, ctx, tx, &refunder{}, code)
	mail := refundSent(t, ctx, tx, code)
	if len(mail) != 1 {
		t.Fatalf("%d refund emails for one refund in two slices, want 1", len(mail))
	}
	if got := field(t, mail[0], "Refunded"); got != email.Money(target) {
		t.Errorf("the email names %s, want the whole %s", got, email.Money(target))
	}
	if ids := refundIDs(t, mail[0]); len(ids) != 2 {
		t.Errorf("the email lists %v, want both slices", ids)
	}
}

func TestARetriedRefundIsAnnouncedOnceForTheWhole(t *testing.T) {
	ctx, q, tx := setup(t)
	code, balance, total := dueForCharge(t, ctx, tx)
	if _, err := ChargeBalances(ctx, q, tx, &offSession{}, day(0)); err != nil {
		t.Fatalf("charging the balance: %v", err)
	}
	target := total - balance + 500

	if err := QueueManualRefund(ctx, q, code, target, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	jobs := queuedRefundJobs(t, ctx, tx, code)
	if len(jobs) != 1 || !jobs[0].Announce {
		t.Fatalf("queued %+v, want one refund the guest is told about", jobs)
	}
	p := jobs[0]

	// The processor goes away after the first slice.
	if err := refund(ctx, tx, &failSecond{}, code, p.Request, p.AmountCents, p.From, p.Announce); err == nil {
		t.Fatal("the second slice failed and the job reported success")
	}
	if got := refundSent(t, ctx, tx, code); len(got) != 0 {
		t.Fatalf("%d refund emails with half the refund sent, want none yet", len(got))
	}

	if err := refund(ctx, tx, &refunder{}, code, p.Request, p.AmountCents, p.From, p.Announce); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	mail := refundSent(t, ctx, tx, code)
	if len(mail) != 1 {
		t.Fatalf("%d refund emails after the retry, want 1", len(mail))
	}
	if got := field(t, mail[0], "Refunded"); got != email.Money(target) {
		t.Errorf("the email names %s, want the whole %s", got, email.Money(target))
	}

	// And once more, everything already recorded: nothing new.
	if err := refund(ctx, tx, &refunder{}, code, p.Request, p.AmountCents, p.From, p.Announce); err != nil {
		t.Fatalf("the third run: %v", err)
	}
	if got := refundSent(t, ctx, tx, code); len(got) != 1 {
		t.Errorf("%d refund emails after a third run, want 1", len(got))
	}
}

// Paid twice (decision #30): the second payment goes back on its own, the
// guest's receipt does not mention it, and the refund email does.
func TestASecondPaymentSentBackIsAnnounced(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	for _, intent := range []string{"pi_balance_a_" + made.Code, "pi_balance_b_" + made.Code} {
		if _, err := RecordCharge(ctx, tx, Charge{
			BookingCode: made.Code,
			StripeID:    intent,
			Kind:        KindBalance,
			AmountCents: made.Quote.BalanceCents,
		}); err != nil {
			t.Fatalf("recording %s: %v", intent, err)
		}
	}
	if got := refundSent(t, ctx, tx, made.Code); len(got) != 0 {
		t.Fatalf("%d refund emails before the refund was sent, want none", len(got))
	}

	runQueuedRefunds(t, ctx, tx, &refunder{}, made.Code)
	mail := refundSent(t, ctx, tx, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d refund emails for the second payment, want 1", len(mail))
	}
	if got := field(t, mail[0], "Refunded"); got != email.Money(made.Quote.BalanceCents) {
		t.Errorf("the email names %s, want the %s paid twice", got, email.Money(made.Quote.BalanceCents))
	}
}

// A cancellation names its refund in its own letter. The refund going out
// afterwards is not a second message.
func TestACancellationsRefundIsNotAnnouncedTwice(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)

	if _, err := Cancel(ctx, tx, made.Code, day(stayStart-30)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	runQueuedRefunds(t, ctx, tx, &refunder{}, made.Code)

	if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 1 {
		t.Errorf("%d cancellation emails, want 1", len(got))
	}
	if got := refundSent(t, ctx, tx, made.Code); len(got) != 0 {
		t.Errorf("%d refund emails beside the cancellation's own, want none", len(got))
	}
}

// The room lost while the guest paid (decision #24), and a balance that landed
// after the guest cancelled: each has its own letter naming the refund, so the
// refund going out adds nothing.
func TestARefundALetterAlreadyNamesIsNotAnnouncedTwice(t *testing.T) {
	t.Run("room lost", func(t *testing.T) {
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
		runQueuedRefunds(t, ctx, tx, &refunder{}, made.Code)

		if got := queuedMail(t, ctx, tx, email.CancellationRefund, made.Code); len(got) != 1 {
			t.Errorf("%d letters about the lost room, want 1", len(got))
		}
		if got := refundSent(t, ctx, tx, made.Code); len(got) != 0 {
			t.Errorf("%d refund emails beside the letter, want none", len(got))
		}
	})

	t.Run("paid after cancelling", func(t *testing.T) {
		ctx, _, tx := setup(t)
		code, balance, _ := dueForCharge(t, ctx, tx)
		if _, err := Cancel(ctx, tx, code, day(stayStart-30)); err != nil {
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
		runQueuedRefunds(t, ctx, tx, &refunder{}, code)

		if got := queuedMail(t, ctx, tx, email.CancellationRefund, code); len(got) != 2 {
			t.Errorf("%d letters, want the cancellation's and the late payment's", len(got))
		}
		if got := refundSent(t, ctx, tx, code); len(got) != 0 {
			t.Errorf("%d refund emails beside the letters, want none", len(got))
		}
	})
}
