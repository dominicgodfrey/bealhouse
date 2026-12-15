package console_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bealhouse/internal/booking"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
	"bealhouse/internal/push"
	"bealhouse/internal/testdb"
)

// intentOf is the intent a client secret belongs to, read the way Stripe.js
// reads it.
func intentOf(secret string) string {
	id, _, _ := strings.Cut(secret, "_secret_")
	return id
}

// openBoth opens the two payments a refused balance can be settled by: the
// owner's card form and the guest's emailed link. They are separate intents.
func openBoth(t *testing.T, ctx context.Context, o *console.Ops, q *db.Queries, gw payments.Gateway, code string) (moto, link string, amount int64) {
	t.Helper()

	card, err := o.CollectByCard(ctx, code)
	if err != nil {
		t.Fatalf("keying a card in: %v", err)
	}
	opened, err := payments.Open(ctx, q, gw, code)
	if err != nil {
		t.Fatalf("opening the guest's link: %v", err)
	}
	if intentOf(card.ClientSecret) == opened.IntentID {
		t.Fatal("the card form and the link share an intent; this test is about two")
	}
	return intentOf(card.ClientSecret), opened.IntentID, opened.AmountCents
}

func balancePaid(code, intent string, amount int64) payments.Charge {
	return payments.Charge{
		BookingCode: code,
		StripeID:    intent,
		EventID:     "evt_" + intent,
		Kind:        payments.KindBalance,
		AmountCents: amount,
	}
}

// A refused balance paid twice — the owner keying the guest's card in while
// the guest pays the emailed link — keeps the stay as it was and sends the
// second payment back whole, from the intent that took it, with a word to the
// inn and no second receipt. A late cancellation afterwards still keeps the
// deposit: the policy works from what the stay was paid, not from both.
func TestARefusedBalancePaidTwiceSendsTheSecondBack(t *testing.T) {
	_, tx := ops(t)
	ctx := context.Background()
	q := db.New(tx)
	fake := gateway.NewFake()
	o := console.New(tx, nil, letterhead, console.Processor{Gateway: fake, Fake: true})
	made := refusedStay(t, tx)

	moto, link, balance := openBoth(t, ctx, o, q, fake, made.Code)

	if _, err := payments.RecordCharge(ctx, tx, balancePaid(made.Code, moto, balance)); err != nil {
		t.Fatalf("recording the owner's card: %v", err)
	}
	if _, err := payments.RecordCharge(ctx, tx, balancePaid(made.Code, link, balance)); err != nil {
		t.Fatalf("recording the guest's link: %v", err)
	}

	after, err := q.GetBookingForPayment(ctx, made.Code)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if after.Status != booking.StatusConfirmed {
		t.Errorf("the stay is %s, want it left confirmed", after.Status)
	}
	if got := queuedRefundAmounts(t, tx, made.Code); len(got) != 1 || got[0] != balance {
		t.Fatalf("refunds queued %v, want one of %d", got, balance)
	}
	if got := queuedMail(t, tx, email.BalanceReceipt, made.Code); len(got) != 1 {
		t.Errorf("%d balance receipts, want 1", len(got))
	}
	var notices int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'tag' = $2", push.JobKind, made.Code+"-overpaid",
	).Scan(&notices); err != nil {
		t.Fatalf("counting notices: %v", err)
	}
	if notices != 1 {
		t.Errorf("%d notices to the inn, want 1", notices)
	}

	// The quote a late cancellation would get keeps the deposit, as it would
	// had the balance been paid once.
	late, err := payments.RefundFor(ctx, q, made.Code, day(197))
	if err != nil {
		t.Fatalf("quoting: %v", err)
	}
	if want := made.Quote.TotalCents - made.Quote.DepositCents; late.RefundCents != want {
		t.Errorf("a late cancellation would return %d, want the %d balance", late.RefundCents, want)
	}

	// The job sends it from the second payment, not the deposit's card.
	var payload []byte
	if err := tx.QueryRow(ctx,
		"SELECT payload FROM jobs WHERE kind = $1 AND payload->>'code' = $2", payments.RefundJobKind, made.Code,
	).Scan(&payload); err != nil {
		t.Fatalf("reading the refund job: %v", err)
	}
	if err := payments.RefundJob(tx, fake)(ctx, payload); err != nil {
		t.Fatalf("running the refund: %v", err)
	}
	var from string
	var sent int64
	if err := tx.QueryRow(ctx,
		"SELECT refund_of, amount_cents FROM payments WHERE booking_id = $1 AND kind = 'refund'", after.ID,
	).Scan(&from, &sent); err != nil {
		t.Fatalf("reading the refund: %v", err)
	}
	if from != link || sent != balance {
		t.Errorf("refunded %d from %s, want %d from the second payment %s", sent, from, balance, link)
	}

	// No receipt for the second payment, but a word once it has gone back
	// (decision #34), naming it.
	mail := queuedMail(t, tx, email.RefundSent, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d refund emails, want 1", len(mail))
	}
	if data, _ := mail[0]["data"].(map[string]any); data["Refunded"] != email.Money(balance) {
		t.Errorf("the refund email names %v, want %s", data["Refunded"], email.Money(balance))
	}
}

// Both payments landing at the same instant. The booking's row lock puts one
// behind the other, so exactly one of them is the excess, whichever it is.
func TestARefusedBalancePaidTwiceAtOnceSendsOneBack(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()
	fake := gateway.NewFake()
	o := console.New(pool, nil, letterhead, console.Processor{Gateway: fake, Fake: true})

	for round := range 10 {
		code, _ := committedPaidStay(t, ctx, pool)
		if _, err := pool.Exec(ctx,
			"UPDATE bookings SET balance_charge_failed_at = now() WHERE code = $1", code,
		); err != nil {
			t.Fatalf("flagging the refusal: %v", err)
		}
		moto, link, balance := openBoth(t, ctx, o, db.New(pool), fake, code)

		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		for i, intent := range []string{moto, link} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = payments.RecordCharge(ctx, pool, balancePaid(code, intent, balance))
			}()
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: recording: %v", round, err)
			}
		}

		refunds := committedRefunds(t, ctx, pool, code)
		if len(refunds) != 1 || refunds[0].AmountCents != balance ||
			(refunds[0].From != moto && refunds[0].From != link) {
			t.Errorf("round %d: refunds queued %+v, want one of %d from one of the two payments", round, refunds, balance)
		}
		var receipts int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'template' = $2 AND payload->'data'->>'Code' = $3",
			email.JobKind, email.BalanceReceipt, code,
		).Scan(&receipts); err != nil {
			t.Fatalf("counting receipts: %v", err)
		}
		if receipts != 1 {
			t.Errorf("round %d: %d balance receipts, want 1", round, receipts)
		}
		removeStay(ctx, pool, code)
	}
}

type queuedRefund struct {
	AmountCents int64  `json:"amountCents"`
	From        string `json:"from"`
}

func committedRefunds(t *testing.T, ctx context.Context, pool *pgxpool.Pool, code string) []queuedRefund {
	t.Helper()
	rows, err := pool.Query(ctx,
		"SELECT payload FROM jobs WHERE kind = $1 AND payload->>'code' = $2", payments.RefundJobKind, code)
	if err != nil {
		t.Fatalf("reading refunds: %v", err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("reading refunds: %v", err)
	}
	out := make([]queuedRefund, len(payloads))
	for i, p := range payloads {
		if err := json.Unmarshal(p, &out[i]); err != nil {
			t.Fatalf("decoding a refund: %v", err)
		}
	}
	return out
}
