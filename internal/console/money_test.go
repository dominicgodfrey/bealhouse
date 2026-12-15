package console_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
)

// websiteStay is a stay booked on the website at window+200: deposit paid, card
// saved, balance scheduled for its T-7 — the shape every cancel, refund and
// collect on the console is really about.
func websiteStay(t *testing.T, tx pgx.Tx) booking.Booking {
	t.Helper()
	ctx := context.Background()
	name, mail, phone := guest(t)

	made, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug:         firstRoomSlug(t, tx),
		Checkin:          day(200),
		Checkout:         day(203),
		Guests:           2,
		Guest:            booking.Guest{Name: name, Email: mail, Phone: phone},
		AcceptedPolicies: true,
	})
	if err != nil {
		t.Fatalf("holding a room: %v", err)
	}
	if _, err := payments.RecordCharge(ctx, tx, payments.Charge{
		BookingCode:     made.Code,
		StripeID:        "pi_deposit_" + made.Code,
		Kind:            payments.KindDeposit,
		AmountCents:     made.Quote.DepositCents,
		CustomerID:      "cus_saved",
		PaymentMethodID: "pm_saved",
	}); err != nil {
		t.Fatalf("recording the deposit: %v", err)
	}
	return made
}

// queuedRefundAmounts reads back the refunds waiting for one booking.
func queuedRefundAmounts(t *testing.T, tx pgx.Tx, code string) []int64 {
	t.Helper()

	rows, err := tx.Query(context.Background(), `
		SELECT coalesce((payload->>'amountCents')::bigint, 0)
		FROM jobs WHERE kind = $1 AND payload->>'code' = $2 ORDER BY id`,
		payments.RefundJobKind, code)
	if err != nil {
		t.Fatalf("reading queued refunds: %v", err)
	}
	defer rows.Close()

	var out []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scanning: %v", err)
		}
		out = append(out, n)
	}
	return out
}

// "Refund without cancelling" sends money and leaves the room the guest's, and
// a second one is capped at what is left rather than at the gross — which a
// refund never reduces, so checking against it let an owner queue a refund the
// processor would refuse.
func TestAManualRefundLeavesTheStayBookedAndStopsAtWhatIsLeft(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	made := websiteStay(t, tx)
	dep := made.Quote.DepositCents

	if err := o.Refund(ctx, made.Code, 2000); err != nil {
		t.Fatalf("refunding $20: %v", err)
	}

	detail, err := o.Booking(ctx, made.Code, day(170))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}
	if detail.Stay.Status != booking.StatusConfirmed || !detail.Cancellable {
		t.Errorf("status %q cancellable=%v after a manual refund, want the stay still confirmed and cancellable",
			detail.Stay.Status, detail.Cancellable)
	}
	if detail.RefundableCents != dep-2000 {
		t.Errorf("refundable %d, want the %d left after the queued $20", detail.RefundableCents, dep-2000)
	}

	var bad console.BadRequest
	if err := o.Refund(ctx, made.Code, dep-2000+1); !errors.As(err, &bad) {
		t.Errorf("refunding a cent more than is left: err = %v, want a BadRequest", err)
	}
	if err := o.Refund(ctx, made.Code, dep-2000); err != nil {
		t.Errorf("refunding exactly what is left: %v", err)
	}
	if got := queuedRefundAmounts(t, tx, made.Code); len(got) != 2 || got[0] != 2000 || got[1] != dep-2000 {
		t.Errorf("queued %v, want both refunds, each as asked", got)
	}
	if got := queuedMail(t, tx, email.CancellationRefund, made.Code); len(got) != 0 {
		t.Errorf("%d cancellation emails for a stay nobody cancelled", len(got))
	}
}

