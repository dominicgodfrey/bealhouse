package payments

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/stay"
)

// ChargeJobKind is the durable job that takes decision #6's T-7 balance.
const ChargeJobKind = "balance.charge"

// ChargeHour is when on the charge date (T-7) the balance comes off the card:
// noon at the inn, America/New_York, as the policies and the held page promise.
const ChargeHour = 12

// ChargeInterval is a quarter hour so the charge lands within fifteen minutes of
// noon rather than within the hour after it. The scan is an indexed lookup over
// a seven-room inn's confirmed stays, so the runs that find nothing cost nothing.
const ChargeInterval = 15 * time.Minute

// ChargeDay is the latest charge date that is collectable at `now`: today once
// it is noon at the inn, yesterday before then. The scan takes everything on or
// before it, so a server that was down at noon still catches up.
func ChargeDay(now time.Time) time.Time {
	at := now.In(civil.Location())
	day := civil.Date(at.Year(), at.Month(), at.Day())
	if at.Hour() < ChargeHour {
		return civil.AddDays(day, -1)
	}
	return day
}

// ChargeBalances takes the outstanding balance from the card saved at booking,
// for every stay due one, and reports how many charges went through.
//
// **The processor is called outside any transaction**, and each booking's
// bookkeeping opens its own afterwards. Holding Postgres open across a network
// round trip would be bad enough with one guest; across a batch it is a lock
// pile-up waiting for somebody else's API to have a slow afternoon.
//
// Running twice is safe at both ends. The gateway keys the charge on the booking
// code, so a retried job gets the same payment rather than a second one against
// the guest's card; the ledger keys on the resulting intent id, so recording it
// again changes nothing; and a booking drops out of the scan the moment its
// balance lands.
//
// Failures are collected rather than returned at the first one. One guest's card
// being refused must not stop the inn collecting from anybody else that day.
func ChargeBalances(
	ctx context.Context,
	q *db.Queries,
	beginner Beginner,
	gw Gateway,
	on time.Time,
) (int, error) {
	return chargeBalances(ctx, q, beginner, gw, on, "")
}

// chargeBalances is ChargeBalances with the owner's address for the notice
// that a charge was refused. Empty sends none, which is what the tests want.
func chargeBalances(
	ctx context.Context,
	q *db.Queries,
	beginner Beginner,
	gw Gateway,
	on time.Time,
	ownerEmail string,
) (int, error) {
	due, err := DueForBalanceCharge(ctx, q, on)
	if err != nil {
		return 0, err
	}

	var collected int
	var failures []error
	for _, d := range due {
		// Read again just before this stay's turn. The scan was taken before the
		// first card in the batch was charged, and each charge is a round trip
		// to the processor: a guest who cancelled in the meantime — or whose
		// balance has since landed — must not be charged off that stale read, for
		// money that would only be refunded at a processing fee the inn does not
		// get back. A cancellation landing during the call itself is still
		// possible, and RecordCharge refunds that payment whole.
		now, err := q.GetBookingForPayment(ctx, d.Code)
		if err != nil {
			failures = append(failures, fmt.Errorf("payments: reading %s before charging it: %w", d.Code, err))
			continue
		}
		if !stillOwed(now) {
			continue
		}
		d.AmountCents = stay.Remaining(now.TotalCents, now.AmountPaidCents)

		charged, err := chargeOne(ctx, beginner, gw, d, ownerEmail)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if charged {
			collected++
		}
	}
	return collected, errors.Join(failures...)
}

