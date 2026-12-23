package payments

import (
	"context"
	"errors"
	"fmt"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
)

var (
	// ErrNotPayable means the booking is in no state to take money: already
	// paid for, cancelled, or expired with the room back on sale.
	ErrNotPayable = errors.New("payments: this booking cannot be paid for")

	// ErrNothingToPay means the amount due at booking has already arrived.
	ErrNothingToPay = errors.New("payments: nothing is outstanding on this booking")
)

// Opened is a payment waiting for the guest to complete it.
type Opened struct {
	Code string

	// IntentID is the processor's id, recorded on the booking so the sweeper
	// knows somebody is mid-payment.
	IntentID string

	// ClientSecret is a credential for this one payment. It goes to the browser
	// that is paying and nowhere else — never a log line, never an error
	// message.
	ClientSecret string

	// AmountCents is what will be charged, derived here and returned so the page
	// can show the guest the figure the card will actually see.
	AmountCents int64
}

// Open starts a payment for a booking.
//
// **The amount is derived here, from the booking's own row.** That is the whole
// point of the function: the alternative — a browser naming what it intends to
// pay — is a guest choosing their own price. `RecordCharge` refuses to confirm a
// stay that came up short, but that is a backstop under this, not a substitute
// for it.
//
// Which figure depends on decision #7's flag: a NULL balance_charge_at means the
// arrival was inside the T-8 window and the whole total was due up front, not
// half of it. Read exactly the way booking.Get and shortfall read it, so the
// page, the charge and the check cannot drift apart.
//
// The processor is called outside any transaction, deliberately. It is a network
// round trip to somebody else's server, and holding a Postgres transaction open
// across one is how a slow afternoon at Stripe becomes a pile of locks here. Two
// concurrent calls are harmless: the gateway keys the request on the booking, so
// both get the same payment rather than two authorisations against one card.
func Open(ctx context.Context, q *db.Queries, gw Gateway, code string) (Opened, error) {
	return open(ctx, q, gw, code, false)
}

// OpenKeyedIn is Open for a card somebody at the inn is typing in from what a
// guest is reading out over the telephone.
//
// Everything about it is the same except the flag that reaches the processor:
// the amount still comes from the booking's own row, the state rules are still
// the ones above, and the card still goes from the browser to Stripe without
// touching this server. What the flag buys is a payment the bank will not send a
// 3-D Secure challenge to — there is nobody at the guest's end to answer one.
//
// A separate function rather than a boolean argument, because `Open(…, true)`
// at a call site says nothing about what the true means, and this is a call
// whose meaning is the whole difference.
func OpenKeyedIn(ctx context.Context, q *db.Queries, gw Gateway, code string) (Opened, error) {
	return open(ctx, q, gw, code, true)
}

func open(ctx context.Context, q *db.Queries, gw Gateway, code string, moto bool) (Opened, error) {
	found, err := bookingForPayment(ctx, q, code)
	if err != nil {
		return Opened{}, err
	}

	// A card keyed in at the inn is for a stay already booked: a phone booking,
	// or a balance the T-7 job was refused. A pending booking is a guest partway
	// through the website's checkout with an intent of their own open, and a
	// second one beside it is two deposits that can both be paid — on an evenly
	// split stay, the whole total taken weeks early, with nothing past the total
	// for RecordCharge's duplicate-payment refund to send back.
	if moto && found.Status != booking.StatusConfirmed {
		return Opened{}, ErrNotPayable
	}

	amount, kind, saveCard, err := Outstanding(found)
	if err != nil {
		return Opened{}, err
	}

	// A pending booking whose hold lapsed is still payable while its room is
	// free — the late payment re-claims it (decision #24). Once somebody else
	// has the room, the money could only be taken and sent back, less the
	// processor's fee, so it is not asked for (ADV-BOOK-2). A payment already
	// open can still land, and that path still refunds it.
	if found.Status == booking.StatusPending {
		taken, err := q.BookingRoomTakenByAnother(ctx, found.ID)
		if err != nil {
			return Opened{}, fmt.Errorf("payments: checking the room is still free: %w", err)
		}
		if taken {
			return Opened{}, ErrNotPayable
		}

		// Nor once midnight has gone by on the first of its nights: secureRoom
		// will not take the room back for them, and would refund the payment. A
		// hold still alive then is honoured like any other.
		if nightsGone(found) {
			held, err := q.CountBookingOccupancy(ctx, &found.ID)
			if err != nil {
				return Opened{}, fmt.Errorf("payments: checking the hold: %w", err)
			}
			if held == 0 {
				return Opened{}, ErrNotPayable
			}
		}
	}

	intent, err := gw.CreateIntent(ctx, IntentRequest{
		BookingCode: found.Code,
		AmountCents: amount,
		GuestEmail:  found.GuestEmail,
		GuestName:   found.GuestName,
		Kind:        kind,
		SaveCard:    saveCard,
		MOTO:        moto,
	})
	if err != nil {
		return Opened{}, err
	}

	// Recorded after the fact rather than before, because until the processor
	// answers there is no id to record. The cost is a payment that exists at
	// Stripe and not here if this write fails; the webhook still carries the
	// booking code, so the money still finds its stay.
	if err := StartPayment(ctx, q, found.ID, intent.ID); err != nil {
		return Opened{}, err
	}

	return Opened{
		Code:         found.Code,
		IntentID:     intent.ID,
		ClientSecret: intent.ClientSecret,
		AmountCents:  amount,
	}, nil
}

