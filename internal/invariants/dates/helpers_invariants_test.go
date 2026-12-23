// Package dates_test states what must always be true of which nights a room is
// held for, what they sell at and when the money for them moves, and tests it
// exhaustively over small worlds and over whole calendars.
//
// Everything goes in through the real entry points and comes back out of a real
// Postgres, and is compared with a second, much plainer account of the same
// rules written here: nights are integers, a room is a set of them, and the
// inn's clock is worked out from the text of the daylight saving rule. Nothing
// here calls the code under test to find out what the right answer is, which is
// the point; do not tidy the reference away into a call to it.
//
// By default the package takes a few seconds. INVARIANTS_DEEP=1 widens every
// world (an hour or more), INVARIANTS_SEED picks the random ones, and a failure
// prints the steps that led to it.
package dates_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"bealhouse/internal/booking"
	"bealhouse/internal/console"
	"bealhouse/internal/db/migrations"
	"bealhouse/internal/gateway"
	"bealhouse/internal/payments"
	"bealhouse/internal/testdb"
)

func deep() bool { return os.Getenv("INVARIANTS_DEEP") != "" }

// pick is how large to make a world: the everyday size or the deep one.
func pick(everyday, deeper int) int {
	if deep() {
		return deeper
	}
	return everyday
}

// setting reads a whole number from the environment, for running one world at
// another size or from another seed.
func setting(t *testing.T, name string, otherwise int) int {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		return otherwise
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("%s is not a whole number: %v", name, err)
	}
	return n
}

func seed(t *testing.T) uint64 { return uint64(setting(t, "INVARIANTS_SEED", 20261222)) }

// --- The reference calendar -------------------------------------------------

// night is a day as a number: days since 1 January 1970. Adding a week is +7
// and a stay's length is a subtraction, with no clock or zone anywhere near.
type night int

// dayOf turns a calendar date into a night by counting (the usual
// days-from-civil arithmetic: years of 365 days, a leap day every four years
// but not every hundred except every four hundred).
func dayOf(y, m, d int) night {
	if m <= 2 {
		y--
		m += 12
	}
	return night(365*y + y/4 - y/100 + y/400 + (153*(m-3)+2)/5 + d - 719469)
}

// ymd is dayOf backwards.
func (n night) ymd() (y, m, d int) {
	z := int(n) + 719468
	era := z / 146097
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d = doy - (153*mp+2)/5 + 1
	m = mp + 3
	y = yoe + era*400
	if m > 12 {
		m -= 12
		y++
	}
	return y, m, d
}

func (n night) String() string {
	y, m, d := n.ymd()
	return fmt.Sprintf("%04d-%02d-%02d", y, m, d)
}

// civil is the form the entry points take a date in.
func (n night) civil() time.Time { return time.Unix(int64(n)*86400, 0).UTC() }

// monthsOn is the same day some months later, or that month's last day.
func (n night) monthsOn(months int) night {
	y, m, d := n.ymd()
	m += months
	for m > 12 {
		m -= 12
		y++
	}
	long := []int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}[m-1]
	if m == 2 && (y%4 == 0 && y%100 != 0 || y%400 == 0) {
		long = 29
	}
	return dayOf(y, m, min(d, long))
}

// sunday is the nth Sunday of a month. 1 January 1970 was a Thursday.
func sunday(y, m, nth int) night {
	first := dayOf(y, m, 1)
	weekday := (int(first) + 4) % 7 // 0 is Sunday
	return first + night((7-weekday)%7+7*(nth-1))
}

// at is the instant of a wall-clock hour at the inn. Daylight time runs from
// 2am on the second Sunday of March to 2am on the first Sunday of November,
// and is four hours behind UTC instead of five. Not for hour 1 or 2, which one
// of those Sundays has twice and the other has not at all.
func (n night) at(hour int) time.Time {
	y, _, _ := n.ymd()
	starts, ends := sunday(y, 3, 2), sunday(y, 11, 1)
	behind := 5
	if (n > starts || n == starts && hour > 2) && (n < ends || n == ends && hour < 2) {
		behind = 4
	}
	return time.Unix(int64(n)*86400+int64(hour+behind)*3600, 0).UTC()
}

