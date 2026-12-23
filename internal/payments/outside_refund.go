package payments

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
)

// ErrPaymentNotOurs is a refund of a payment that is not on the ledger: money
// taken by something else on the same account, or one of ours not recorded yet.
var ErrPaymentNotOurs = errors.New("payments: that payment is not on the ledger")

// OutsideRefund is money given back from the processor's own dashboard rather
// than by this site.
type OutsideRefund struct {
	// IntentID is the payment it was taken from, which is how its booking is
	// found.
	IntentID string
	RefundID string

	AmountCents int64

	EventID, EventType string
}

// RecordOutsideRefund writes down a refund the site did not make.
//
// The processor will not refund the same money twice, so money it has already
// returned must not count as held here: the console would offer it again, a
// guest who cancels would be promised it, and the refund queued for them would
// be refused for asking more than the payment has left. Nobody is told; whoever
// made it knows. The stay is left as it is, as after any refund (RecordRefund).
func RecordOutsideRefund(ctx context.Context, beginner Beginner, in OutsideRefund) (Result, error) {
	if strings.TrimSpace(in.RefundID) == "" {
		return Result{}, ErrStripeIDRequired
	}
	if in.AmountCents <= 0 {
		return Result{}, ErrAmountNotPositive
	}

	tx, err := beginner.Begin(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("payments: beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)

	code, err := bookingOfPayment(ctx, q, in.IntentID)
	if err != nil {
		return Result{}, err
	}
	// Under the row lock, because a cancellation or a refund on the console
	// decides its figure from what has gone back already.
	found, err := lockedBooking(ctx, q, code)
	if err != nil {
		return Result{}, err
	}

	seen, err := noteEvent(ctx, q, Charge{EventID: in.EventID, EventType: in.EventType, Kind: KindRefund})
	if err != nil {
		return Result{}, err
	}
	if seen {
		return alreadyApplied(ctx, tx, found)
	}
	added, err := recordOutsideRefund(ctx, q, found.ID, in)
	if err != nil {
		return Result{}, err
	}
	if !added {
		return alreadyApplied(ctx, tx, found)
	}

	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("payments: committing: %w", err)
	}
	return Result{Outcome: Refunded, BookingID: found.ID, Code: found.Code, RefundCents: in.AmountCents}, nil
}

// recordOutsideRefund adds the ledger row, reporting whether it was new.
func recordOutsideRefund(ctx context.Context, q *db.Queries, bookingID int64, in OutsideRefund) (bool, error) {
	if _, err := q.RecordRefundPayment(ctx, db.RecordRefundPaymentParams{
		BookingID:   bookingID,
		StripeID:    in.RefundID,
		AmountCents: in.AmountCents,
		RefundOf:    optional(in.IntentID),
	}); errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("payments: recording refund %s made outside the site: %w", in.RefundID, err)
	}
	return true, nil
}

// bookingOfPayment is the booking a payment on the ledger belongs to.
func bookingOfPayment(ctx context.Context, q *db.Queries, intentID string) (string, error) {
	code, err := q.BookingCodeOfPayment(ctx, intentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrPaymentNotOurs, intentID)
	}
	if err != nil {
		return "", fmt.Errorf("payments: finding the booking of payment %s: %w", intentID, err)
	}
	return code, nil
}
