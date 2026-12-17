package payments

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/push"
)

// A notification is shown on the owner's lock screen, to whoever is near the
// phone, so it says what happened and to which stay — the dates and the
// money — and leaves the guest's name to the console it opens. The guests in
// these fixtures are Ada Lovelace.
func assertNoGuestNameOnTheLockScreen(t *testing.T, ctx context.Context, tx pgx.Tx, code string, wantAtLeast int) {
	t.Helper()

	rows, err := tx.Query(ctx,
		"SELECT payload FROM jobs WHERE kind = $1 AND payload->>'tag' LIKE $2 || '%'",
		push.JobKind, code)
	if err != nil {
		t.Fatalf("reading queued notifications: %v", err)
	}
	defer rows.Close()

	n := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scanning: %v", err)
		}
		var note push.Notification
		if err := json.Unmarshal(raw, &note); err != nil {
			t.Fatalf("decoding: %v", err)
		}
		n++
		for _, part := range []string{"Ada", "Lovelace", "ada@example.com"} {
			if strings.Contains(note.Title+" "+note.Body, part) {
				t.Errorf("%q notification shows %q on the lock screen: %q", note.Title, part, note.Body)
			}
		}
	}
	if n < wantAtLeast {
		t.Errorf("%d notifications about %s, want at least %d", n, code, wantAtLeast)
	}
}

func TestANewBookingNotificationNamesNoGuest(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)
	assertNoGuestNameOnTheLockScreen(t, ctx, tx, made.Code, 1)
}

func TestAPaidTwiceNotificationNamesNoGuest(t *testing.T) {
	ctx, _, tx := setup(t)
	made := confirmed(t, ctx, tx)
	for _, intent := range []string{"pi_balance_a_" + made.Code, "pi_balance_b_" + made.Code} {
		if _, err := RecordCharge(ctx, tx, Charge{
			BookingCode: made.Code, StripeID: intent, Kind: KindBalance, AmountCents: made.Quote.BalanceCents,
		}); err != nil {
			t.Fatalf("recording %s: %v", intent, err)
		}
	}
	assertNoGuestNameOnTheLockScreen(t, ctx, tx, made.Code, 2)
}

func TestARefusedBalanceNotificationNamesNoGuest(t *testing.T) {
	ctx, q, tx := setup(t)
	code, _, _ := dueForCharge(t, ctx, tx)
	if _, err := tx.Exec(ctx, "UPDATE bookings SET balance_charge_at = $2 WHERE code = $1", code, day(-1)); err != nil {
		t.Fatalf("moving the charge date: %v", err)
	}
	if err := ChargeJob(q, tx, &offSession{decline: true, declined: "pi_declined"}, "")(ctx, nil); err != nil {
		t.Fatalf("running the charge job: %v", err)
	}
	if n := balanceNotices(t, ctx, tx, code); n != 1 {
		t.Fatalf("setup: %d refused-balance notices, want 1", n)
	}
	assertNoGuestNameOnTheLockScreen(t, ctx, tx, code, 2)
}

func TestAFailedRefundNotificationNamesNoGuest(t *testing.T) {
	ctx, q, tx := setup(t)
	made := confirmed(t, ctx, tx)
	if err := QueueManualRefund(ctx, q, made.Code, 2000, ""); err != nil {
		t.Fatalf("queueing the refund: %v", err)
	}
	gw := &refunder{}
	runQueuedRefunds(t, ctx, tx, gw, made.Code)
	refundID, _ := gw.lastID()
	if _, err := RecordRefundFailure(ctx, tx, RefundFailure{
		BookingCode: made.Code, RefundID: refundID, EventID: "evt_rf_lock_" + made.Code,
	}); err != nil {
		t.Fatalf("recording the failure: %v", err)
	}
	if n := failedRefundNotices(t, ctx, tx, made.Code); n != 1 {
		t.Fatalf("setup: %d failed-refund notices, want 1", n)
	}
	assertNoGuestNameOnTheLockScreen(t, ctx, tx, made.Code, 2)
}
