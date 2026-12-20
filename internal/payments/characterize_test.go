package payments

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/pricing"
)

// What the manage page and the console quote above the cancel button, and what
// pressing it then does, over every shape of money a stay can be in on either
// side of T-7. The quote is a promise about the press (CLAUDE.md, "Quote before
// button"), so the two must agree to the cent on every line, and each is pinned
// to the policy's own arithmetic rather than to a seeded price.
func TestTheQuoteIsWhatCancellingDoesOnEveryDayAndEveryLedger(t *testing.T) {
	ctx, q, tx := setup(t)

	settings, err := q.GetSettings(ctx)
	if err != nil {
		t.Fatalf("loading settings: %v", err)
	}
	rate := pricing.Rate(settings.RefundProcessingRateScaled)

	type figures struct {
		paid, already, retained, refund int64
	}

	// Each ledger is built from a deposit-paid stay, and says what the policy
	// makes of it in time and late. T, D and B are the stay's own total,
	// deposit and balance.
	ledgers := []struct {
		name  string
		build func(t *testing.T, sp pgx.Tx, made booking.Booking)
		want  func(made booking.Booking, late bool) figures
	}{
		{
			name:  "deposit only",
			build: func(*testing.T, pgx.Tx, booking.Booking) {},
			want: func(m booking.Booking, late bool) figures {
				d := m.Quote.DepositCents
				if late {
					return figures{paid: d, retained: d}
				}
				fee := pricing.ProcessingFee(d, rate)
				return figures{paid: d, retained: fee, refund: d - fee}
			},
		},
		{
			name: "paid in full",
			build: func(t *testing.T, sp pgx.Tx, m booking.Booking) {
				balance(t, sp, m, "pi_balance_"+m.Code)
			},
			want: func(m booking.Booking, late bool) figures {
				total, d := m.Quote.TotalCents, m.Quote.DepositCents
				if late {
					return figures{paid: total, retained: d, refund: total - d}
				}
				fee := pricing.ProcessingFee(total, rate)
				return figures{paid: total, retained: fee, refund: total - fee}
			},
		},
		{
			name: "a goodwill refund already sent",
			build: func(t *testing.T, sp pgx.Tx, m booking.Booking) {
				if err := Refund(ctx, sp, &refunder{}, m.Code, "goodwill", 1000); err != nil {
					t.Fatalf("the goodwill refund: %v", err)
				}
			},
			want: func(m booking.Booking, late bool) figures {
				d := m.Quote.DepositCents
				if late {
					return figures{paid: d, already: 1000, retained: d - 1000}
				}
				fee := pricing.ProcessingFee(d, rate)
				return figures{paid: d, already: 1000, retained: fee, refund: d - 1000 - fee}
			},
		},
		{
			name: "a manual refund still queued",
			build: func(t *testing.T, sp pgx.Tx, m booking.Booking) {
				if err := QueueManualRefund(ctx, db.New(sp), m.Code, 1500, ""); err != nil {
					t.Fatalf("queueing the manual refund: %v", err)
				}
			},
			want: func(m booking.Booking, late bool) figures {
				d := m.Quote.DepositCents
				if late {
					return figures{paid: d, already: 1500, retained: d - 1500}
				}
				fee := pricing.ProcessingFee(d, rate)
				return figures{paid: d, already: 1500, retained: fee, refund: d - 1500 - fee}
			},
		},
		{
			name: "a refund of everything still queued",
			build: func(t *testing.T, sp pgx.Tx, m booking.Booking) {
				if err := queueFullRefund(ctx, db.New(sp), m.Code); err != nil {
					t.Fatalf("queueing the full refund: %v", err)
				}
			},
			want: func(m booking.Booking, _ bool) figures {
				d := m.Quote.DepositCents
				return figures{paid: d, retained: d}
			},
		},
		{
			name: "the balance paid twice",
			build: func(t *testing.T, sp pgx.Tx, m booking.Booking) {
				balance(t, sp, m, "pi_balance_"+m.Code)
				balance(t, sp, m, "pi_balance_again_"+m.Code)
			},
			want: func(m booking.Booking, late bool) figures {
				total, d, b := m.Quote.TotalCents, m.Quote.DepositCents, m.Quote.BalanceCents
				if late {
					return figures{paid: total + b, already: b, retained: d, refund: total - d}
				}
				fee := pricing.ProcessingFee(total, rate)
				return figures{paid: total + b, already: b, retained: fee, refund: total - fee}
			},
		},
	}

	days := []struct {
		offset int
		late   bool
	}{
		{stayStart - 30, false},
		{stayStart - 7, false},
		{stayStart - 6, true},
		{stayStart - 1, true},
	}

	for _, l := range ledgers {
		for _, d := range days {
			t.Run(fmt.Sprintf("%s/T-%d", l.name, stayStart-d.offset), func(t *testing.T) {
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatalf("savepoint: %v", err)
				}
				defer func() { _ = sp.Rollback(ctx) }()
				sq := db.New(sp)

				made := confirmed(t, ctx, sp)
				l.build(t, sp, made)
				want := l.want(made, d.late)
				jobsBefore := len(queuedRefundJobs(t, ctx, sp, made.Code))

				quote, err := RefundFor(ctx, sq, made.Code, day(d.offset))
				if err != nil {
					t.Fatalf("quoting: %v", err)
				}
				if got := (figures{quote.PaidCents, quote.AlreadyRefundedCents, quote.RetainedCents, quote.RefundCents}); got != want {
					t.Errorf("quoted %+v, want %+v", got, want)
				}
				if quote.Late != d.late {
					t.Errorf("quoted late=%v, want %v", quote.Late, d.late)
				}

				done, err := CancelAsQuoted(ctx, sp, made.Code, day(d.offset), quote.RefundCents)
				if err != nil {
					t.Fatalf("cancelling as quoted: %v", err)
				}
				if Cancellation(quote) != done {
					t.Errorf("cancelling did %+v, the quote said %+v", done, quote)
				}

				// What the press set going: one refund for the figure, or none
				// for nothing, and one letter naming it.
				jobs := queuedRefundJobs(t, ctx, sp, made.Code)[jobsBefore:]
				switch {
				case want.refund == 0 && len(jobs) != 0:
					t.Errorf("queued %+v for a refund of nothing", jobs)
				case want.refund > 0 && (len(jobs) != 1 || jobs[0].AmountCents != want.refund || jobs[0].From != "" || jobs[0].Announce):
					t.Errorf("queued %+v, want one unannounced refund of %d", jobs, want.refund)
				}
				mail := queuedMail(t, ctx, sp, email.CancellationRefund, made.Code)
				if len(mail) != 1 || field(t, mail[0], "Refunded") != email.Money(want.refund) {
					t.Errorf("%d cancellation letters, want one naming %s", len(mail), email.Money(want.refund))
				}
				if after := state(t, ctx, sq, made.Code); after.Status != booking.StatusCancelled {
					t.Errorf("status %q after cancelling, want cancelled", after.Status)
				}

				// And a second press finds nothing left to cancel.
				if _, err := Cancel(ctx, sp, made.Code, day(d.offset)); !errors.Is(err, ErrNotCancellable) {
					t.Errorf("cancelling again gave %v, want ErrNotCancellable", err)
				}
			})
		}
	}
}