func parseNight(t *testing.T, s string) night {
	t.Helper()
	var y, m, d int
	if _, err := fmt.Sscanf(s, "%d-%d-%d", &y, &m, &d); err != nil {
		t.Fatalf("%q is not a date: %v", s, err)
	}
	return dayOf(y, m, d)
}

// --- A clock that can be set ------------------------------------------------

// atTheInn runs a test in a world whose clock starts in the year 2000 and moves
// only when it is told to (testing/synctest), on a real database connection
// inside a transaction that is always rolled back. It is how a test can stand
// one nanosecond before midnight in 2029 and book a room.
//
// The database's own clock stays real. The application asks it only about
// holds running out and jobs coming due, never what day it is.
func atTheInn(t *testing.T, pool *pgxpool.Pool, fn func(t *testing.T, ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	cfg := pool.Config().ConnConfig.Copy()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connecting: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("beginning: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		fn(t, ctx, tx)
	})
}

// tidy clears up after transactions that were rolled back. Autovacuum would, and
// not as fast as the deep runs make the mess.
func tidy(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "VACUUM ANALYZE"); err != nil {
		t.Fatalf("vacuuming: %v", err)
	}
}

// overTheYears walks the five years a stretch at a time, each in a world and a
// transaction of its own, so that Postgres can tidy between them. Stretches
// overlap by more than the nine days a test may book ahead, so nothing falls
// between two. Not running deep, it is one stretch, and most days are skipped.
func overTheYears(t *testing.T, pool *pgxpool.Pool, fn func(t *testing.T, ctx context.Context, tx pgx.Tx, from, to night)) {
	t.Helper()
	if !deep() {
		atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) { fn(t, ctx, tx, firstDay, lastDay) })
		return
	}
	for from := firstDay; from <= lastDay; from += 60 {
		atTheInn(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			fn(t, ctx, tx, from, min(from+60+10, lastDay))
		})
		tidy(t, pool)
	}
}

// setClock moves the world's clock forward to an instant.
func setClock(t *testing.T, to time.Time) {
	t.Helper()
	if d := time.Until(to); d > 0 {
		time.Sleep(d)
	} else if d < 0 {
		t.Fatalf("the clock only goes forward: it is %s, asked for %s", time.Now().UTC(), to)
	}
}

// --- A house of its own -----------------------------------------------------

// house is a database made for this package, with the inn's rooms and rates in
// it and nobody else. These tests empty whole tables, move every price and
// commit holds that have run out, any of which would reach into another
// package's tests on a shared one.
var house struct {
	sync.Once
	pool *pgxpool.Pool
	drop func()
}

func ownHouse(t *testing.T) *pgxpool.Pool {
	t.Helper()
	house.Do(func() {
		ctx := context.Background()
		cfg := testdb.Connect(t).Config() // skips when there is no Postgres
		admin, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
		if err != nil {
			t.Fatalf("connecting: %v", err)
		}
		// One name, held by a lock, so a run that was killed leaves one
		// database behind at most and the next run clears it away.
		name := cfg.ConnConfig.Database + "_invariants_dates"
		if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", name); err != nil {
			t.Fatalf("waiting for %s: %v", name, err)
		}
		quoted := pgx.Identifier{name}.Sanitize()
		for _, sql := range []string{"DROP DATABASE IF EXISTS " + quoted + " WITH (FORCE)", "CREATE DATABASE " + quoted} {
			if _, err := admin.Exec(ctx, sql); err != nil {
				t.Fatalf("making a database for these tests: %v", err)
			}
		}
		house.drop = func() {
			if house.pool != nil {
				house.pool.Close()
			}
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)")
			_ = admin.Close(ctx)
		}

		cfg.ConnConfig.Database = name
		cfg.MaxConns = 24
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connecting to %s: %v", name, err)
		}
		conn := stdlib.OpenDBFromPool(pool)
		defer func() { _ = conn.Close() }()
		goose.SetLogger(goose.NopLogger())
		goose.SetBaseFS(migrations.FS)
		if err := goose.SetDialect("postgres"); err != nil {
			t.Fatal(err)
		}
		if err := goose.Up(conn, "."); err != nil {
			t.Fatalf("migrating %s: %v", name, err)
		}
		for _, file := range []string{"rooms.sql", "rates.sql"} {
			sql, err := os.ReadFile("../../db/seed/" + file)
			if err != nil {
				t.Fatal(err)
			}
			if err := pool.AcquireFunc(ctx, func(c *pgxpool.Conn) error {
				_, err := c.Conn().PgConn().Exec(ctx, string(sql)).ReadAll()
				return err
			}); err != nil {
				t.Fatalf("seeding %s: %v", file, err)
			}
		}
		house.pool = pool
	})
	if house.pool == nil {
		t.Skip("no database to test against")
	}
	return house.pool
}

