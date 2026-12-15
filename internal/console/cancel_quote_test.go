package console_test

import (
	"context"
	"errors"
	"testing"

	"bealhouse/internal/booking"
	"bealhouse/internal/console"
)

// The screen is opened on the last day a cancellation is in time and the
// button pressed after midnight, inside the seven days: the figure beside the
// button is no longer what cancelling returns, so nothing is cancelled and the
// owner is asked to look again (ADV-REFUND-1).
func TestTheConsoleWillNotCancelForAFigureThatHasMoved(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	made := websiteStay(t, tx)

	quoted, err := o.Booking(ctx, made.Code, day(193))
	if err != nil {
		t.Fatalf("opening the booking: %v", err)
	}
	if quoted.Refund == nil || quoted.Refund.Late {
		t.Fatalf("quote %+v, want one in time", quoted.Refund)
	}
	shown := quoted.Refund.RefundCents

	var bad console.BadRequest
	if _, err := o.Cancel(ctx, made.Code, day(194), &shown); !errors.As(err, &bad) {
		t.Fatalf("cancelling a day late against yesterday's figure: err = %v, want a BadRequest", err)
	}
	if detail, err := o.Booking(ctx, made.Code, day(194)); err != nil || detail.Stay.Status != booking.StatusConfirmed {
		t.Fatalf("after a refused cancellation: %+v (err %v), want the stay still confirmed", detail.Stay, err)
	}

	again, err := o.Booking(ctx, made.Code, day(194))
	if err != nil {
		t.Fatalf("reopening the booking: %v", err)
	}
	now := again.Refund.RefundCents
	got, err := o.Cancel(ctx, made.Code, day(194), &now)
	if err != nil {
		t.Fatalf("cancelling at the figure shown now: %v", err)
	}
	if got.RefundCents != now || !got.Late {
		t.Errorf("cancelled for %+v, want the %d shown, late", got, now)
	}
}
