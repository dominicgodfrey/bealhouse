package dates_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/availability"
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/payments"
)

// What day it is, and what follows from it.
//
//  13. What is due at booking and what is left for later follow from the
//     arrival date and today alone: under eight days away it is all due now;
//     otherwise half is, and the rest seven days before arrival. The room page,
//     the hold, the booking read back and the stored row say the same.
//  14. The rest falls due at noon at the inn on that day, not a moment sooner,
//     and stays due until it is paid.
//  15. Cancelling is on time through the last instant of the seventh day before
//     arrival at the inn, and late from the next one; from midnight on the day
//     of arrival it is not possible at all.
//  16. Tonight can be booked until midnight at the inn, and a payment that comes
//     in after its hold has gone can take the room back until then and no
//     later. A hold that is still there is honoured whenever it is paid.
//  17. Clock changes, month ends, New Year and 29 February alter none of it,
//     and nor does the zone the server is set to.

// firstDay and lastDay bound the calendars walked in full: five years, with a
// leap day and ten clock changes in them.
var (
	firstDay = dayOf(2026, 1, 1)
	lastDay  = dayOf(2030, 12, 31)
)

// awkward is the short list of days walked when not running deep: a stretch
// around each kind of date that goes wrong.
func awkward(n night) bool {
	y, m, d := n.ymd()
	near := func(x night, within int) bool { return n >= x-night(within) && n <= x+night(within) }
	switch {
	case near(sunday(y, 3, 2), 9) && y == 2027, near(sunday(y, 11, 1), 9) && y == 2027:
		return true
	case y == 2028 && (m == 2 && d > 26 || m == 3 && d < 10):
		return true
	case y == 2029 && m == 12 && d > 29 || y == 2030 && m == 1 && d < 9:
		return true
	}
	return false
}

func walked(n night) bool { return deep() || awkward(n) }

func TestTheReferenceCalendarIsACalendar(t *testing.T) {
	// The one place the reference is held up to somebody else's calendar, so
	// that the tests below are not comparing the application with a mistake.
	for d, at := dayOf(2025, 1, 1), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC); at.Year() < 2061; d, at = d+1, at.Add(24*time.Hour) {
		if d.String() != at.Format(time.DateOnly) {
			t.Fatalf("day %d is %s, and the reference calls it %s", int(d), at.Format(time.DateOnly), d)
		}
	}
	for _, c := range []struct {
		day  night
		hour int
		want string
	}{
		{dayOf(2027, 3, 14), 0, "2027-03-14T05:00:00Z"}, // the clocks go forward at 2am
		{dayOf(2027, 3, 14), 12, "2027-03-14T16:00:00Z"},
		{dayOf(2027, 11, 7), 0, "2027-11-07T04:00:00Z"}, // and back
		{dayOf(2027, 11, 7), 12, "2027-11-07T17:00:00Z"},
		{dayOf(2028, 7, 1), 0, "2028-07-01T04:00:00Z"},
	} {
		if got := c.day.at(c.hour).Format(time.RFC3339); got != c.want {
			t.Errorf("%s at %d:00 at the inn is %s, and the reference says %s", c.day, c.hour, c.want, got)
		}
	}
}

