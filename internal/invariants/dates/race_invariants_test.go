package dates_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/availability"
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/payments"
	"bealhouse/internal/rates"
	"bealhouse/internal/testdb"
)

// The same rules with everybody at it at once, committed, on a few rooms and a
// few nights. Two watchers read the whole house over and over while it goes on,
// each time in one statement and so at one instant, so a moment in which two
// people have a room is caught even if it is put right afterwards. Then what
// each caller was told is held up against how things ended.

// wrongAt lists every way the rows break the rules at one instant.
const wrongAt = `
	WITH span AS (SELECT $1::date AS a, $2::date AS z),
	mine AS (
	  SELECT b.id, b.code, b.status, b.checkin, b.checkout, b.room_subtotal_cents, b.balance_charge_at
	  FROM bookings b, span WHERE b.checkin < z AND b.checkout > a
	),
	nights AS (
	  SELECT o.room_id, o.id, o.kind, o.booking_id, n::date AS night
	  FROM room_occupancy o, span, generate_series(lower(o.during), upper(o.during) - 1, interval '1 day') n
	  WHERE o.during && daterange(a, z, '[)')
	)
	SELECT 'room ' || room_id || ' has ' || count(*) || ' holders on ' || night
	FROM nights GROUP BY room_id, night HAVING count(*) > 1
	UNION ALL
	SELECT x.code || ' and ' || y.code || ' are both confirmed in room ' || rx.room_id
	FROM mine x JOIN booking_rooms rx ON rx.booking_id = x.id
	JOIN booking_rooms ry ON ry.room_id = rx.room_id AND ry.checkin < rx.checkout AND rx.checkin < ry.checkout
	JOIN mine y ON y.id = ry.booking_id
	WHERE x.status = 'confirmed' AND y.status = 'confirmed' AND x.id < y.id
	UNION ALL
	SELECT m.code || ' is ' || m.status || ' and holds ' || coalesce(string_agg(n.kind || ' ' || n.night, ', ' ORDER BY n.night), 'nothing')
	FROM mine m JOIN booking_rooms r ON r.booking_id = m.id LEFT JOIN nights n ON n.booking_id = m.id
	GROUP BY m.id, m.code, m.status, r.room_id, r.checkin, r.checkout
	HAVING CASE m.status
	  WHEN 'confirmed' THEN count(n.night) FILTER (WHERE n.kind = 'booking' AND n.room_id = r.room_id AND n.night >= r.checkin AND n.night < r.checkout) <> r.checkout - r.checkin
	                        OR count(n.night) <> r.checkout - r.checkin
	  WHEN 'pending' THEN count(n.night) NOT IN (0, r.checkout - r.checkin) OR bool_or(n.kind <> 'hold')
	  ELSE count(n.night) > 0 END
	UNION ALL
	SELECT m.code || ' was sold nights that do not add up'
	FROM mine m JOIN booking_rooms r ON r.booking_id = m.id
	WHERE (SELECT sum(p::bigint) FROM jsonb_array_elements_text(r.nightly_prices) p) <> m.room_subtotal_cents
	   OR jsonb_array_length(r.nightly_prices) <> r.checkout - r.checkin
	   OR r.checkin <> m.checkin OR r.checkout <> m.checkout
	   OR m.balance_charge_at <> m.checkin - 7`