// Cancelling from the console is the guest's own arithmetic, run for them: the
// room back on sale, the policy's refund queued, the guest told that figure.
func TestCancellingFromTheConsoleRefundsByThePolicyAndFreesTheRoom(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	made := websiteStay(t, tx)

	quoted, err := o.Booking(ctx, made.Code, day(170))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}
	if quoted.Refund == nil {
		t.Fatal("no refund quoted for a stay a month out")
	}

	got, err := o.Cancel(ctx, made.Code, day(170), nil)
	if err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	if got.RefundCents != quoted.Refund.RefundCents || got.Late {
		t.Errorf("cancelled for %+v, want the %d quoted, in time", got, quoted.Refund.RefundCents)
	}
	if got.RefundCents <= 0 || got.RefundCents >= made.Quote.DepositCents {
		t.Errorf("refund %d, want the deposit less the processor's cut", got.RefundCents)
	}

	if q := queuedRefundAmounts(t, tx, made.Code); len(q) != 1 || q[0] != got.RefundCents {
		t.Errorf("queued %v, want one refund of %d", q, got.RefundCents)
	}
	mail := queuedMail(t, tx, email.CancellationRefund, made.Code)
	if len(mail) != 1 || field(t, mail[0], "Refunded") != email.Money(got.RefundCents) {
		t.Errorf("guest told %v, want one message naming %s", mail, email.Money(got.RefundCents))
	}

	var held int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM room_occupancy o JOIN bookings b ON b.id = o.booking_id
		WHERE b.code = $1`, made.Code).Scan(&held); err != nil {
		t.Fatalf("reading occupancy: %v", err)
	}
	if held != 0 {
		t.Errorf("%d occupancy rows left on a cancelled stay, want the room back on sale", held)
	}

	// The second press of a cancel whose answer was lost says it is done, not
	// that it could not be (P3-OWNER-7).
	_, err = o.Cancel(ctx, made.Code, day(170), nil)
	refusal(t, err, "already been cancelled")
}

// On or after the arrival day a cancellation is refused: what a no-show or a
// cut-short stay is worth is a manual refund, not decision #9's arithmetic.
func TestTheConsoleWillNotCancelAStayThatHasBegun(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	made := websiteStay(t, tx)

	var bad console.BadRequest
	if _, err := o.Cancel(ctx, made.Code, day(200), nil); !errors.As(err, &bad) {
		t.Fatalf("cancelling on the arrival day: err = %v, want a BadRequest", err)
	}
	detail, err := o.Booking(ctx, made.Code, day(200))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}
	if detail.Cancellable || detail.Stay.Status != booking.StatusConfirmed {
		t.Errorf("cancellable=%v status=%q on the arrival day, want not cancellable and still confirmed",
			detail.Cancellable, detail.Stay.Status)
	}
}

// refusedStay is a website stay whose T-7 charge the card refused.
func refusedStay(t *testing.T, tx pgx.Tx) booking.Booking {
	t.Helper()
	ctx := context.Background()
	made := websiteStay(t, tx)

	if _, err := tx.Exec(ctx,
		"UPDATE bookings SET balance_charge_at = $2 WHERE code = $1", made.Code, civil.Today(),
	); err != nil {
		t.Fatalf("bringing the charge date forward: %v", err)
	}
	fake := gateway.NewFake()
	fake.DeclineOffSession(true)
	if _, err := payments.ChargeBalances(ctx, db.New(tx), tx, fake, civil.Today()); err != nil {
		t.Fatalf("charging: %v", err)
	}
	return made
}

// The guest was told the balance could be settled by phone or by reply. Both
// need the console to be able to take it: a card keyed in, or a link the guest
// pays themselves. Both used to refuse the booking as already scheduled.
func TestARefusedBalanceCanBeCollectedFromTheConsole(t *testing.T) {
	_, tx := ops(t)
	ctx := context.Background()
	o := console.New(tx, nil, letterhead, console.Processor{Gateway: gateway.NewFake(), Fake: true})
	made := refusedStay(t, tx)
	balance := made.Quote.TotalCents - made.Quote.DepositCents

	detail, err := o.Booking(ctx, made.Code, day(170))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}
	if detail.Stay.ChargeFailed == nil {
		t.Error("the booking screen does not show the refused charge")
	}

	card, err := o.CollectByCard(ctx, made.Code)
	if err != nil {
		t.Fatalf("keying a card in: %v", err)
	}
	if card.AmountCents != balance {
		t.Errorf("the card form asks for %d, want the %d balance", card.AmountCents, balance)
	}

	if err := o.RequestPayment(ctx, made.Code); err != nil {
		t.Fatalf("emailing a link: %v", err)
	}
	mail := queuedMail(t, tx, email.PaymentRequest, made.Code)
	if len(mail) != 1 {
		t.Fatalf("%d payment requests queued, want 1", len(mail))
	}
	if got := field(t, mail[0], "Amount"); got != email.Money(balance) {
		t.Errorf("the link asks for %s, want %s", got, email.Money(balance))
	}
	data, _ := mail[0]["data"].(map[string]any)
	if refused, _ := data["BalanceRefused"].(bool); !refused {
		t.Error("the message reads as a telephone booking's bill, not a refused balance")
	}
}
