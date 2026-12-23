package dates_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bealhouse/internal/availability"
	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/httpx"
	"bealhouse/internal/rates"
	"bealhouse/internal/testdb"
)

// What is on sale, to whom, and at what price.
//
//  8. Every night sold has a price, and what is charged is the sum of the
//     prices of exactly those nights, with the tax worked out once on the sum.
//     A stay already sold keeps the prices it was sold at.
//  9. The website sells a room for a stay exactly when the room sleeps the
//     party, every night is priced and free, the stay is at least the minimum
//     of the night of arrival and at most the longest stay, and the arrival is
//     neither past nor beyond the booking-ahead limit.
//  10. The date picker offers a stay exactly when some one room is on sale for
//     all of it: it never offers what the server would refuse and never hides
//     what it would sell.
//  11. Search, the room page, the hold and the same three over HTTP agree.
//  12. The owner's own bookings skip the minimum, the longest stay (up to a
//     year) and the limit, and nothing else.
//  18. A night costs what the highest-priority season that covers it and prices
//     the room says, the newest season on a tie, and is not on sale without one.

// ask runs the website's own modules over what the server said. It needs Node,
// which every machine that can build the site has; without it the rest of each
// test still runs.
func ask(t *testing.T, question any) (answers struct {
	Choices [][]string
	Days    []string
	Months  []string
	Todays  []string
}, asked bool) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("no node here: the website's half of this was not asked")
		return answers, false
	}
	in, err := json.Marshal(question)
	if err != nil {
		t.Fatal(err)
	}
	var out, problems bytes.Buffer
	cmd := exec.Command(node, "--experimental-strip-types", "--no-warnings", "../../../web/unit/answers.mjs")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &out, &problems
	if err := cmd.Run(); err != nil {
		t.Fatalf("asking the website: %v\n%s", err, problems.String())
	}
	if err := json.Unmarshal(out.Bytes(), &answers); err != nil {
		t.Fatalf("reading the website's answer: %v", err)
	}
	return answers, true
}

// The website's dates against the reference, day by day for five years.
func TestTheWebsiteCountsDaysAlike(t *testing.T) {
	type sum struct {
		From  string `json:"from"`
		Count int    `json:"count"`
	}
	var q struct {
		Days     []sum   `json:"days"`
		Months   []sum   `json:"months"`
		Instants []int64 `json:"instants"`
	}
	var days, months, todays []string
	for d := firstDay; d <= lastDay; d++ {
		for _, n := range []int{-7, -1, 1, 2, 7, 8, 31, 365} {
			q.Days = append(q.Days, sum{d.String(), n})
			days = append(days, fmt.Sprintf("%s %d", d+night(n), n))
		}
		for n := 1; n <= 13; n++ {
			q.Months = append(q.Months, sum{d.String(), n})
			months = append(months, d.monthsOn(n).String())
		}
		q.Instants = append(q.Instants, d.at(0).UnixMilli()-1, d.at(0).UnixMilli(), d.at(12).UnixMilli())
		todays = append(todays, (d - 1).String(), d.String(), d.String())
	}
	got, ok := ask(t, q)
	if !ok {
		t.Skip("node is not installed")
	}
	for _, c := range []struct {
		what      string
		want, got []string
	}{{"adding days", days, got.Days}, {"adding months", months, got.Months}, {"today", todays, got.Todays}} {
		if len(c.want) != len(c.got) {
			t.Fatalf("%s: %d answers to %d questions", c.what, len(c.got), len(c.want))
		}
		for i := range c.want {
			if c.want[i] != c.got[i] {
				t.Fatalf("%s, question %d: the website says %s, and it is %s", c.what, i, c.got[i], c.want[i])
			}
		}
	}
}