// balance records a balance landing on a confirmed stay.
func balance(t *testing.T, tx pgx.Tx, made booking.Booking, intent string) {
	t.Helper()
	if _, err := RecordCharge(context.Background(), tx, Charge{
		BookingCode: made.Code,
		StripeID:    intent,
		Kind:        KindBalance,
		AmountCents: made.Quote.BalanceCents,
	}); err != nil {
		t.Fatalf("recording the balance %s: %v", intent, err)
	}
}

// Every way into this package names a booking by its code, as a guest typed
// it or a processor echoed it back, and every one of them answers an unknown
// code the same way and reads a known one however it was cased or spaced.
func TestEveryEntryPointFindsABookingTheSameWay(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)
	sloppy := "  " + strings.ToLower(made.Code) + " "
	const unknown = "BH-ZZZZZZ"

	entries := []struct {
		name string
		call func(code string) error
	}{
		{"RecordCharge", func(code string) error {
			_, err := RecordCharge(ctx, tx, Charge{BookingCode: code, StripeID: "pi_c_" + code, Kind: KindBalance, AmountCents: 1})
			return err
		}},
		{"RecordFailure", func(code string) error {
			_, err := RecordFailure(ctx, tx, Charge{BookingCode: code, StripeID: "pi_f_" + code, Kind: KindBalance, AmountCents: 1})
			return err
		}},
		{"RecordRefund", func(code string) error {
			_, err := RecordRefund(ctx, tx, Charge{BookingCode: code, StripeID: "re_r_" + code, Kind: KindRefund, AmountCents: 1})
			return err
		}},
		{"RecordRefundFailure", func(code string) error {
			_, err := RecordRefundFailure(ctx, tx, RefundFailure{BookingCode: code, RefundID: "re_nothing_" + code})
			if errors.Is(err, ErrRefundNotRecorded) {
				return nil
			}
			return err
		}},
		{"RefundFor", func(code string) error {
			_, err := RefundFor(ctx, q, code, day(0))
			return err
		}},
		{"Refundable", func(code string) error {
			_, err := Refundable(ctx, q, code)
			return err
		}},
		{"Refund", func(code string) error {
			return Refund(ctx, tx, &refunder{}, code, "a cent", 1)
		}},
		{"QueueConfirmation", func(code string) error {
			return QueueConfirmation(ctx, q, code, 0, "", nil)
		}},
		{"Open", func(code string) error {
			_, err := Open(ctx, q, &spy{}, code)
			if errors.Is(err, ErrNotPayable) {
				return nil
			}
			return err
		}},
		// Last: it cancels the stay the others read.
		{"Cancel", func(code string) error {
			_, err := Cancel(ctx, tx, code, day(0))
			return err
		}},
	}

	for _, e := range entries {
		if err := e.call(unknown); !errors.Is(err, ErrBookingNotFound) {
			t.Errorf("%s(%q) gave %v, want ErrBookingNotFound", e.name, unknown, err)
		}
		if err := e.call(sloppy); err != nil {
			t.Errorf("%s(%q) gave %v, want the booking %s found", e.name, sloppy, err, made.Code)
		}
	}
}
