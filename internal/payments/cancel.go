package payments

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/pricing"
)

var (
	// ErrNotCancellable means the stay is not in a state a guest can cancel: it
	// was never confirmed, or it has been cancelled already.
	//
	// Not an error worth spelling out to the caller in detail. A guest holding a
	// link to a cancelled booking has already got what they asked for.
	ErrNotCancellable = errors.New("payments: this booking cannot be cancelled")

	// ErrStayUnderway means check-in has arrived.
	//
	// Refused rather than run, because decision #9's arithmetic has no branch for
	// it: IsLateCancellation would call it late and return half the money for a
	// stay that is partly or wholly consumed. What a no-show or a cut-short visit
	// is worth is a conversation with the owner, and the admin console's manual
	// refund is where that belongs.
	ErrStayUnderway = errors.New("payments: the stay has already begun")

	// ErrQuoteChanged means cancelling today would return a different figure
	// from the one the caller showed before the button was pressed: the clock
	// crossed into the last seven days, a balance landed, or the owner sent a
	// refund in between. Nothing is cancelled; the caller shows the new figure
	// and asks again (ADV-REFUND-1).
	ErrQuoteChanged = errors.New("payments: what cancelling returns has changed since it was quoted")
)

// Cancellation is what cancelling did: the quote it acted on, line for line
// (RefundQuote's fields, in the same order, so one converts to the other).
type Cancellation struct {
	BookingID int64
	Code      string

	// Late is whether it fell inside the deposit-forfeiting window (decision #9),
	// which is the difference between getting everything back less the
	// processor's cut and getting half.
	Late bool

	// PaidCents, AlreadyRefundedCents, RetainedCents and RefundCents are the
	// lines a guest reads, and they add up: what was paid, less what had already
	// gone back before this cancellation, less what the inn keeps, is what this
	// cancellation sends (see lines).
	PaidCents            int64
	AlreadyRefundedCents int64
	RetainedCents        int64
	RefundCents          int64
}

// Cancel cancels a confirmed stay at the guest's request and starts the refund.
//
// Everything happens in one transaction: the booking is cancelled, the room goes
// back on sale, the refund is queued and so is the message telling the guest. The
// queue is a table, so a crash anywhere in here leaves all four undone rather
// than a cancelled stay whose money never moved.
//
// `on` is a civil date resolved by the caller in America/New_York, the same way
// every other date boundary in this system is. It decides the refund, so it is
// an argument rather than a clock read in here — a test that could not choose
// which side of T-7 it was on could not test decision #9 at all.
func Cancel(ctx context.Context, beginner Beginner, code string, on time.Time) (Cancellation, error) {
	return cancel(ctx, beginner, code, on, nil)
}

// CancelAsQuoted is Cancel for a caller that showed a refund before the button:
// it cancels only if that is still exactly what cancelling returns, and refuses
// with ErrQuoteChanged otherwise. Quote before button is a promise about the
// figure, and the figure can move between the page loading and the press.
func CancelAsQuoted(ctx context.Context, beginner Beginner, code string, on time.Time, quotedCents int64) (Cancellation, error) {
	return cancel(ctx, beginner, code, on, &quotedCents)
}