// Every arrival in five years with every length of stay: sold up to the longest
// stay and refused past it, and priced as exactly its own nights.
func TestEveryStayIsPricedAsItsOwnNights(t *testing.T) {
	pool := ownHouse(t)
	stays, kept := 0, 0
	overTheYears(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx, from, to night) {
		q := db.New(tx)
		rooms := allRooms(t, ctx, tx)
		mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
		priceEveryNight(t, ctx, tx, firstDay, lastDay+400, 1)
		mustExec(t, ctx, tx, "UPDATE settings SET max_advance_months = 6, max_stay_nights = 31, tax_rate = 0.085")

		check := func(res availability.Result, in, out night) int {
			t.Helper()
			if len(res.Rooms) != len(rooms) {
				t.Fatalf("%s to %s: %d rooms on sale of %d, all priced and empty", in, out, len(res.Rooms), len(rooms))
			}
			for _, r := range res.Rooms {
				var sum int64
				for i, cents := range r.NightlyCents {
					if cents != priceOf(r.ID, in+night(i)) {
						t.Fatalf("%s to %s in %s: night %d is charged %d and costs %d", in, out, r.Slug, i+1, cents, priceOf(r.ID, in+night(i)))
					}
					sum += cents
				}
				if len(r.NightlyCents) != int(out-in) || r.Quote.Nights != int(out-in) || res.Nights != int(out-in) ||
					sum != runOf(r.ID, in, out) || r.Quote.RoomSubtotalCents != sum || r.Quote.TotalCents != withTax(sum) ||
					r.Quote.DepositCents+r.Quote.BalanceCents != r.Quote.TotalCents {
					t.Fatalf("%s to %s in %s: %d nights at %d are quoted as %+v", in, out, r.Slug, int(out-in), sum, r.Quote)
				}
			}
			return len(res.Rooms)
		}

		for in := from; in <= to; in++ {
			if !walked(in) || !deep() && in%4 != 0 {
				continue
			}
			if today := in - 100; time.Now().Before(today.at(9)) {
				setClock(t, today.at(9))
			}
			for long := 1; long <= 32; long++ {
				out := in + night(long)
				res, err := availability.Search(ctx, q, availability.Request{Checkin: in.civil(), Checkout: out.civil(), Guests: 1})
				if long == 32 {
					if !errors.Is(err, availability.ErrStayTooLong) {
						t.Fatalf("%s for %d nights: %v", in, long, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s for %d nights: %v", in, long, err)
				}
				stays += check(res, in, out)
			}
			for _, long := range []int{1, 32, 59 + int(in)%60, 365} {
				res, err := availability.Search(ctx, q, availability.Request{Checkin: in.civil(), Checkout: (in + night(long)).civil(), Guests: 1, Owner: true})
				if err != nil {
					t.Fatalf("the owner, %s for %d nights: %v", in, long, err)
				}
				stays += check(res, in, in+night(long))
			}
			if _, err := availability.Search(ctx, q, availability.Request{Checkin: in.civil(), Checkout: (in + 366).civil(), Guests: 1, Owner: true}); !errors.Is(err, availability.ErrStayTooLong) {
				t.Fatalf("the owner, %s for 366 nights: %v", in, err)
			}

			// Sold, repriced, read back: what was agreed stands.
			long := 1 + int(in)%31
			r := rooms[int(in)%len(rooms)]
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			made, err := booking.Create(ctx, sp, hold(r.slug, in, in+night(long), 1))
			if err != nil {
				t.Fatalf("holding %s for %d nights: %v", in, long, err)
			}
			mustExec(t, ctx, sp, "UPDATE rate_calendar SET price_cents = price_cents + 5000 WHERE date BETWEEN $1 AND $2", in.civil(), (in + 40).civil())
			mustExec(t, ctx, sp, "UPDATE settings SET tax_rate = 0.09")
			back, err := booking.Get(ctx, db.New(sp), made.Code)
			if err != nil {
				t.Fatal(err)
			}
			var want []int64
			for n := range long {
				want = append(want, priceOf(r.id, in+night(n)))
			}
			if back.Quote.TotalCents != withTax(runOf(r.id, in, in+night(long))) || len(back.Rooms) != 1 || !slices.Equal(back.Rooms[0].NightlyCents, want) {
				t.Fatalf("%s for %d nights was sold at %d and reads back as %+v", in, long, made.Quote.TotalCents, back)
			}
			kept++
			if err := sp.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Logf("%d stays priced, %d sold and repriced around", stays, kept)
}

// A night in a small world: what it takes to sell it.
const (
	unpriced = 0
	occupied = 1 // priced, and somebody has it
	// 2 and up: free, with that number less one as the minimum stay
)

// Every combination of nights (unpriced, taken, or free with a minimum stay of
// one, two or three) that a room of so many nights can have, seven at a time,
// with today, the booking-ahead limit and the longest stay falling in every
// place across them. For every stay in each: what the search sells, what the
// calendar sends, what the picker makes of it, and what a hold gets.
func TestTheWebsiteSellsExactlyWhatTheRulesAllow(t *testing.T) {
	pool := ownHouse(t)
	nights := setting(t, "INVARIANTS_NIGHTS", pick(3, 5))
	const kinds = 5
	worlds := 1
	for range nights {
		worlds *= kinds
	}
	r := rand.New(rand.NewPCG(seed(t), 2))
	first := dayOf(2027, 10, 30) // over a month's end and a clock change
	const months = 6

	type asked struct {
		Calendars []availability.Calendar `json:"calendars"`
	}
	var question asked
	var want [][]string
	var label []string
	flush := func(t *testing.T) {
		t.Helper()
		if got, ok := ask(t, question); ok {
			for i := range want {
				if !slices.Equal(got.Choices[i], want[i]) {
					t.Fatalf("%s\nthe picker offers %q\nand the server sells %q", label[i], got.Choices[i], want[i])
				}
			}
		}
		question.Calendars, want, label = nil, nil, nil
	}

	atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		rooms := allRooms(t, ctx, tx)
		mustExec(t, ctx, tx, "DELETE FROM bookings")
		mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
		mustExec(t, ctx, tx, "DELETE FROM rate_calendar")

		// Where today is: the last arrival the limit allows falls on each night
		// of the world in turn, then the whole world is open, then today does.
		var places []night
		for d := first - 200; d <= first+night(nights); d++ {
			if limit := d.monthsOn(months); limit >= first-1 && limit <= first+night(nights) || d == first-60 || d >= first {
				places = append(places, d)
			}
		}
		stays, holds := 0, 0
		order := r.Perm(worlds)
		for p, today := range places {
			setClock(t, today.at(0).Add(time.Duration(r.IntN(86000))*time.Second))
			limit := today.monthsOn(months)
			for at := 0; at < worlds; at += len(rooms) {
				if !deep() && at/len(rooms)%2 != p%2 {
					continue
				}
				longest := []int{31, nights - 1, 2}[(at/len(rooms)+p)%3]
				guests := 1
				if at%4 == 0 {
					guests = 3 // more than some rooms sleep
				}
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				mustExec(t, ctx, sp, "UPDATE settings SET max_advance_months = $1, max_stay_nights = $2", months, longest)

				// night by night, what each room is
				is := make([][]int, len(rooms))
				var ids, days, prices, mins, takenRooms, takenDays []int64
				for i, room := range rooms {
					world := order[(at+i)%worlds]
					for n := range nights {
						k := world % kinds
						world /= kinds
						is[i] = append(is[i], k)
						if k == unpriced {
							continue
						}
						ids, days = append(ids, room.id), append(days, int64(first)+int64(n))
						prices, mins = append(prices, priceOf(room.id, first+night(n))), append(mins, int64(max(k-1, 1)))
						if k == occupied {
							takenRooms, takenDays = append(takenRooms, room.id), append(takenDays, int64(first)+int64(n))
						}
					}
				}
				mustExec(t, ctx, sp, `
					INSERT INTO rate_calendar (room_id, date, price_cents, min_stay)
					SELECT r, DATE '1970-01-01' + d::int, p, m FROM unnest($1::bigint[], $2::bigint[], $3::bigint[], $4::bigint[]) x(r, d, p, m)`,
					ids, days, prices, mins)
				mustExec(t, ctx, sp, `
					INSERT INTO room_occupancy (room_id, during, kind, reason)
					SELECT r, daterange(DATE '1970-01-01' + d::int, DATE '1970-01-01' + d::int + 1, '[)'), 'block', ''
					FROM unnest($1::bigint[], $2::bigint[]) x(r, d)`, takenRooms, takenDays)
				what := fmt.Sprintf("today %s, limit %s, longest stay %d, %d guests, from %s the nights are %v", today, limit, longest, guests, first, is)

				q := db.New(sp)
				var picks []string
				for a := -1; a <= nights; a++ {
					for b := a + 1; b <= nights+1; b++ {
						in, out := first+night(a), first+night(b)
						stays++

						// The rules, said plainly.
						sold := make([]bool, len(rooms))
						sells := func(i int, owner bool) bool {
							if a < 0 || b > nights || rooms[i].sleeps < guests || in < today {
								return false
							}
							for n := a; n < b; n++ {
								if is[i][n] < 2 {
									return false
								}
							}
							return owner || in <= limit && b-a <= longest && b-a >= is[i][a]-1
						}
						any := false
						for i := range rooms {
							sold[i] = sells(i, false)
							any = any || sold[i]
						}
						if any {
							picks = append(picks, in.String()+" "+out.String())
						}

						for _, owner := range []bool{false, true} {
							res, err := availability.Search(ctx, q, availability.Request{Checkin: in.civil(), Checkout: out.civil(), Guests: guests, Owner: owner})
							ordinary := errors.Is(err, availability.ErrCheckinInPast) || errors.Is(err, availability.ErrTooFarAhead) || errors.Is(err, availability.ErrStayTooLong)
							if err != nil && !ordinary {
								t.Fatalf("%s\nsearching %s to %s: %v", what, in, out, err)
							}
							for i, room := range rooms {
								found := slices.IndexFunc(res.Rooms, func(r availability.Room) bool { return r.ID == room.id })
								if (found >= 0) != sells(i, owner) {
									t.Fatalf("%s\n%s to %s in %s (owner %t): on sale is %t, and should be %t (%v)", what, in, out, room.slug, owner, found >= 0, !(found >= 0), err)
								}
								if found >= 0 && res.Rooms[found].Quote.RoomSubtotalCents != runOf(room.id, in, out) {
									t.Fatalf("%s\n%s to %s in %s is quoted at %d and costs %d", what, in, out, room.slug, res.Rooms[found].Quote.RoomSubtotalCents, runOf(room.id, in, out))
								}
							}
						}

						// One room in turn, by the guest's other ways in.
						i := stays % len(rooms)
						page, pageErr := availability.Lookup(ctx, q, rooms[i].slug, &availability.Request{Checkin: in.civil(), Checkout: out.civil(), Guests: guests})
						if (pageErr == nil && page.Available) != sold[i] {
							t.Fatalf("%s\n%s to %s: the page of %s says available is %t (%v), and it should be %t", what, in, out, rooms[i].slug, page.Available, pageErr, sold[i])
						}
						if deep() || stays%3 == 0 {
							holds++
							try, err := sp.Begin(ctx)
							if err != nil {
								t.Fatal(err)
							}
							made, err := booking.Create(ctx, try, hold(rooms[i].slug, in, out, guests))
							if (err == nil) != sold[i] {
								t.Fatalf("%s\nholding %s from %s to %s: %v, and it is on sale %t", what, rooms[i].slug, in, out, err, sold[i])
							}
							if err == nil && made.Quote.TotalCents != page.Quote.TotalCents {
								t.Fatalf("%s\n%s to %s: the page of %s says %d and the hold %d", what, in, out, rooms[i].slug, page.Quote.TotalCents, made.Quote.TotalCents)
							}
							if err := try.Rollback(ctx); err != nil {
								t.Fatal(err)
							}
						}
					}
				}

				cal, err := availability.Spans(ctx, q, availability.CalendarRequest{From: today.civil(), To: today.monthsOn(12).civil(), Guests: guests})
				if err != nil {
					t.Fatalf("%s\nthe calendar: %v", what, err)
				}
				slices.Sort(picks)
				question.Calendars, want, label = append(question.Calendars, cal), append(want, picks), append(label, what)
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if len(want) == 2000 {
					flush(t)
				}
			}
		}
		t.Logf("%d nights: %d worlds a place, %d places for today, %d stays searched, %d holds tried", nights, worlds, len(places), stays, holds)
	})
	flush(t)
}

// Seasons laid over one another in every way two can be on a few nights, and
// at random with more: each night of each room is priced by the right one.
func TestEveryNightTakesItsPriceFromTheRightSeason(t *testing.T) {
	pool := ownHouse(t)
	nights := setting(t, "INVARIANTS_NIGHTS", 3)
	first := dayOf(2028, 2, 28)
	type season struct {
		from, to  int // inclusive, as an owner writes them
		min, rank int
	}
	var all []season
	for from := range nights {
		for to := from; to < nights; to++ {
			for _, lowest := range []int{0, 3, 4} {
				for rank := range 2 {
					all = append(all, season{from, to, lowest, rank})
				}
			}
		}
	}
	r := rand.New(rand.NewPCG(seed(t), 3))

	var sets [][]season
	for i, a := range all {
		for j, b := range all {
			if deep() || (i*len(all)+j)%19 == 0 {
				sets = append(sets, []season{a, b})
			}
		}
	}
	for range pick(40, 20000) {
		sets = append(sets, []season{all[r.IntN(len(all))], all[r.IntN(len(all))], all[r.IntN(len(all))]})
	}

	some := func(t *testing.T, ctx context.Context, tx pgx.Tx, sets [][]season) {
		rooms := allRooms(t, ctx, tx)
		mustExec(t, ctx, tx, "DELETE FROM rate_calendar")
		mustExec(t, ctx, tx, "DELETE FROM rate_seasons")
		mustExec(t, ctx, tx, "DELETE FROM room_occupancy")
		mustExec(t, ctx, tx, "UPDATE settings SET default_min_stay = 2")
		for _, seasons := range sets {
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Room i is priced by season s when bit s of i is set, so seven
			// rooms see every mix of three seasons that prices anything.
			for s, x := range seasons {
				var lowest *int
				if x.min > 0 {
					lowest = &x.min
				}
				var id int64
				if err := sp.QueryRow(ctx, `INSERT INTO rate_seasons (name, starts_on, ends_on, min_stay, priority)
					VALUES ($1, $2, $3, $4, $5) RETURNING id`, fmt.Sprint(s), (first + night(x.from)).civil(), (first + night(x.to)).civil(), lowest, x.rank).Scan(&id); err != nil {
					t.Fatal(err)
				}
				mustExec(t, ctx, sp, `INSERT INTO rate_season_prices (season_id, room_id, price_cents)
					SELECT $1::bigint, id, 10000 * $2::int + id FROM rooms WHERE id = ANY($3)`, id, s+1, pricedBy(rooms, s))
			}
			if _, err := rates.Rebuild(ctx, db.New(sp), (first - 1).civil(), (first + night(nights)).civil()); err != nil {
				t.Fatal(err)
			}
			for i, room := range rooms {
				rows, err := db.New(sp).ListNightlyRates(ctx, db.ListNightlyRatesParams{RoomID: room.id, Checkin: pgDate(first - 1), Checkout: pgDate(first + night(nights) + 1)})
				if err != nil {
					t.Fatal(err)
				}
				var got, want []string
				for _, row := range rows {
					got = append(got, fmt.Sprintf("%s %d min %d", row.Date.Time.Format(time.DateOnly), row.PriceCents, row.MinStay))
				}
				for n := range nights {
					best := -1
					for s, x := range seasons {
						if (i+1)>>s&1 == 1 && x.from <= n && n <= x.to && (best < 0 || x.rank >= seasons[best].rank) {
							best = s
						}
					}
					if best >= 0 {
						lowest := seasons[best].min
						if lowest == 0 {
							lowest = 2
						}
						want = append(want, fmt.Sprintf("%s %d min %d", first+night(n), int64(10000*(best+1))+room.id, lowest))
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("seasons %+v (from, to, minimum, priority; oldest first), room %d:\n  the calendar says %q\n  and should say %q", seasons, i+1, got, want)
				}
			}
			if err := sp.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	for part := range slices.Chunk(sets, 400) {
		atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) { some(t, ctx, tx, part) })
		if len(sets) > 400 {
			tidy(t, pool)
		}
	}
	t.Logf("%d nights: %d sets of seasons", nights, len(sets))
}

func pricedBy(rooms []room, season int) []int64 {
	var ids []int64
	for i, r := range rooms {
		if (i+1)>>season&1 == 1 {
			ids = append(ids, r.id)
		}
	}
	return ids
}

// The same rules over HTTP, committed, at each edge: a guest's request reaches
// the rules above whichever address it is sent to.
func TestTheEdgesHoldOverHTTP(t *testing.T) {
	pool, ctx := ownHouse(t), context.Background()
	rooms := allRooms(t, ctx, pool)
	r := rooms[0]
	h := httpx.NewRouter(httpx.Deps{Pool: pool, Links: booking.NewLinks(strings.Repeat("k", 32))})

	today := parseNight(t, civil.Today().Format(time.DateOnly))
	start := today + 60
	t.Cleanup(func() { testdb.ResetBookings(t, pool) })

	var lowest, longest, months int
	if err := pool.QueryRow(ctx, "SELECT max_stay_nights, max_advance_months FROM settings").Scan(&longest, &months); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT max(min_stay) FROM rate_calendar WHERE room_id = $1 AND date BETWEEN $2 AND $3", r.id, start.civil(), (start + 60).civil()).Scan(&lowest); err != nil {
		t.Fatal(err)
	}

	calls := 0
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var in bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&in).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &in)
		req.Header.Set("Content-Type", "application/json")
		calls++
		req.RemoteAddr = fmt.Sprintf("10.9.%d.%d:1000", calls/250, calls%250+1) // a different guest each time
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s answered %d with %q", method, path, rec.Code, rec.Body.String())
		}
		return rec.Code, out
	}

	try := func(what string, in, out night, sold bool) {
		t.Helper()
		stay := fmt.Sprintf("checkin=%s&checkout=%s&guests=1", in, out)
		status, found := call("GET", "/api/availability?"+stay, nil)
		offered := false
		if status == http.StatusOK {
			for _, room := range found["rooms"].([]any) {
				offered = offered || room.(map[string]any)["slug"] == r.slug
			}
		}
		status, page := call("GET", "/api/rooms/"+r.slug+"?"+stay, nil)
		onPage := status == http.StatusOK && page["available"] == true
		status, _ = call("POST", "/api/bookings", map[string]any{
			"roomSlug": r.slug, "checkin": in.String(), "checkout": out.String(), "guests": 1,
			"guest": guest, "acceptedPolicies": true,
		})
		if status == http.StatusInternalServerError {
			t.Fatalf("%s: the hold broke", what)
		}
		if held := status == http.StatusCreated; offered != sold || onPage != sold || held != sold {
			t.Fatalf("%s, %s to %s: the search offers it %t, the room page %t, the hold is %t (%d); it should be %t", what, in, out, offered, onPage, held, status, sold)
		}
	}
	// What the policies page tells a guest is what the tests in this package
	// found the engine doing.
	if _, terms := call("GET", "/api/policies", nil); terms["balanceLeadDays"] != 7.0 || terms["freeCancellationLeadDays"] != 7.0 ||
		terms["shortNoticeDays"] != 8.0 || terms["maxStayNights"] != float64(longest) || terms["maxAdvanceMonths"] != float64(months) {
		t.Fatalf("the policies page is told %v", terms)
	}

	short := night(lowest)
	try("arriving yesterday", today-1, today+2, false)
	try("no nights", start, start, false)
	try("backwards", start+2, start, false)
	if short > 1 {
		try("under the minimum", start, start+short-1, false)
	}
	try("the minimum", start, start+short, true)
	try("the same nights again", start, start+short, false)
	try("over somebody's last night", start+short-1, start+2*short, false)
	try("arriving the day they leave", start+short, start+2*short, true)
	try("leaving the day they arrive", start-short, start, true)
	try("the longest stay", start+2*short, start+2*short+night(longest), true)
	try("a night longer", start+2*short+night(longest), start+2*short+night(2*longest)+1, false)
	try("the last day of the limit", today.monthsOn(months), today.monthsOn(months)+short, true)
	try("past the limit", today.monthsOn(months)+1, today.monthsOn(months)+1+short, false)
}
