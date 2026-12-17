package payments

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"bealhouse/internal/booking"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/occupancy"
	"bealhouse/internal/testdb"
)

// Everything that can take, keep or give back one room, all at once and all
// committed on the pool, the way production runs it: guests holding it, guests
// paying for it on time and late, the sweeper reclaiming lapsed holds, the
// owner blocking and unblocking it, the owner taking phone bookings for it, and
// guests cancelling (adversarial pass, ADV-BOOK).
//
// The exclusion constraint already makes two overlapping occupancy rows
// impossible, so that is not what this checks. It checks the things that
// constraint cannot see: that a stay the database calls confirmed really does
// own its nights, that no two confirmed stays share a night whatever their
// occupancy says, that a cancelled or expired booking holds nothing, and that
// money never sits on a booking that is not going ahead without a refund queued
// for it. And that every loser of every race got an ordinary answer — a raw
// deadlock or an aborted transaction reaching a guest is a failure here too.
func TestEverythingThatTouchesARoomAtOnceLeavesItConsistent(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()
	q := db.New(pool)

	// Inside this package's window (today+300), clear of the 300-302 stay the
	// other tests here use.
	const first, last = 320, 327
	from, to := day(first), day(last)

	codes := struct {
		sync.Mutex
		all []string
	}{}
	cleanup := func() {
		ctx := context.Background()
		codes.Lock()
		for _, code := range codes.all {
			_, _ = pool.Exec(ctx, "DELETE FROM jobs WHERE payload::text LIKE '%' || $1 || '%'", code)
		}
		codes.Unlock()
		_, _ = pool.Exec(ctx, "DELETE FROM bookings WHERE checkin >= $1 AND checkin < $2", from, to)
		_, _ = pool.Exec(ctx, "DELETE FROM room_occupancy WHERE during && daterange($1, $2, '[)')", from, to)
	}
	cleanup()
	t.Cleanup(cleanup)

	roomID, err := q.GetRoomIDBySlug(ctx, "rose-chamber")
	if err != nil {
		t.Fatalf("looking up the room: %v", err)
	}

	remember := func(code string) {
		codes.Lock()
		codes.all = append(codes.all, code)
		codes.Unlock()
	}
	// A random booking in the window in one of the given states, so the
	// payers and the cancellers spend their turns on bookings they can act on.
	anyCode := func(statuses ...string) (string, bool) {
		var code string
		err := pool.QueryRow(ctx, `
			SELECT code FROM bookings
			WHERE checkin >= $1 AND checkin < $2 AND status = ANY($3)
			ORDER BY random() LIMIT 1`, from, to, statuses).Scan(&code)
		return code, err == nil
	}
	span := func(r *rand.Rand) (time.Time, time.Time) {
		// Two or three nights: the season's minimum stay here is two.
		start := first + r.IntN(last-first-2)
		end := min(start+2+r.IntN(2), last)
		return day(start), day(end)
	}

	var (
		mu       sync.Mutex
		failures []string
	)
	fail := func(who string, err error) {
		mu.Lock()
		failures = append(failures, fmt.Sprintf("%s: %v", who, err))
		mu.Unlock()
	}

	const rounds = 150
	actors := map[string]func(r *rand.Rand, i int){
		"guest": func(r *rand.Rand, i int) {
			in, out := span(r)
			made, err := booking.Create(ctx, pool, booking.Request{
				RoomSlug: "rose-chamber", Checkin: in, Checkout: out, Guests: 1,
				Guest: booking.Guest{
					Name: "Chaos", Email: fmt.Sprintf("chaos%d@example.test", i), Phone: "603-555-0100",
				},
				AcceptedPolicies: true,
			})
			if err == nil {
				remember(made.Code)
			} else if !booking.IsUnavailable(err) {
				fail("guest", err)
			}
		},
		"phone": func(r *rand.Rand, i int) {
			in, out := span(r)
			made, err := booking.Create(ctx, pool, booking.Request{
				RoomSlug: "rose-chamber", Checkin: in, Checkout: out, Guests: 1, Manual: true,
				Guest: booking.Guest{
					Name: "Phone", Email: fmt.Sprintf("phone%d@example.test", i), Phone: "603-555-0100",
				},
				AcceptedPolicies: true,
			})
			if err == nil {
				remember(made.Code)
			} else if !booking.IsUnavailable(err) {
				fail("phone", err)
			}
		},
		// The webhook, on time or late, and sometimes delivered twice.
		"payer": func(r *rand.Rand, i int) {
			code, ok := anyCode(booking.StatusPending, booking.StatusExpired, booking.StatusCancelled)
			if !ok {
				return
			}
			b, err := q.GetBookingForPayment(ctx, code)
			if err != nil {
				fail("payer reading", err)
				return
			}
			if b.Status == booking.StatusConfirmed {
				return
			}
			due := b.DepositCents
			if !b.BalanceChargeAt.Valid {
				due = b.TotalCents
			}
			if _, err := RecordCharge(ctx, pool, Charge{
				BookingCode: code, StripeID: "pi_chaos_" + code, Kind: KindDeposit, AmountCents: due,
			}); err != nil {
				fail("payer", err)
			}
		},
		// A guest dawdling past the TTL, and the sweeper finding them.
		"sweeper": func(r *rand.Rand, i int) {
			// Under the room's lock, as anything else rewriting a row the
			// exclusion constraint covers has to be: production never does
			// this, and the test must not deadlock where the code cannot. The
			// lock is its own statement: inside one statement Postgres is free
			// to lock the hold's row before the room, which is the order the
			// code never takes and which deadlocked now and then.
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(4771, $1::int)`, roomID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `
					UPDATE room_occupancy SET expires_at = now() - interval '1 second'
					WHERE kind = 'hold' AND id = (
					  SELECT id FROM room_occupancy
					  WHERE kind = 'hold' AND room_id = $1 AND during && daterange($2, $3, '[)')
					  ORDER BY random() LIMIT 1)`, roomID, from, to)
				return err
			})
			if err != nil {
				fail("ageing a hold", err)
				return
			}
			if _, _, err := booking.Sweep(ctx, q); err != nil {
				fail("sweeper", err)
			}
		},
		"owner": func(r *rand.Rand, i int) {
			if r.IntN(2) == 0 {
				var id int64
				err := pool.QueryRow(ctx, `
					SELECT id FROM room_occupancy
					WHERE kind = 'block' AND room_id = $1 AND during && daterange($2, $3, '[)')
					ORDER BY random() LIMIT 1`, roomID, from, to).Scan(&id)
				if err == nil {
					if _, err := q.DeleteBlock(ctx, id); err != nil {
						fail("unblocking", err)
					}
				}
				return
			}
			in, out := span(r)
			_, err := occupancy.Create(ctx, q, db.CreateOccupancyParams{
				RoomID: roomID, Checkin: pgtype.Date{Time: in, Valid: true},
				Checkout: pgtype.Date{Time: out, Valid: true}, Kind: "block", Source: "direct",
			})
			if err != nil && !errors.Is(err, occupancy.ErrRoomTaken) {
				fail("blocking", err)
			}
		},
		"canceller": func(r *rand.Rand, i int) {
			code, ok := anyCode(booking.StatusConfirmed)
			if !ok {
				return
			}
			_, err := Cancel(ctx, pool, code, day(first-30))
			if err != nil && !errors.Is(err, ErrNotCancellable) {
				fail("cancelling", err)
			}
		},
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	seed := uint64(time.Now().UnixNano())
	for name, act := range actors {
		for worker := range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := rand.New(rand.NewPCG(seed, uint64(len(name)*100+worker)))
				<-start
				for i := range rounds {
					act(r, worker*rounds+i)
				}
			}()
		}
	}
	close(start)
	wg.Wait()

	if len(failures) > 0 {
		t.Fatalf("%d unclean outcomes (seed %d), first: %s", len(failures), seed, strings.Join(failures[:min(5, len(failures))], "; "))
	}

	// Two confirmed stays sharing a night, read from the bookings rather than
	// from their occupancy: this is the double booking itself, and it would
	// survive any amount of correct occupancy if a confirmed stay could lose
	// its row.
	var shared int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM booking_rooms a
		JOIN bookings ba ON ba.id = a.booking_id AND ba.status = 'confirmed'
		JOIN booking_rooms b ON b.room_id = a.room_id AND b.booking_id > a.booking_id
		JOIN bookings bb ON bb.id = b.booking_id AND bb.status = 'confirmed'
		WHERE daterange(a.checkin, a.checkout, '[)') && daterange(b.checkin, b.checkout, '[)')
		  AND a.checkin >= $1 AND a.checkin < $2`, from, to).Scan(&shared); err != nil {
		t.Fatalf("looking for shared nights: %v", err)
	}
	if shared != 0 {
		t.Errorf("%d pairs of confirmed stays share a night", shared)
	}

	// Every confirmed stay owns exactly its own nights, as a booking and not a
	// hold the sweeper could take back.
	var unowned int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM bookings b JOIN booking_rooms br ON br.booking_id = b.id
		WHERE b.status = 'confirmed' AND b.checkin >= $1 AND b.checkin < $2
		  AND NOT EXISTS (
		    SELECT 1 FROM room_occupancy o
		    WHERE o.booking_id = b.id AND o.kind = 'booking' AND o.room_id = br.room_id
		      AND o.during = daterange(br.checkin, br.checkout, '[)'))`, from, to).Scan(&unowned); err != nil {
		t.Fatalf("looking for confirmed stays without their room: %v", err)
	}
	if unowned != 0 {
		t.Errorf("%d confirmed stays do not own their nights", unowned)
	}

	// Nothing a booking is not going ahead with still occupies the room, and a
	// pending one holds rather than books.
	var stray int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM room_occupancy o JOIN bookings b ON b.id = o.booking_id
		WHERE b.checkin >= $1 AND b.checkin < $2
		  AND (b.status IN ('cancelled', 'expired') OR (b.status = 'pending' AND o.kind <> 'hold'))`,
		from, to).Scan(&stray); err != nil {
		t.Fatalf("looking for stray occupancy: %v", err)
	}
	if stray != 0 {
		t.Errorf("%d occupancy rows belong to bookings that are not going ahead", stray)
	}

	// Money that landed on a stay that is not going ahead is on its way back.
	var kept int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM bookings b
		WHERE b.checkin >= $1 AND b.checkin < $2
		  AND b.amount_paid_cents > 0 AND b.status <> 'confirmed'
		  AND (b.status <> 'cancelled' OR NOT EXISTS (
		    SELECT 1 FROM jobs j WHERE j.kind = $3 AND j.payload->>'code' = b.code))`,
		from, to, RefundJobKind).Scan(&kept); err != nil {
		t.Fatalf("looking for money kept on a dead booking: %v", err)
	}
	if kept != 0 {
		t.Errorf("%d bookings not going ahead kept money with no refund queued", kept)
	}

	var confirmed, total int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status = 'confirmed'), count(*)
		FROM bookings WHERE checkin >= $1 AND checkin < $2`, from, to).Scan(&confirmed, &total); err != nil {
		t.Fatalf("counting: %v", err)
	}
	t.Logf("%d bookings, %d confirmed at the end", total, confirmed)
}
