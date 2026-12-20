// Package stay holds the rules about a booking's state and its money that more
// than one part of the system has to answer the same way: what the statuses
// are, whether a stay is still live, what is still owed on it, and whether the
// inn may ask the guest for that money now.
//
// It imports nothing from this module, so every package can use it: booking,
// payments, email, the console, the PDF and the HTTP layer. Before it existed
// "what is owed" was worked out inline in about a dozen places, and two of them
// had already come apart on whether an expired hold still owes money. A rule
// that has to agree everywhere lives here, once; the web reads the answers the
// server sends rather than working them out again.
package stay

// The four states a booking can be in. The database's CHECK constraint names
// the same four, and its status trigger (migration 00032) holds the moves
// between them.
const (
	Pending   = "pending"
	Confirmed = "confirmed"
	Cancelled = "cancelled"
	Expired   = "expired"
)

// IsLive reports whether a stay is still going ahead: a hold the guest is
// paying for, or a confirmed stay. A cancelled or expired one is history, and
// nothing about it is owed or due.
func IsLive(status string) bool {
	return status == Pending || status == Confirmed
}

// Remaining is the total less what has been collected, never below zero.
//
// Gross collected, not net of refunds: a refund (a goodwill gesture, a second
// payment sent back) never makes a stay owe money again.
func Remaining(totalCents, paidCents int64) int64 {
	if paidCents >= totalCents {
		return 0
	}
	return totalCents - paidCents
}

// Owed is what a stay in this state still owes: the remainder for a live stay,
// and nothing for one that has been cancelled or has expired.
func Owed(status string, totalCents, paidCents int64) int64 {
	if !IsLive(status) {
		return 0
	}
	return Remaining(totalCents, paidCents)
}

// Collectable reports whether the inn may ask for the rest of a confirmed
// stay's money now, by a card keyed in on the console or a link the guest pays.
//
// Only when nothing else is going to collect it: a confirmed stay with money
// left and either no T-7 charge scheduled (a phone booking) or a scheduled one
// the card has already refused. A stay whose balance is still due to come off
// the saved card must not be asked again, or the guest pays twice.
func Collectable(status string, totalCents, paidCents int64, chargeScheduled, chargeRefused bool) bool {
	return status == Confirmed &&
		Remaining(totalCents, paidCents) > 0 &&
		(!chargeScheduled || chargeRefused)
}