func TestMain(m *testing.M) {
	code := m.Run()
	if house.drop != nil {
		house.drop()
	}
	os.Exit(code)
}

// --- Small things every world needs -----------------------------------------

var guest = booking.Guest{Name: "Invariant", Email: "invariant@example.test", Phone: "603-555-0100"}

func manual(slug string, from, to night, guests int) console.ManualBooking {
	return console.ManualBooking{
		RoomSlug: slug, Checkin: from.String(), Checkout: to.String(), Guests: guests,
		Name: guest.Name, Email: guest.Email, Phone: guest.Phone,
	}
}

func hold(slug string, from, to night, guests int) booking.Request {
	return booking.Request{
		RoomSlug: slug, Checkin: from.civil(), Checkout: to.civil(), Guests: guests,
		Guest: guest, AcceptedPolicies: true,
	}
}

func ownersConsole(store console.Store) *console.Ops {
	return console.New(store, nil, console.Letterhead{
		SiteURL:   "https://example.test",
		ManageURL: func(code string, _ time.Time) string { return "https://example.test/" + code },
	}, console.Processor{Gateway: cards{}})
}

// cards is a processor that opens every payment and never declines.
type cards struct{ gateway.Disabled }

func (cards) CreateIntent(_ context.Context, in payments.IntentRequest) (payments.Intent, error) {
	return payments.Intent{ID: "pi_opened_" + in.BookingCode, ClientSecret: "secret"}, nil
}

type room struct {
	id     int64
	slug   string
	sleeps int
}

// querier is what a pool and a transaction both offer.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func allRooms(t *testing.T, ctx context.Context, q querier) []room {
	t.Helper()
	rows, err := q.Query(ctx, "SELECT id, slug, max_occupancy FROM rooms ORDER BY id")
	if err != nil {
		t.Fatalf("listing rooms: %v", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (room, error) {
		var x room
		return x, r.Scan(&x.id, &x.slug, &x.sleeps)
	})
	if err != nil {
		t.Fatalf("listing rooms: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no rooms: seed the database")
	}
	return out
}

func mustExec(t *testing.T, ctx context.Context, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%v\nrunning %s", err, sql)
	}
}

// priceOf is what a room costs on a night in worlds that set their own prices:
// different on every night and in every room, and such that two different runs
// of nights practically never add up to the same amount.
func priceOf(roomID int64, n night) int64 {
	return 10_000 + 137*roomID + (int64(n)*7919)%9973
}

// priceEveryNight replaces the rate calendar over a run of nights, for every
// room, with priceOf and one minimum stay.
func priceEveryNight(t *testing.T, ctx context.Context, tx pgx.Tx, from, to night, minStay int) {
	t.Helper()
	mustExec(t, ctx, tx, "DELETE FROM rate_calendar")
	mustExec(t, ctx, tx, `
		INSERT INTO rate_calendar (room_id, date, price_cents, min_stay)
		SELECT r.id, DATE '1970-01-01' + n, 10000 + 137 * r.id + (n::bigint * 7919) % 9973, $3
		FROM rooms r, generate_series($1::int, $2::int) n`, int(from), int(to)-1, minStay)
}

func pgDate(n night) pgtype.Date { return pgtype.Date{Time: n.civil(), Valid: true} }