// Outstanding is what a payment opened now would take from a booking, which
// part of the money it is, and whether its card should be kept for later.
//
// Exported so the development processor's stand-in payment derives the figure
// exactly as the real pay page does, rather than from a second copy.
//
// Three states can take money, and a cancelled or expired booking is none of them:
// those have already put their room back on sale, and paying for one would
// create exactly the "paid for a room somebody else is standing in" case the
// rest of this package exists to prevent.
//
//   - **Pending.** A guest partway through checkout, which is the ordinary
//     case and the one the hold is protecting.
//   - **Confirmed with nothing scheduled to collect it.** That is a booking
//     the owner took on the phone: real, unpaid, and with no saved card, so
//     the only way money reaches it is somebody being asked for it.
//   - **Confirmed, and its scheduled charge was refused.** The T-7 job has
//     flagged it and will not try the card again, so the balance has to be
//     asked for — by the owner keying a card in, or by a link the guest pays
//     themselves, which is also the only way a bank that wants the guest to
//     authenticate the payment can be satisfied.
//
// The second case is narrow on purpose. A confirmed booking that *does* have a
// balance_charge_at and no refusal is a website booking whose deposit landed
// and whose balance the T-7 job will take off-session; letting a page collect
// that early would leave the job to charge a card for money already paid.
// ErrNothingToPay catches the short-notice stay that is confirmed, unscheduled
// and already settled in full.
func Outstanding(b db.GetBookingForPaymentRow) (amount int64, kind string, saveCard bool, err error) {
	confirmed := b.Status == booking.StatusConfirmed
	refused := b.BalanceChargeFailedAt.Valid

	payable := b.Status == booking.StatusPending ||
		(confirmed && (!b.BalanceChargeAt.Valid || refused))
	if !payable {
		return 0, "", false, ErrNotPayable
	}

	// A confirmed stay owes whatever is left of its total: its deposit landed
	// long ago if it ever had one. A pending one owes what was due at booking
	// — half, or the whole of a short-notice stay (decision #7).
	due := agreedSplit(b).ChargeAtBooking(!b.BalanceChargeAt.Valid)
	if confirmed {
		due = b.TotalCents
	}
	amount = due - b.AmountPaidCents
	if amount <= 0 {
		return 0, "", false, ErrNothingToPay
	}

	// The card is kept only when there is a second charge coming, which is
	// only ever true at checkout. A short-notice stay pays in full at booking
	// (decision #7), and a confirmed stay is paying its last money now, so
	// there is no reason to hold on to a way to charge either again.
	saveCard = !confirmed && b.BalanceChargeAt.Valid

	kind = KindDeposit
	if !b.BalanceChargeAt.Valid {
		kind = KindFull
	}

	// Money arriving against a stay that is already confirmed is its balance,
	// whatever opened it. The label decides which message the guest gets when it
	// lands: RecordCharge sends the confirmation only to a stay this payment
	// confirmed, and a receipt to one that was already booked. Without this a
	// guest paying an emailed link for a phone booking would be charged and told
	// nothing at all.
	if confirmed {
		kind = KindBalance
	}
	return amount, kind, saveCard, nil
}