// Days, nights and months on, counted by Go and by Postgres, against the
// reference: every day of five years with every length of stay the inn sells.
func TestGoAndPostgresCountDaysAlike(t *testing.T) {
	pool := ownHouse(t)
	ctx := context.Background()

	for d := firstDay; d <= lastDay; d++ {
		if got := civil.Date(func() (int, time.Month, int) { y, m, dd := d.ymd(); return y, time.Month(m), dd }()); !got.Equal(d.civil()) {
			t.Fatalf("%s: civil.Date is %s", d, got)
		}
		for _, n := range append(oneTo(31), 7, 8, 365) {
			out := civil.AddDays(d.civil(), n)
			if out.Format(time.DateOnly) != (d + night(n)).String() {
				t.Fatalf("%s and %d days is %s", d, n, out.Format(time.DateOnly))
			}
			if got := civil.Nights(d.civil(), out); got != n {
				t.Fatalf("%s to %s is %d nights, not %d", d, out.Format(time.DateOnly), got, n)
			}
		}
		for months := 1; months <= 24; months++ {
			if got := civil.AddMonths(d.civil(), months).Format(time.DateOnly); got != d.monthsOn(months).String() {
				t.Fatalf("%s and %d months is %s, not %s", d, months, got, d.monthsOn(months))
			}
		}
	}

	// The three things the queries work out for themselves: how long a stay
	// is, which nights a range covers, and seven days before.
	rows, err := pool.Query(ctx, `
		SELECT (DATE '1970-01-01' + d)::text, n, (DATE '1970-01-01' + d + n)::text,
		       (DATE '1970-01-01' + d + n) - (DATE '1970-01-01' + d),
		       (DATE '1970-01-01' + d - 7)::text,
		       daterange(DATE '1970-01-01' + d, DATE '1970-01-01' + d + n, '[)') @> (DATE '1970-01-01' + d + n - 1),
		       daterange(DATE '1970-01-01' + d, DATE '1970-01-01' + d + n, '[)') @> (DATE '1970-01-01' + d + n)
		FROM generate_series($1::int, $2::int) d, generate_series(1, 31) n ORDER BY d, n`, int(firstDay), int(lastDay))
	if err != nil {
		t.Fatal(err)
	}
	var in, out, before string
	var n, long int
	var lastNight, checkoutDay bool
	d, want := firstDay, 1
	if _, err := pgx.ForEachRow(rows, []any{&in, &n, &out, &long, &before, &lastNight, &checkoutDay}, func() error {
		if in != d.String() || n != want || out != (d+night(n)).String() || long != n || before != (d-7).String() || !lastNight || checkoutDay {
			t.Fatalf("Postgres: %s for %d nights ends %s, is %d long, seven before is %s, has its last night %t and its checkout day %t",
				in, n, out, long, before, lastNight, checkoutDay)
		}
		if want++; want == 32 {
			d, want = d+1, 1
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if d != lastDay+1 {
		t.Fatalf("stopped at %s", d)
	}
}

func oneTo(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// "Today" and "the charge date" either side of every midnight and every noon at
// the inn for five years, whatever zone the server is in.
func TestTodayAndTheChargeDateTurnOverOnTheStroke(t *testing.T) {
	pool := ownHouse(t)
	saved := time.Local
	t.Cleanup(func() { time.Local = saved })
	var zones []*time.Location
	for _, name := range []string{"UTC", "America/New_York", "America/Los_Angeles", "Asia/Tokyo", "Pacific/Kiritimati"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		zones = append(zones, loc)
	}

	atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		check := func(today, charge night) {
			t.Helper()
			for _, zone := range zones {
				time.Local = zone
				if got := civil.Today(); !got.Equal(today.civil()) {
					t.Fatalf("at %s with the server in %s, today is %s, not %s", time.Now().UTC(), zone, got, today)
				}
				if got := payments.ChargeDay(time.Now()); !got.Equal(charge.civil()) {
					t.Fatalf("at %s with the server in %s, balances are due to %s, not %s", time.Now().UTC(), zone, got, charge)
				}
			}
		}
		for d := firstDay; d <= lastDay; d++ {
			setClock(t, d.at(0).Add(-1))
			check(d-1, d-1)
			setClock(t, d.at(0))
			check(d, d-1)
			for hour := 3; hour < 12; hour += 4 {
				setClock(t, d.at(hour))
				check(d, d-1)
			}
			setClock(t, d.at(12).Add(-1))
			check(d, d-1)
			setClock(t, d.at(12))
			check(d, d)
			setClock(t, d.at(20))
			check(d, d)
		}
	})
}

// halfUp and the two after it are the money rules said again from the
// decisions, in whole cents: half the total rounded up is due at booking; the
// processor keeps three percent, rounded up.
func halfUp(cents int64) int64  { return cents - cents/2 }
func cardFee(cents int64) int64 { return (cents*3 + 99) / 100 }
func withTax(cents int64) int64 { return cents + (cents*85+500)/1000 }
func runOf(id int64, in, out night) (sum int64) {
	for n := in; n < out; n++ {
		sum += priceOf(id, n)
	}
	return sum
}

// Booked on any day, for any arrival from today to nine days off and at the far
// end of what can be booked: what is due now, and when the rest is.
func TestWhatIsDueFollowsFromTheArrivalDate(t *testing.T) {
	pool := ownHouse(t)
	made, days := 0, 0
	overTheYears(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx, from, to night) {
		q := db.New(tx)
		rooms := allRooms(t, ctx, tx)
		mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
		priceEveryNight(t, ctx, tx, firstDay, lastDay+300, 1)
		const months = 6
		mustExec(t, ctx, tx, "UPDATE settings SET max_advance_months = $1, tax_rate = 0.085, hold_ttl_minutes = 15", months)

		for today := from; today <= to; today++ {
			if !walked(today) || !deep() && int(today)/2%2 == 0 {
				continue
			}
			days++
			// The first instant of the day, or the last.
			if today%2 == 0 {
				setClock(t, today.at(0))
			} else {
				setClock(t, (today + 1).at(0).Add(-1))
			}
			limit := today.monthsOn(months)
			for i, arrival := range []night{today - 1, today, today + 1, today + 2, today + 6, today + 7, today + 8, today + 9, today + 40, limit, limit + 1} {
				r := rooms[(int(today)+i)%len(rooms)]
				leaving := arrival + 1 + (today+arrival)%3
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				at := time.Now().UTC().Format(time.RFC3339Nano)

				page, pageErr := availability.Lookup(ctx, q, r.slug, &availability.Request{
					Checkin: arrival.civil(), Checkout: leaving.civil(), Guests: 1,
				})
				got, err := booking.Create(ctx, sp, hold(r.slug, arrival, leaving, 1))
				switch {
				case arrival < today:
					if !errors.Is(err, availability.ErrCheckinInPast) || !errors.Is(pageErr, availability.ErrCheckinInPast) {
						t.Fatalf("at %s, arriving %s: %v and %v", at, arrival, err, pageErr)
					}
				case arrival > limit:
					if !errors.Is(err, availability.ErrTooFarAhead) || !errors.Is(pageErr, availability.ErrTooFarAhead) {
						t.Fatalf("at %s, arriving %s: %v and %v", at, arrival, err, pageErr)
					}
				case err != nil || pageErr != nil:
					t.Fatalf("at %s, arriving %s: %v and %v", at, arrival, err, pageErr)
				default:
					made++
					total := withTax(runOf(r.id, arrival, leaving))
					due, later := total, ""
					if arrival-today >= 8 {
						due, later = halfUp(total), (arrival - 7).String()
					}
					if got.HoldExpiresAt == nil || got.HoldExpiresAt.Sub(time.Now()) != 15*time.Minute {
						t.Fatalf("at %s, the hold runs out at %v", at, got.HoldExpiresAt)
					}
					back, err := booking.Get(ctx, db.New(sp), got.Code)
					if err != nil {
						t.Fatal(err)
					}
					var stored, split string
					if err := sp.QueryRow(ctx, `
						SELECT coalesce(balance_charge_at::text, ''),
						       CASE WHEN checkin - $2::date >= 8 THEN (checkin - 7)::text ELSE '' END
						FROM bookings WHERE code = $1`, got.Code, today.civil()).Scan(&stored, &split); err != nil {
						t.Fatal(err)
					}
					if got.Quote.TotalCents != total || back.Quote.TotalCents != total || page.Quote.TotalCents != total {
						t.Fatalf("at %s, %s to %s: the total is %d, the hold says %d, read back %d, the room page %d", at, arrival, leaving,
							total, got.Quote.TotalCents, back.Quote.TotalCents, page.Quote.TotalCents)
					}
					if got.ChargeNowCents != due || back.ChargeNowCents != due || page.ChargeNowCents != due {
						t.Fatalf("at %s, arriving %s: %d is due now, the hold says %d, read back %d, the room page %d", at, arrival,
							due, got.ChargeNowCents, back.ChargeNowCents, page.ChargeNowCents)
					}
					if got.BalanceChargeOn != later || back.BalanceChargeOn != later || page.BalanceChargeOn != later || stored != later || split != later {
						t.Fatalf("at %s, arriving %s: the rest is due %q, the hold says %q, read back %q, the room page %q, the row %q, Postgres %q", at, arrival,
							later, got.BalanceChargeOn, back.BalanceChargeOn, page.BalanceChargeOn, stored, split)
					}
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}

				// The owner's way in: never the past, any distance, and no
				// charge of its own to come.
				if i%4 != 0 {
					continue
				}
				if sp, err = tx.Begin(ctx); err != nil {
					t.Fatal(err)
				}
				phoned, err := ownersConsole(sp).CreateBooking(ctx, manual(r.slug, arrival, leaving, 1))
				if (err == nil) != (arrival >= today) {
					t.Fatalf("at %s, by phone, arriving %s: %v", at, arrival, err)
				}
				if err == nil {
					back, err := booking.Get(ctx, db.New(sp), phoned.Code)
					if err != nil || back.BalanceChargeOn != "" || back.OutstandingCents != withTax(runOf(r.id, arrival, leaving)) {
						t.Fatalf("at %s, by phone, arriving %s: %+v %v", at, arrival, back, err)
					}
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	t.Logf("%d days, %d holds", days, made)
}

// A stay arriving on every day, booked nine days before and its deposit paid,
// then watched through every midnight and every noon until it arrives.
func TestCancellingAndTheBalanceTurnOverOnTheStroke(t *testing.T) {
	pool := ownHouse(t)
	type booked struct {
		code    string
		arrives night
		paid    int64
	}
	watched, cancelled := 0, 0
	overTheYears(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx, from, to night) {
		q := db.New(tx)
		rooms := allRooms(t, ctx, tx)
		mustExec(t, ctx, tx, "DELETE FROM jobs")
		mustExec(t, ctx, tx, "DELETE FROM bookings")
		mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
		priceEveryNight(t, ctx, tx, firstDay, lastDay+30, 1)
		mustExec(t, ctx, tx, "UPDATE settings SET refund_processing_rate = 0.03, tax_rate = 0.085")

		var live []booked

		// watch asks, at this instant, what each stay on the books would get.
		watch := func(today night) {
			t.Helper()
			for _, b := range live {
				watched++
				late := b.arrives-today < 7
				back := b.paid - cardFee(b.paid)
				if late {
					back = 0 // the deposit is what a late cancellation keeps
				}
				quote, err := payments.RefundFor(ctx, q, b.code, civil.Today())
				if err != nil {
					t.Fatal(err)
				}
				if b.arrives > today && (quote.Late != late || quote.RefundCents != back) {
					t.Fatalf("at %s, arriving %s: late is %t returning %d, and should be %t returning %d",
						time.Now().UTC(), b.arrives, quote.Late, quote.RefundCents, late, back)
				}
				// Really cancelling, on the days where the answer changes.
				if left := b.arrives - today; left != 7 && left != 6 && left != 1 && left != 0 {
					continue
				}
				cancelled++
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				did, err := payments.CancelAsQuoted(ctx, sp, b.code, civil.Today(), quote.RefundCents)
				if b.arrives <= today {
					if !errors.Is(err, payments.ErrStayUnderway) {
						t.Fatalf("at %s, arriving %s: cancelling answered %v", time.Now().UTC(), b.arrives, err)
					}
				} else if err != nil || did.Late != late || did.RefundCents != back {
					t.Fatalf("at %s, arriving %s: cancelling gave %+v %v", time.Now().UTC(), b.arrives, did, err)
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
		}
		// due asks which balances the job would take at this instant.
		due := func(today night, afterNoon bool) {
			t.Helper()
			list, err := payments.DueForBalanceCharge(ctx, q, payments.ChargeDay(time.Now()))
			if err != nil {
				t.Fatal(err)
			}
			listed := map[string]bool{}
			for _, d := range list {
				listed[d.Code] = true
			}
			for _, b := range live {
				want := b.arrives-7 < today || b.arrives-7 == today && afterNoon
				if listed[b.code] != want {
					t.Fatalf("at %s, arriving %s: the balance being due is %t, and should be %t", time.Now().UTC(), b.arrives, listed[b.code], want)
				}
			}
		}

		for today := from; today <= to; today++ {
			if !walked(today) {
				if len(live) > 0 {
					live = nil
					mustExec(t, ctx, tx, "DELETE FROM bookings")
				}
				continue
			}
			setClock(t, today.at(0))
			watch(today)
			due(today, false)

			setClock(t, today.at(9))
			arrives := today + 9
			r := rooms[int(arrives)%len(rooms)]
			made, err := booking.Create(ctx, tx, hold(r.slug, arrives, arrives+2, 1))
			if err != nil {
				t.Fatalf("on %s, holding %s: %v", today, arrives, err)
			}
			if _, err := payments.RecordCharge(ctx, tx, payments.Charge{
				BookingCode: made.Code, StripeID: "pi_" + made.Code, Kind: payments.KindDeposit, AmountCents: made.ChargeNowCents,
			}); err != nil {
				t.Fatalf("on %s, paying for %s: %v", today, arrives, err)
			}
			live = append(live, booked{made.Code, arrives, made.ChargeNowCents})

			setClock(t, today.at(12).Add(-1))
			due(today, false)
			setClock(t, today.at(12))
			due(today, true)
			setClock(t, (today + 1).at(0).Add(-1))
			watch(today)
			due(today, true)

			if live[0].arrives <= today {
				mustExec(t, ctx, tx, "DELETE FROM bookings WHERE code = $1", live[0].code)
				live = live[1:]
			}
		}
	})
	t.Logf("%d refund quotes and %d cancellations either side of midnight", watched, cancelled)
}

// A stay booked for tonight and paid for late, a moment before midnight and as
// midnight strikes, with its hold still there, swept with a payment under way,
// and expired. Nor is the payment opened, once the night has gone.
func TestALatePaymentIsNeverGivenANightThatIsOver(t *testing.T) {
	pool := ownHouse(t)
	tried := 0
	overTheYears(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx, from, to night) {
		q := db.New(tx)
		rooms := allRooms(t, ctx, tx)
		mustExec(t, ctx, tx, "DELETE FROM jobs")
		mustExec(t, ctx, tx, "DELETE FROM bookings")
		mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
		priceEveryNight(t, ctx, tx, firstDay, lastDay+30, 1)
		for tonight := from; tonight <= to; tonight++ {
			if !walked(tonight) || !deep() && tonight%2 == 0 {
				continue
			}
			setClock(t, tonight.at(20))
			var made []booking.Booking
			for i, how := range []string{"held", "pending", "expired"} {
				b, err := booking.Create(ctx, tx, hold(rooms[i].slug, tonight, tonight+1+night(i), 1))
				if err != nil {
					t.Fatalf("booking tonight, %s: %v", tonight, err)
				}
				if how != "expired" {
					if _, err := payments.Open(ctx, q, cards{}, b.Code); err != nil {
						t.Fatal(err)
					}
				}
				if how != "held" {
					mustExec(t, ctx, tx, `UPDATE room_occupancy SET expires_at = now() - interval '1 second'
						WHERE booking_id = (SELECT id FROM bookings WHERE code = $1)`, b.Code)
				}
				made = append(made, b)
			}
			// The database's clock may be past this night's: the hold that is
			// meant to last has to, by that clock.
			mustExec(t, ctx, tx, `UPDATE room_occupancy SET expires_at = now() + interval '1 day'
				WHERE booking_id = (SELECT id FROM bookings WHERE code = $1)`, made[0].Code)
			if _, _, err := booking.Sweep(ctx, q); err != nil {
				t.Fatal(err)
			}

			for _, over := range []bool{false, true} {
				midnight := (tonight + 1).at(0)
				if !over {
					midnight = midnight.Add(-1)
				}
				setClock(t, midnight)
				for i, b := range made {
					if at, err := booking.Get(ctx, q, b.Code); err != nil || at.Status != []string{"pending", "pending", "expired"}[i] || (at.HoldExpiresAt != nil) != (i == 0) {
						t.Fatalf("%s: %+v %v", tonight, at, err)
					}
					tried++
					want, status := payments.Confirmed, "confirmed"
					if over && i > 0 {
						want, status = payments.RefundDue, "cancelled"
					}
					sp, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					// Opened is what would be kept: never money only to be sent back.
					_, refusal := payments.Open(ctx, db.New(sp), cards{}, b.Code)
					if opens := i < 2 && want == payments.Confirmed; opens != (refusal == nil) ||
						!opens && !errors.Is(refusal, payments.ErrNotPayable) {
						t.Fatalf("at %s, opening a payment for tonight, %s, for booking %d (held, swept, expired): %v",
							time.Now().UTC(), tonight, i+1, refusal)
					}
					res, err := payments.RecordCharge(ctx, sp, payments.Charge{
						BookingCode: b.Code, StripeID: "pi_" + b.Code, Kind: payments.KindFull, AmountCents: b.ChargeNowCents,
					})
					if err != nil {
						t.Fatal(err)
					}
					after, err := booking.Get(ctx, db.New(sp), b.Code)
					if err != nil || res.Outcome != want || after.Status != status {
						t.Fatalf("at %s, paying for tonight, %s, from booking %d (held, swept, expired): %s and %s, and it should be %s (%v)",
							time.Now().UTC(), tonight, i+1, res.Outcome, after.Status, want, err)
					}
					if err := sp.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			mustExec(t, ctx, tx, "DELETE FROM bookings")
		}
	})
	t.Logf("%d late payments either side of midnight", tried)
}