// chargeOne takes one stay's balance, reporting whether money actually moved.
//
// A declined card is not an error: it is an outcome with an email and an owner
// flag attached, and returning it as one would have the runner retry the whole
// batch hourly and mail the same guest every time. Anything else — a timeout, a
// refused API key — is returned, because that is a job worth running again.
func chargeOne(ctx context.Context, beginner Beginner, gw Gateway, d Due, ownerEmail string) (bool, error) {
	// No card on file. Nothing was ever attempted at the processor, so there is
	// no payment to record — but the guest still owes the money and the owner
	// still has to know, which is exactly what the failure path is for.
	//
	// It should be unreachable: a booking with a balance to come is opened with
	// SaveCard, and the webhook writes the card down in the same transaction
	// that confirms the stay. Reachable or not, the alternative is a stay that
	// quietly never gets charged.
	if d.CustomerID == "" || d.PaymentMethodID == "" {
		slog.Error("a stay due its balance has no card on file",
			"booking", d.Code, "amount_cents", d.AmountCents)
		return false, flagUncollectable(ctx, beginner, d, ownerEmail)
	}

	intent, err := gw.ChargeOffSession(ctx, OffSessionRequest{
		BookingCode:     d.Code,
		AmountCents:     d.AmountCents,
		CustomerID:      d.CustomerID,
		PaymentMethodID: d.PaymentMethodID,
	})

	if declined, ok := IsDeclined(err); ok {
		slog.Warn("balance charge declined",
			"booking", d.Code, "amount_cents", d.AmountCents, "reason", declined.Reason)

		id := declined.IntentID
		if id == "" {
			// A decline the processor could not name an attempt for. The ledger
			// keys on (stripe_id, status), so a synthesised id per booking still
			// records the attempt exactly once and cannot collide with a real
			// one.
			id = "declined:" + d.Code
		}

		// RecordFailure flags the booking and mails the guest in one
		// transaction. It deliberately leaves the stay confirmed: they are still
		// arriving, there is just money outstanding.
		if _, err := RecordFailure(ctx, beginner, Charge{
			BookingCode: d.Code,
			StripeID:    id,
			Kind:        KindBalance,
			AmountCents: d.AmountCents,
			OwnerEmail:  ownerEmail,
		}); err != nil {
			return false, err
		}
		return false, nil
	}
	if errors.Is(err, ErrProcessing) {
		// Accepted and not yet taken. No money is recorded either way: the
		// webhook reports it when it settles, or the failure when it does not
		// (RecordFailure flags the stay then, whether or not it got there before
		// the mark below), and the balance is owed until then. The stay is marked
		// as settling so the scan leaves it alone meanwhile: a bank debit takes
		// days, the processor honours this charge's idempotency key for about
		// one, and the next scan after that would start a second debit (BD-1).
		slog.Warn("balance charge is still settling", "booking", d.Code, "err", err)
		if err := markSettling(ctx, beginner, d.Code); err != nil {
			return false, err
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("payments: charging the balance for %s: %w", d.Code, err)
	}

	if _, err := RecordCharge(ctx, beginner, Charge{
		BookingCode: d.Code,
		StripeID:    intent.ID,
		Kind:        KindBalance,
		AmountCents: d.AmountCents,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// markSettling records that the T-7 charge for a stay is accepted and still
// settling, in a transaction of its own.
func markSettling(ctx context.Context, beginner Beginner, code string) error {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return fmt.Errorf("payments: marking %s as settling: %w", code, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := db.New(tx).MarkBalanceChargeSettling(ctx, code); err != nil {
		return fmt.Errorf("payments: marking %s as settling: %w", code, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("payments: marking %s as settling: %w", code, err)
	}
	return nil
}

// flagUncollectable marks a balance that cannot be charged and tells the guest,
// without recording a payment nobody attempted.
func flagUncollectable(ctx context.Context, beginner Beginner, d Due, ownerEmail string) error {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return fmt.Errorf("payments: flagging %s as uncollectable: %w", d.Code, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := db.New(tx)

	// Locked and read again, as RecordFailure does: the stay may have been
	// cancelled, or flagged by another run, since the scan read it.
	found, err := lockedBooking(ctx, q, d.Code)
	if err != nil {
		return err
	}
	if !stillOwed(found) {
		return nil
	}
	if err := flagRefusedBalance(ctx, q, found, ownerEmail); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("payments: committing the failure for %s: %w", d.Code, err)
	}
	return nil
}

// ChargeJob adapts ChargeBalances to the runner's handler signature.
//
// ownerEmail gets the inn's notice when a charge is refused, alongside the push
// to the console's handsets. Empty sends no email.
func ChargeJob(q *db.Queries, beginner Beginner, gw Gateway, ownerEmail string) func(context.Context, []byte) error {
	return func(ctx context.Context, _ []byte) error {
		collected, err := chargeBalances(ctx, q, beginner, gw, ChargeDay(time.Now()), ownerEmail)
		if collected > 0 {
			slog.Info("collected outstanding balances", "count", collected)
		}
		return err
	}
}
