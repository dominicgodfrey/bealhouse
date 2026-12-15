package payments

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/occupancy"
	"bealhouse/internal/testdb"
)

// A guest's deposit landing at the same moment the owner blocks the nights
// that guest is holding (ADV-BOOK-1). The block has to lose cleanly — the room
// is the guest's — and the payment has to confirm the stay.
//
// Promoting the hold is an UPDATE of a row the exclusion constraint covers, so
// Postgres checks the constraint again for the new version of it. While the
// promotion took no lock on the room, a block inserted in the same instant
// could find the hold mid-update and wait for the payment, while the payment's
// re-check found the block's uncommitted row and waited for the block: a
// deadlock, and one of the two came back as 40P01. The block was the owner's
// screen saying something went wrong; the payment was a webhook failing and
// waiting on Stripe's retry. About one pair in a hundred did it, which is why
// this fires a few hundred.
func TestAPaymentLandingAsTheOwnerBlocksTheRoomIsNeverADeadlock(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()
	q := db.New(pool)

	// Inside this package's window (today+300), clear of the stays the other
	// tests here use.
	const first, last = 330, 390
	from, to := day(first), day(last)
	var codes []string
	cleanup := func() {
		ctx := context.Background()
		for _, code := range codes {
			_, _ = pool.Exec(ctx, "DELETE FROM jobs WHERE payload::text LIKE '%' || $1 || '%'", code)
		}
		_, _ = pool.Exec(ctx, "DELETE FROM bookings WHERE checkin >= $1 AND checkin < $2", from, to)
		_, _ = pool.Exec(ctx, "DELETE FROM room_occupancy WHERE during && daterange($1, $2, '[)')", from, to)
	}
	cleanup()
	t.Cleanup(cleanup)

	rooms, err := q.ListRooms(ctx)
	if err != nil || len(rooms) == 0 {
		t.Fatalf("listing rooms: %v", err)
	}

	for round := range 3 {
		cleanup()
		codes = codes[:0]

		type stay struct {
			made booking.Booking
			room int64
			in   int
		}
		var stays []stay
		for _, room := range rooms {
			for d := first; d+2 <= last; d += 2 {
				made, err := booking.Create(ctx, pool, booking.Request{
					RoomSlug: room.Slug, Checkin: day(d), Checkout: day(d + 2), Guests: 1,
					Guest: booking.Guest{
						Name: "Racer", Email: fmt.Sprintf("racer%d@example.test", d), Phone: "603-555-0100",
					},
					AcceptedPolicies: true,
				})
				if err != nil {
					t.Fatalf("holding %s at today+%d: %v", room.Slug, d, err)
				}
				codes = append(codes, made.Code)
				stays = append(stays, stay{made, room.ID, d})
			}
		}

		var (
			mu       sync.Mutex
			unclean  []error
			confirms int
		)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, s := range stays {
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				got, err := RecordCharge(ctx, pool, deposit(s.made, "pi_promote_"+s.made.Code))
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					unclean = append(unclean, fmt.Errorf("payment for %s: %w", s.made.Code, err))
				} else if got.Outcome == Confirmed {
					confirms++
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				// One night inside the guest's two.
				_, err := occupancy.Create(ctx, q, db.CreateOccupancyParams{
					RoomID:   s.room,
					Checkin:  pgtype.Date{Time: day(s.in + 1), Valid: true},
					Checkout: pgtype.Date{Time: day(s.in + 2), Valid: true},
					Kind:     "block", Source: "direct", Reason: "family visit",
				})
				if errors.Is(err, occupancy.ErrRoomTaken) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					unclean = append(unclean, fmt.Errorf("a block was written over %s", s.made.Code))
				} else {
					unclean = append(unclean, fmt.Errorf("block over %s: %w", s.made.Code, err))
				}
			}()
		}
		close(start)
		wg.Wait()

		if len(unclean) > 0 {
			t.Fatalf("round %d: %d unclean outcomes of %d pairs, first: %v", round, len(unclean), len(stays), unclean[0])
		}
		if confirms != len(stays) {
			t.Fatalf("round %d: %d of %d stays confirmed", round, confirms, len(stays))
		}
	}
}
