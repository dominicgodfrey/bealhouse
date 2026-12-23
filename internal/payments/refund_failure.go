package payments

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/push"
)

// RefundReturned means a refund the ledger had counted as sent came back
// undelivered, and no longer counts.
const RefundReturned Outcome = "refund_returned"

// ErrRefundNotRecorded means the processor reports a refund failing that the
// ledger has no succeeded row for yet. The refund job records a refund after
// the processor answers, so the report can arrive first: the caller answers an
// error and the processor delivers it again later, when the row is there.
var ErrRefundNotRecorded = errors.New("payments: that refund is not recorded on the booking yet")

// RefundFailure is a refund the processor accepted and later could not
// deliver, as the webhook describes it.
type RefundFailure struct {
	// BookingCode comes from the refund's metadata, which the gateway set when
	// it asked for the refund.
	BookingCode string

	// RefundID is the processor's refund, which is the stripe_id on the
	// refund's row in the ledger.
	RefundID string

	// Outside is set instead of BookingCode for a refund made in the
	// processor's own dashboard, which carries no booking of ours.
	Outside *OutsideRefund

	// Canceled is a refund somebody undid in the dashboard, rather than one the
	// bank turned away.
	Canceled bool

	// EventID and EventType are as on a Charge. No type is refund.failed.
	EventID   string
	EventType string

	// Reason is the processor's word for why, for the log.
	Reason string

	// OwnerEmail gets the inn's own notice, beside the push. Empty sends none.
	// Set by the webhook layer, as on a Charge.
	OwnerEmail string
}

// RecordRefundFailure takes a refund that came back off the money returned.
//
// A refund can fail days after it was accepted — the card was closed, the bank
// returned it — and the money goes back to the inn's balance, not the guest's
// card. The guest was told it was on its way. So the row is marked failed,
// which puts the money back into what is refundable on the console, and the
// inn is told on its handsets and at the owner's address: getting it to the
// guest now takes a person (ADV-REFUND-2). The stay is left as it is. One the
// inn undid itself is on the handsets only, since the email's advice, to find
// another way to pay it back, is not what somebody who has just done that wants.
//
// The guest is sent nothing (decision #34). A refund_sent email still queued
// for this refund is dropped at send time, because its envelope names it.
func RecordRefundFailure(ctx context.Context, beginner Beginner, in RefundFailure) (Result, error) {
	if strings.TrimSpace(in.RefundID) == "" {
		return Result{}, ErrStripeIDRequired
	}

	tx, err := beginner.Begin(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("payments: beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)

	if in.Outside != nil {
		if in.BookingCode, err = bookingOfPayment(ctx, q, in.Outside.IntentID); err != nil {
			return Result{}, err
		}
	}

	// The row lock a cancellation and a manual refund take before reading what
	// is left to refund, so neither reads it halfway through this.
	found, err := lockedBooking(ctx, q, in.BookingCode)
	if err != nil {
		return Result{}, err
	}

	eventType := in.EventType
	if eventType == "" {
		eventType = "refund.failed"
	}
	seen, err := noteEvent(ctx, q, Charge{EventID: in.EventID, EventType: eventType, Kind: KindRefund})
	if err != nil {
		return Result{}, err
	}
	if seen {
		return alreadyApplied(ctx, tx, found)
	}

	// A dashboard refund can be reported failed before it is reported made, and
	// one from before the site listened for them never was. Written down first
	// either way, so there is a row to mark; the report of its making then finds
	// it failed and adds nothing.
	if in.Outside != nil {
		if _, err := recordOutsideRefund(ctx, q, found.ID, *in.Outside); err != nil {
			return Result{}, err
		}
	}

	amount, err := q.FailRefundPayment(ctx, db.FailRefundPaymentParams{
		BookingID: found.ID,
		StripeID:  in.RefundID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		already, err := refundAlreadyFailed(ctx, q, found.ID, in.RefundID)
		if err != nil {
			return Result{}, err
		}
		if !already {
			return Result{}, fmt.Errorf("%w: %s on %s", ErrRefundNotRecorded, in.RefundID, found.Code)
		}
		return alreadyApplied(ctx, tx, found)
	}
	if err != nil {
		return Result{}, fmt.Errorf("payments: marking refund %s failed: %w", in.RefundID, err)
	}

	if err := push.Queue(ctx, q, push.Notification{
		Title: "Refund failed",
		// No guest name on the lock screen; see confirmation.go.
		Body: fmt.Sprintf("Arriving %s · %s did not reach the guest's card and is back in the Stripe balance",
			email.Day(found.Checkin.Time), email.Money(amount)),
		URL: "/admin/bookings/" + found.Code,
		Tag: found.Code + "-refund-failed",
	}); err != nil {
		return Result{}, err
	}

	if in.OwnerEmail != "" && !in.Canceled {
		if err := email.Queue(ctx, q, email.Envelope{
			To:       in.OwnerEmail,
			Template: email.OwnerRefundFailed,
			Data: email.OwnerRefundFailedData{
				Code:       found.Code,
				GuestName:  found.GuestName,
				GuestEmail: found.GuestEmail,
				Checkin:    email.Day(found.Checkin.Time),
				Checkout:   email.Day(found.Checkout.Time),
				Amount:     email.Money(amount),
			},
		}); err != nil {
			return Result{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("payments: committing: %w", err)
	}
	slog.Error("a refund failed after it was sent; the guest has not been paid back",
		"booking", found.Code, "refund", in.RefundID, "amount_cents", amount, "reason", in.Reason)
	return Result{Outcome: RefundReturned, BookingID: found.ID, Code: found.Code, RefundCents: amount}, nil
}

// refundAlreadyFailed reports whether the ledger already has this refund
// marked failed: a second event about the same refund.
func refundAlreadyFailed(ctx context.Context, q *db.Queries, bookingID int64, refundID string) (bool, error) {
	rows, err := q.ListPaymentsForBooking(ctx, bookingID)
	if err != nil {
		return false, fmt.Errorf("payments: listing payments: %w", err)
	}
	for _, r := range rows {
		if r.Kind == KindRefund && r.StripeID == refundID && r.Status == statusFailed {
			return true, nil
		}
	}
	return false, nil
}