func wrong(ctx context.Context, q querier, from, to night) ([]string, error) {
	rows, err := q.Query(ctx, wrongAt, from.civil(), to.civil())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func TestEverybodyAtOnceKeepsTheRoomsStraight(t *testing.T) {
	pool, ctx := ownHouse(t), context.Background()
	q, ops := db.New(pool), ownersConsole(pool)
	rooms := allRooms(t, ctx, pool)
	contested := rooms[:min(3, len(rooms))]

	const nights = 6
	first := parseNight(t, civil.Today().Format(time.DateOnly)) + 100
	last := first + nights
	t.Cleanup(func() {
		testdb.ResetBookings(t, pool)
		testdb.ResetOccupancy(t, pool)
		testdb.ResetJobs(t, pool)
	})

	// What callers were told, by booking code.
	type told struct{ held, confirmed, refunded, cancelled, tried bool }
	var mu sync.Mutex
	said := map[string]*told{}
	blocks, unblocked := map[int64]bool{}, map[int64]bool{} // put there, and asked to go
	var problems []string
	note := func(code string, set func(*told)) {
		mu.Lock()
		defer mu.Unlock()
		if said[code] == nil {
			said[code] = &told{}
		}
		set(said[code])
	}
	fail := func(who string, err error) {
		mu.Lock()
		defer mu.Unlock()
		if len(problems) < 20 {
			problems = append(problems, fmt.Sprintf("%s: %v", who, err))
		}
	}
	anyBooking := func(r *rand.Rand) (string, bool) {
		var code string
		err := pool.QueryRow(ctx, `SELECT code FROM (
			SELECT code FROM bookings WHERE checkin < $2 AND checkout > $1 ORDER BY id DESC LIMIT 40) recent
			ORDER BY random() LIMIT 1`, first.civil(), last.civil()).Scan(&code)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			fail("finding a booking", err)
		}
		return code, err == nil
	}
	span := func(r *rand.Rand) (night, night) {
		a := r.IntN(nights - 1)
		b := a + 2 + r.IntN(min(3, nights-a-1))
		return first + night(a), first + night(min(b, nights))
	}

	turnedDown := func(err error) bool { return errors.As(err, new(console.BadRequest)) }
	var paid atomic.Int64
	acts := []struct {
		who    string
		copies int // how many of them at once
		does   func(r *rand.Rand)
	}{
		{"a guest", 4, func(r *rand.Rand) {
			in, out := span(r)
			req := hold(contested[r.IntN(len(contested))].slug, in, out, 1)
			req.Guest.Email = fmt.Sprintf("invariant%d@example.test", r.IntN(50))
			made, err := booking.Create(ctx, pool, req)
			if err == nil {
				note(made.Code, func(x *told) { x.held = true })
			} else if !booking.IsUnavailable(err) {
				fail("a guest", err)
			}
		}},
		{"the owner, by phone", 1, func(r *rand.Rand) {
			in, out := span(r)
			made, err := ops.CreateBooking(ctx, manual(contested[r.IntN(len(contested))].slug, in, out-night(r.IntN(2)), 1))
			if err == nil {
				note(made.Code, func(x *told) { x.confirmed = true })
			} else if !turnedDown(err) {
				fail("the owner, by phone", err)
			}
		}},
		{"a payment", 3, func(r *rand.Rand) {
			code, ok := anyBooking(r)
			if !ok {
				return
			}
			b, err := booking.Get(ctx, q, code)
			if err != nil {
				fail("reading a booking", err)
				return
			}
			amount := b.Quote.DepositCents
			if b.BalanceChargeOn == "" {
				amount = b.Quote.TotalCents
			}
			charge := payments.Charge{BookingCode: code, StripeID: fmt.Sprintf("pi_race_%s_%d", code, paid.Add(1)), Kind: payments.KindDeposit, AmountCents: amount}
			for range 1 + r.IntN(2) { // delivered twice, sometimes
				res, err := payments.RecordCharge(ctx, pool, charge)
				switch {
				case err != nil:
					fail("a payment", err)
				case res.Outcome == payments.Confirmed:
					note(code, func(x *told) { x.confirmed = true })
				case res.Outcome == payments.RefundDue:
					note(code, func(x *told) { x.refunded = true })
				case res.Outcome != payments.AlreadyApplied:
					fail("a payment", fmt.Errorf("came out %q", res.Outcome))
				}
			}
		}},
		{"a pay page", 1, func(r *rand.Rand) {
			if code, ok := anyBooking(r); ok {
				if _, err := payments.Open(ctx, q, cards{}, code); err != nil && !errors.Is(err, payments.ErrNotPayable) && !errors.Is(err, payments.ErrNothingToPay) {
					fail("a pay page", err)
				}
			}
		}},
		{"a cancellation", 2, func(r *rand.Rand) {
			if code, ok := anyBooking(r); ok {
				note(code, func(x *told) { x.tried = true })
				if _, err := payments.Cancel(ctx, pool, code, civil.Today()); err == nil {
					note(code, func(x *told) { x.cancelled = true })
				} else if !errors.Is(err, payments.ErrNotCancellable) {
					fail("a cancellation", err)
				}
			}
		}},
		{"a block", 1, func(r *rand.Rand) {
			in, out := span(r)
			if r.IntN(8) == 0 {
				all, err := ops.BlockAll(ctx, console.NewBlock{From: in.String(), To: (in + 1).String()})
				if err != nil {
					fail("blocking the house", err)
				}
				mu.Lock()
				for _, b := range all.Blocked {
					blocks[b.ID] = true
				}
				mu.Unlock()
				return
			}
			id, err := ops.Block(ctx, console.NewBlock{RoomID: contested[r.IntN(len(contested))].id, From: in.String(), To: (out - 1).String()})
			if err == nil {
				mu.Lock()
				blocks[id] = true
				mu.Unlock()
			} else if !turnedDown(err) {
				fail("a block", err)
			}
		}},
		{"an unblock", 2, func(r *rand.Rand) {
			for range 3 {
				var id int64
				var kind string
				err := pool.QueryRow(ctx, "SELECT id, kind FROM room_occupancy WHERE during && daterange($1, $2, '[)') ORDER BY kind <> 'block', random() LIMIT 1",
					first.civil(), last.civil()).Scan(&id, &kind)
				if errors.Is(err, pgx.ErrNoRows) {
					return
				}
				mu.Lock()
				unblocked[id] = true
				mu.Unlock()
				// Given a stay's row as readily as a block's.
				if err = ops.Unblock(ctx, id); err != nil && !errors.Is(err, console.ErrNotFound) {
					fail("an unblock", err)
				} else if err == nil && kind != "block" {
					fail("an unblock", fmt.Errorf("took away a %s", kind))
				}
			}
		}},
		{"the clock and the sweeper", 1, func(r *rand.Rand) {
			// Moving a hold's end is the test's doing and not the application's.
			// It rewrites the row, so it queues for the room as every claim does,
			// or it would deadlock with one.
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				id := contested[r.IntN(len(contested))].id
				if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(4771, $1::int)", id); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE room_occupancy SET expires_at = now() - interval '1 second'
					WHERE room_id = $3 AND kind = 'hold' AND during && daterange($1, $2, '[)') AND random() < 0.6`,
					first.civil(), last.civil(), id)
				return err
			}); err != nil {
				fail("the clock", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE bookings SET payment_started_at = now() - interval '1 day'
				WHERE id IN (SELECT id FROM bookings WHERE status = 'pending' AND checkin < $2 AND checkout > $1 AND payment_started_at IS NOT NULL AND random() < 0.4 FOR UPDATE SKIP LOCKED)`,
				first.civil(), last.civil()); err != nil {
				fail("the clock", err)
			}
			if _, _, err := booking.Sweep(ctx, q); err != nil {
				fail("the sweeper", err)
			}
		}},
	}

	until := time.Now().Add(time.Duration(pick(1000, 60_000*setting(t, "INVARIANTS_MINUTES", 5))) * time.Millisecond)
	ctxWatch, stop := context.WithCancel(ctx)
	var crowd, watchers sync.WaitGroup
	var did [8]atomic.Int64
	var looks atomic.Int64
	for i, a := range acts {
		for copyOf := range a.copies {
			crowd.Go(func() {
				r := rand.New(rand.NewPCG(seed(t), uint64(100*i+copyOf)))
				for time.Now().Before(until) {
					a.does(r)
					did[i].Add(1)
				}
			})
		}
	}
	for range 2 {
		watchers.Go(func() {
			for ctxWatch.Err() == nil {
				found, err := wrong(ctx, pool, first, last)
				if err != nil {
					fail("a watcher", err)
				}
				for _, w := range found {
					fail("seen while it was going on", errors.New(w))
				}
				looks.Add(1)
			}
		})
	}
	if deep() {
		// The monthly job, which rewrites every price there is.
		watchers.Go(func() {
			for ctxWatch.Err() == nil {
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					_, err := rates.RebuildHorizon(ctx, db.New(tx))
					return err
				}); err != nil {
					fail("rebuilding the rates", err)
				}
				time.Sleep(2 * time.Second)
			}
		})
	}
	crowd.Wait()
	stop()
	watchers.Wait()

	var tally []string
	for i, a := range acts {
		tally = append(tally, fmt.Sprintf("%s %d", a.who, did[i].Load()))
	}
	var held, confirmed, refunded, cancelled int
	for _, x := range said {
		for n, was := range map[*int]bool{&held: x.held, &confirmed: x.confirmed, &refunded: x.refunded, &cancelled: x.cancelled} {
			if was {
				*n++
			}
		}
	}
	t.Logf("seed %d: %s; %d rooms held, %d stays confirmed, %d refunded, %d cancelled, %d blocks, looked at %d times",
		seed(t), strings.Join(tally, ", "), held, confirmed, refunded, cancelled, len(blocks), looks.Load())
	if len(problems) > 0 {
		t.Fatalf("%s", strings.Join(problems, "\n"))
	}

	// How it ended, against what everybody was told.
	rows, err := pool.Query(ctx, "SELECT code, status FROM bookings WHERE checkin < $2 AND checkout > $1", first.civil(), last.civil())
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	var code, is string
	if _, err := pgx.ForEachRow(rows, []any{&code, &is}, func() error { status[code] = is; return nil }); err != nil {
		t.Fatal(err)
	}
	for code, x := range said {
		is := status[code]
		switch {
		case is == "":
			t.Errorf("%s was made and is nowhere", code)
		case x.cancelled && is != "cancelled":
			t.Errorf("%s was cancelled and is %s", code, is)
		case x.confirmed && !x.tried && is != "confirmed":
			t.Errorf("%s was confirmed, nobody cancelled it, and it is %s", code, is)
		case x.refunded && is != "cancelled":
			t.Errorf("%s was refunded and is %s", code, is)
		}
	}
	for code, is := range status {
		if is == "confirmed" && said[code] != nil && !said[code].confirmed {
			t.Errorf("%s is confirmed and nobody was told so", code)
		}
	}
	rows, err = pool.Query(ctx, "SELECT id FROM room_occupancy WHERE kind = 'block'")
	if err != nil {
		t.Fatal(err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	for id := range blocks {
		if !unblocked[id] && !slices.Contains(standing, id) {
			t.Errorf("block %d was put there, nobody took it away, and it is gone", id)
		}
	}

	// And left alone: every hold ends, and what is on sale is what is free.
	for _, sql := range []string{
		"UPDATE room_occupancy SET expires_at = now() - interval '1 second' WHERE kind = 'hold' AND during && daterange($1, $2, '[)')",
		"UPDATE bookings SET payment_started_at = now() - interval '1 day' WHERE status = 'pending' AND payment_started_at IS NOT NULL AND checkin < $2 AND checkout > $1",
	} {
		if _, err := pool.Exec(ctx, sql, first.civil(), last.civil()); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := booking.Sweep(ctx, q); err != nil {
		t.Fatal(err)
	}
	var waiting int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM bookings WHERE status = 'pending' AND checkin < $2 AND checkout > $1)
		+ (SELECT count(*) FROM room_occupancy WHERE kind = 'hold' AND during && daterange($1, $2, '[)'))`, first.civil(), last.civil()).Scan(&waiting); err != nil || waiting > 0 {
		t.Errorf("%d holds are still waiting (%v)", waiting, err)
	}
	if found, err := wrong(ctx, pool, first, last); err != nil || len(found) > 0 {
		t.Errorf("at the end: %q %v", found, err)
	}
	for a := range night(nights) {
		for b := a + 1; b <= nights; b++ {
			res, err := availability.Search(ctx, q, availability.Request{Checkin: (first + a).civil(), Checkout: (first + b).civil(), Guests: 1, Owner: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range contested {
				var held int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM room_occupancy WHERE room_id = $1 AND lower(during) < $3 AND upper(during) > $2`,
					r.id, (first + a).civil(), (first + b).civil()).Scan(&held); err != nil {
					t.Fatal(err)
				}
				offered := slices.ContainsFunc(res.Rooms, func(x availability.Room) bool { return x.ID == r.id })
				if offered != (held == 0) {
					t.Errorf("%s, nights %d to %d: on sale %t with %d holders", r.slug, a, b, offered, held)
				}
			}
		}
	}
}
