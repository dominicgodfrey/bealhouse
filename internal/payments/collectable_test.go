package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"bealhouse/internal/db/gen"
	"bealhouse/internal/stay"
)

// The console shows Collect from stay.Collectable, and the payment page asks
// Outstanding whether a confirmed stay may be paid now. They are one rule; this
// pins them together for every combination a confirmed stay can be in.
func TestOutstandingAgreesWithCollectableForConfirmedStays(t *testing.T) {
	day := pgtype.Date{Time: time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC), Valid: true}
	refusedAt := pgtype.Timestamptz{Time: time.Date(2027, 5, 25, 16, 0, 0, 0, time.UTC), Valid: true}

	for _, paid := range []int64{0, 25000, 50000, 60000} {
		for _, scheduled := range []bool{false, true} {
			for _, refused := range []bool{false, true} {
				b := db.GetBookingForPaymentRow{
					Status:          stay.Confirmed,
					TotalCents:      50000,
					DepositCents:    25000,
					BalanceDueCents: 25000,
					AmountPaidCents: paid,
				}
				if scheduled {
					b.BalanceChargeAt = day
				}
				if refused {
					b.BalanceChargeFailedAt = refusedAt
				}

				amount, _, _, err := Outstanding(b)
				payableNow := err == nil && amount > 0
				if err != nil && !errors.Is(err, ErrNotPayable) && !errors.Is(err, ErrNothingToPay) {
					t.Fatalf("paid %d scheduled %v refused %v: unexpected error %v", paid, scheduled, refused, err)
				}

				want := stay.Collectable(b.Status, b.TotalCents, b.AmountPaidCents, scheduled, refused)
				if payableNow != want {
					t.Errorf("paid %d scheduled %v refused %v: Outstanding says %v, stay.Collectable says %v",
						paid, scheduled, refused, payableNow, want)
				}
				if payableNow && amount != stay.Remaining(b.TotalCents, b.AmountPaidCents) {
					t.Errorf("paid %d: Outstanding asks for %d, stay.Remaining is %d",
						paid, amount, stay.Remaining(b.TotalCents, b.AmountPaidCents))
				}
			}
		}
	}
}

// A refund of nothing used to mean "everything still held" all the way to the
// job. The exported calls now refuse it, so no caller can send a whole stay's
// money back by computing a refund that rounds to zero.
func TestARefundOfNothingIsNeverQueued(t *testing.T) {
	for _, amount := range []int64{0, -1} {
		if err := QueueRefund(t.Context(), nil, "ABC123", amount); !errors.Is(err, ErrNoRefundAmount) {
			t.Errorf("QueueRefund(%d) = %v, want ErrNoRefundAmount", amount, err)
		}
		if err := QueueManualRefund(t.Context(), nil, "ABC123", amount, ""); !errors.Is(err, ErrNoRefundAmount) {
			t.Errorf("QueueManualRefund(%d) = %v, want ErrNoRefundAmount", amount, err)
		}
	}
}