func cancel(ctx context.Context, beginner Beginner, code string, on time.Time, quoted *int64) (Cancellation, error) {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return Cancellation{}, fmt.Errorf("payments: beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)
	code = strings.ToUpper(strings.TrimSpace(code))

	// The row lock first, so a second cancellation of the same stay — a double
	// click, two tabs, the guest and the owner at once — waits for this one and
	// then reads it cancelled. Each refund is its own job, so nothing in the
	// queue would fold the two together: both would be sent, and the second
	// would return what the policy keeps.
	if _, err := q.LockBooking(ctx, code); errors.Is(err, pgx.ErrNoRows) {
		return Cancellation{}, ErrBookingNotFound
	} else if err != nil {
		return Cancellation{}, fmt.Errorf("payments: locking booking %q: %w", code, err)
	}

	found, err := q.GetBookingForPayment(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		return Cancellation{}, ErrBookingNotFound
	}
	if err != nil {
		return Cancellation{}, fmt.Errorf("payments: loading booking %q: %w", code, err)
	}

	if found.Status != booking.StatusConfirmed {
		return Cancellation{}, ErrNotCancellable
	}
	if !on.Before(found.Checkin.Time) {
		return Cancellation{}, ErrStayUnderway
	}

	quote, err := cancellationQuote(ctx, q, found, on)
	if err != nil {
		return Cancellation{}, err
	}
	if quoted != nil && *quoted != quote.RefundCents {
		return Cancellation{}, ErrQuoteChanged
	}

	if _, err := q.ReleaseBookingOccupancy(ctx, &found.ID); err != nil {
		return Cancellation{}, fmt.Errorf("payments: releasing the room: %w", err)
	}
	if err := q.CancelBooking(ctx, found.ID); err != nil {
		return Cancellation{}, fmt.Errorf("payments: cancelling the booking: %w", err)
	}

	// A late cancellation of a stay that had only paid its deposit returns
	// nothing, and queueing a job to move zero dollars would be a job that fails
	// at the processor for no reason.
	if quote.RefundCents > 0 {
		if err := QueueRefund(ctx, q, found.Code, quote.RefundCents); err != nil {
			return Cancellation{}, err
		}
	}

	// Sent whether or not money is going back: a guest who cancels is owed the
	// confirmation that it happened, and "$0.00" is the honest answer to what
	// they are getting when they cancelled two days before arriving.
	if err := cancellationMail(ctx, q, found, quote.RefundCents, askedFor); err != nil {
		return Cancellation{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Cancellation{}, fmt.Errorf("payments: committing: %w", err)
	}

	return Cancellation(quote), nil
}

// cancellationQuote is what cancelling a stay on a given day returns, line by
// line. The one place that arithmetic lives: the manage page and the console
// quote it above the button (RefundFor), and the press does it (Cancel), so the
// figure quoted is the figure sent.
//
// `on` is a civil date resolved by the caller in America/New_York.
func cancellationQuote(ctx context.Context, q *db.Queries, found db.GetBookingForPaymentRow, on time.Time) (RefundQuote, error) {
	settings, err := q.GetSettings(ctx)
	if err != nil {
		return RefundQuote{}, fmt.Errorf("payments: loading settings: %w", err)
	}

	late := pricing.IsLateCancellation(on, found.Checkin.Time)
	rate := pricing.Rate(settings.RefundProcessingRateScaled)

	// Derived from the gross collected, not from the total, and from the split
	// the guest agreed to, read back rather than recomputed so a rate edit since
	// they booked cannot change what they get back. That is what makes it right
	// when the T-7 charge failed: the guest has paid only the deposit, the
	// penalty is the deposit, and the answer is zero rather than a negative the
	// inn would try to collect (decision #25).
	refund := agreedSplit(found).Refund(stayPaid(found), late, rate)

	// Never more than is still held. The policy works from the gross, which a
	// refund never reduces (decision #25), so a stay the owner already refunded
	// in part — or has a refund queued for — would otherwise promise the guest
	// money that has already gone back to them, and the guest is told this
	// figure in the same transaction that cancels. The processor's cut stays
	// back out of what is held, or a goodwill refund followed by a cancellation
	// would return every cent collected (decision #26).
	fee := pricing.ProcessingFee(stayPaid(found), rate)
	refund, already, err := capAtRefundable(ctx, q, found, refund, fee)
	if err != nil {
		return RefundQuote{}, err
	}

	paid, retained := lines(found, already, refund)
	return RefundQuote{
		BookingID:            found.ID,
		Code:                 found.Code,
		Late:                 late,
		PaidCents:            paid,
		AlreadyRefundedCents: already,
		RetainedCents:        retained,
		RefundCents:          refund,
	}, nil
}

// agreedSplit is the money a booking settled when it was made: its total, and
// how that splits into deposit and balance. Read back off the row and never
// recomputed, so a rate edited since cannot move what a guest owes or is owed.
func agreedSplit(b db.GetBookingForPaymentRow) pricing.Quote {
	return pricing.Quote{
		TotalCents:   b.TotalCents,
		DepositCents: b.DepositCents,
		BalanceCents: b.BalanceDueCents,
	}
}

// lines turns a cancellation's refund into the rows a guest or the owner reads
// above the button: paid, already refunded, kept, refunded now.
//
// What the inn keeps is what is left once the rest is accounted for, not the
// policy's figure. The two are the same on a stay nothing has gone back on;
// after a goodwill refund the policy's figure was printed beside a "paid" that
// still counted the money already returned, so the rows did not add up and the
// guest could not see where it had gone (ADV-REFUND-5). Paid is the gross,
// not the gross capped at the total, for the same reason: a payment made twice
// is refunded whole (decision #30), and that refund is one of the lines.
func lines(b db.GetBookingForPaymentRow, already, refund int64) (paid, retained int64) {
	return b.AmountPaidCents, max(b.AmountPaidCents-already-refund, 0)
}

// stayPaid is what the cancellation policy works from: the gross collected, but
// never more than the total. Anything past the total was paid twice, and
// RecordCharge has already queued it back in full; counted here it would grow
// a late cancellation's refund into the deposit the policy keeps.
func stayPaid(b db.GetBookingForPaymentRow) int64 {
	return min(b.AmountPaidCents, b.TotalCents)
}

// capAtRefundable limits a refund to what the booking still holds: the gross
// collected less every refund already recorded against it or queued to be, and
// less keep — the processor's cut on a guest's cancellation, which the inn
// keeps whatever went back before it, and zero on the owner's manual refund.
//
// It also returns what has gone back already, which is the "already refunded"
// line of the breakdown, so a caller does not read the ledger a second time.
func capAtRefundable(ctx context.Context, q *db.Queries, b db.GetBookingForPaymentRow, refund, keep int64) (capped, already int64, err error) {
	// A request for everything still held is already waiting, and it will
	// send whatever any other refund would have (ADV-REFUND-3).
	everything, err := q.QueuedFullRefund(ctx, db.QueuedFullRefundParams{
		JobKind: RefundJobKind,
		Code:    b.Code,
	})
	if err != nil {
		return 0, 0, fmt.Errorf("payments: reading the refunds queued on %s: %w", b.Code, err)
	}

	already, err = q.SumRefundsForBooking(ctx, db.SumRefundsForBookingParams{
		BookingID: b.ID,
		JobKind:   RefundJobKind,
		Code:      b.Code,
	})
	if err != nil {
		return 0, 0, fmt.Errorf("payments: reading what has been refunded on %s: %w", b.Code, err)
	}
	if everything {
		return 0, already, nil
	}
	return min(refund, max(b.AmountPaidCents-already-keep, 0)), already, nil
}

// Refundable is what is left to send back on a booking: the gross collected
// less every refund recorded or queued. The console's manual refund is capped
// at it, so an owner cannot queue a refund the processor would refuse.
func Refundable(ctx context.Context, q *db.Queries, code string) (int64, error) {
	found, err := q.GetBookingForPayment(ctx, strings.ToUpper(strings.TrimSpace(code)))
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrBookingNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("payments: loading booking %q: %w", code, err)
	}
	refundable, _, err := capAtRefundable(ctx, q, found, found.AmountPaidCents, 0)
	return refundable, err
}
