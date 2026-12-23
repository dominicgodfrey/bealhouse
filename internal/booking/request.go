package booking

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	db "bealhouse/internal/db/gen"
)

// requestIndex is the unique index that lets only one pending booking carry a
// request's name.
const requestIndex = "bookings_pending_hold_request"

// requestHash is what a named request is stored under: see migration 00034.
// Nil for a request with no name, and for one the owner makes in the console.
func (r Request) requestHash() *string {
	if r.HoldRequest == "" || r.Manual {
		return nil
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		r.HoldRequest, r.RoomSlug,
		r.Checkin.Format(time.DateOnly), r.Checkout.Format(time.DateOnly),
		fmt.Sprint(r.Guests),
	}, "\x00")))
	out := hex.EncodeToString(sum[:])
	return &out
}

// isSameRequest reports that another press under the same name committed first.
func isSameRequest(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == requestIndex
}

// heldBefore answers a press repeated because its answer was lost: the booking
// the first press made, while it still holds the room, with the details typed
// since if nothing has been opened with the processor. The hold runs to when it
// always did.
//
// Found by the request's name and never by the guest's address, which anybody
// may know: the answer carries a token that opens the payment.
func heldBefore(ctx context.Context, beginner Beginner, req Request) (Booking, bool, error) {
	hash := req.requestHash()
	if hash == nil {
		return Booking{}, false, nil
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return Booking{}, false, fmt.Errorf("booking: looking for an earlier press: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := db.New(tx)

	code, err := q.GetHeldBookingByRequest(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, false, nil
	}
	if err != nil {
		return Booking{}, false, fmt.Errorf("booking: looking for an earlier press: %w", err)
	}
	name, phone := strings.TrimSpace(req.Guest.Name), strings.TrimSpace(req.Guest.Phone)
	guestID, err := q.UpsertGuest(ctx, db.UpsertGuestParams{
		Email: strings.TrimSpace(req.Guest.Email), Name: name, Phone: phone,
	})
	if err != nil {
		return Booking{}, false, fmt.Errorf("booking: recording the guest: %w", err)
	}
	corrected, err := q.CorrectHeldGuest(ctx, db.CorrectHeldGuestParams{
		Code: code, GuestID: guestID, GuestName: &name, GuestPhone: &phone,
	})
	if err != nil {
		return Booking{}, false, fmt.Errorf("booking: recording the guest: %w", err)
	}
	made, err := Get(ctx, q, code)
	if err != nil {
		return Booking{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Booking{}, false, fmt.Errorf("booking: committing: %w", err)
	}
	// Only ever what this press said, and only once it is what the booking says:
	// the stored details are never sent back.
	if corrected > 0 {
		made.Guest = &req.Guest
	}
	return made, true, nil
}
