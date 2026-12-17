// Package testdb connects tests to a real Postgres.
//
// The concurrency guarantees this project depends on are properties of Postgres
// itself — an exclusion constraint, a GiST index, MVCC — so there is nothing
// worth testing against a fake. Tests that cannot reach a database skip rather
// than fail, so `go test ./...` still works on a machine without Docker.
package testdb

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultURL = "postgres://bealhouse:bealhouse@localhost:5432/bealhouse?sslmode=disable"

// Connect returns a pool for the local development database, or skips the test
// when none is reachable. The pool is closed when the test finishes.
func Connect(t *testing.T) *pgxpool.Pool {
	t.Helper()

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		url = defaultURL
	}

	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Skipf("no test database (%v); run `docker compose up -d postgres`", err)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = appName
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Skipf("no test database (%v); run `docker compose up -d postgres`", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("no test database (%v); run `docker compose up -d postgres`", err)
	}
	t.Cleanup(pool.Close)

	others, err := otherApps(ctx, pool, appName)
	if err != nil {
		t.Fatalf("looking for other programs on the test database: %v", err)
	}
	if len(others) > 0 {
		t.Fatalf("the application is connected to the test database (%s): a server's "+
			"job runner sweeps holds, charges balances and claims queued jobs under the "+
			"tests, so results would be noise. Stop it, or give the tests a database of "+
			"their own with TEST_DATABASE_URL", strings.Join(others, ", "))
	}

	raiseAdvanceLimit(t, cfg.ConnConfig.Copy())
	return pool
}

// appName tags every connection the tests open, which is how otherApps tells
// them from a server's.
const appName = "bealhouse-test"

// otherApps lists the sessions on this database that are the application
// itself rather than a test: their last statement is one of sqlc's, which
// every query the server runs is and nothing a person types in psql is, and
// they are not tagged with the tests' prefix (pass 7, P7-TESTS-2).
//
// A development server or the browser suite's left on the same database is
// the case it is for. Its job runner works the same tables the suites commit
// rows to: it sweeps the payments chaos test's holds, takes the T-7 charge on
// committed stays, and claims jobs the jobs package queued for its own runners.
// What fails then is an assertion, nowhere near the cause.
//
// Best effort, by what pg_stat_activity shows. Every statement the server sends
// is sqlc's, its runner's first among them the moment it starts, so a server
// already running is seen; one started after a test has looked is not, until
// the next test looks.
func otherApps(ctx context.Context, pool *pgxpool.Pool, ours string) ([]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT coalesce(nullif(application_name, ''), 'no name') || ' (pid ' || pid || ')'
		FROM pg_stat_activity
		WHERE datname = current_database()
		  AND pid <> pg_backend_pid()
		  AND backend_type = 'client backend'
		  AND application_name NOT LIKE $1 || '%'
		  AND query LIKE '-- name: %'
		ORDER BY pid`, ours)
	if err != nil {
		return nil, err
	}
	others, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading sessions: %w", err)
	}
	return others, nil
}

// The booking-ahead limit the suites need, and the locks and marker that let
// them borrow it from the developer's database and give it back.
const (
	testAdvanceMonths = 24

	// advanceKey is held shared by every test that needs the raised limit, for
	// as long as it runs. The test that finds it free afterwards is the last
	// one out, and puts the limit back. Distinct from 4771 (the per-room
	// booking lock) and 4772 (Exclusive).
	advanceKey = 4773

	// advanceEditKey serialises reading, raising and restoring, so two tests
	// starting together agree on what the value was before either touched it.
	advanceEditKey = 4774

	// advanceMarker prefixes the settings table's comment while the limit is
	// raised, recording what it was. In the database rather than in this
	// process because `go test ./...` is several processes, and because a run
	// killed partway has to leave the next run something to restore from.
	advanceMarker = "testdb raised max_advance_months; it was "
)

// raiseAdvanceLimit lets the suites book their far-off windows and gives the
// developer's setting back when the last of them finishes (audit BOOK-11).
//
// The packages book out to today+660 (CLAUDE.md, Testing), past the six months
// a fresh settings row allows guests to book ahead, so the local database has
// to sell that far while they run. It used to stay at 24 for good afterwards,
// which made the booking-ahead limit look broken to anybody then clicking
// through the site on the same database.
//
// On its own connection rather than one of the pool's, so holding the shared
// lock for the whole test costs the test nothing it might be counting on.
func raiseAdvanceLimit(t *testing.T, cfg *pgx.ConnConfig) {
	t.Helper()

	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connecting to hold the booking-ahead limit: %v", err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock_shared($1)", advanceKey); err != nil {
		_ = conn.Close(ctx)
		t.Fatalf("taking the booking-ahead lock: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		defer conn.Close(ctx)
		_, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock_shared($1)", advanceKey)

		// Exclusive succeeds only once no other test holds it shared.
		var last bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", advanceKey).Scan(&last); err != nil || !last {
			return
		}
		defer func() { _, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", advanceKey) }()
		if err := editAdvanceLimit(ctx, conn, restore); err != nil {
			t.Errorf("restoring the booking-ahead limit: %v", err)
		}
	})

	if err := editAdvanceLimit(ctx, conn, raise); err != nil {
		t.Fatalf("raising the booking-ahead limit for tests: %v", err)
	}
}

// advanceState is the limit as it stands, and what the marker says it was
// before the suites raised it (zero when there is no marker).
type advanceState struct {
	months int
	was    int
}

// raise lifts the limit to what the suites need, recording what it was. A
// marker already there — a test alongside this one, or a run killed before it
// could restore — is kept, since it is the one that knows the real value.
func raise(ctx context.Context, tx pgx.Tx, now advanceState) error {
	if now.months >= testAdvanceMonths {
		return nil
	}
	if now.was == 0 {
		if _, err := tx.Exec(ctx,
			"COMMENT ON TABLE settings IS '"+advanceMarker+strconv.Itoa(now.months)+"'"); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, "UPDATE settings SET max_advance_months = $1", testAdvanceMonths)
	return err
}

// restore puts back the value the marker recorded, if there is one. Only over
// the value the suites set: a limit somebody has changed since is theirs.
func restore(ctx context.Context, tx pgx.Tx, now advanceState) error {
	if now.was == 0 {
		return nil
	}
	if now.months == testAdvanceMonths {
		if _, err := tx.Exec(ctx, "UPDATE settings SET max_advance_months = $1", now.was); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, "COMMENT ON TABLE settings IS NULL")
	return err
}

// editAdvanceLimit reads the limit and the marker and runs edit on them, in a
// transaction holding advanceEditKey.
func editAdvanceLimit(ctx context.Context, conn *pgx.Conn, edit func(context.Context, pgx.Tx, advanceState) error) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", advanceEditKey); err != nil {
		return err
	}
	now, err := readAdvance(ctx, tx)
	if err != nil {
		return err
	}
	if err := edit(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readAdvance reads the limit and the value the marker recorded.
func readAdvance(ctx context.Context, tx pgx.Tx) (advanceState, error) {
	var now advanceState
	var comment *string
	if err := tx.QueryRow(ctx,
		"SELECT max_advance_months, obj_description('settings'::regclass, 'pg_class') FROM settings",
	).Scan(&now.months, &comment); err != nil {
		return advanceState{}, err
	}
	if comment != nil {
		if was, ok := strings.CutPrefix(*comment, advanceMarker); ok {
			if n, err := strconv.Atoi(was); err == nil && n > 0 {
				now.was = n
			}
		}
	}
	return now, nil
}

// Tx starts a transaction that is always rolled back when the test ends.
//
// Tests that need to rewrite reference data — replacing every rate season, say —
// use this so they can do so freely without leaving the developer's database in
// a state that later confuses the running application.
func Tx(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()

	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("beginning test transaction: %v", err)
	}
	t.Cleanup(func() {
		// Rollback on an already-finished transaction is a no-op error we do
		// not care about.
		_ = tx.Rollback(context.Background())
	})
	return tx
}

// exclusiveKey namespaces the lock Exclusive takes. Distinct from the 4771 the
// per-room booking lock uses, so the two can never be confused for each other.
const exclusiveKey = 4772

// Exclusive makes destructive test packages take turns.
//
// `go test ./...` runs packages in parallel, and they share one development
// database. Two packages that both empty room_occupancy will otherwise delete
// each other's rows mid-test, which turns a concurrency assertion — the whole
// reason this suite exists — into a coin flip. Tests that write committed rows
// take this first; tests that run inside a rolled-back transaction do not need
// it, because nobody else can see their rows anyway.
//
// A session advisory lock on a dedicated connection, held until the test ends.
func Exclusive(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquiring a connection for the exclusive lock: %v", err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", exclusiveKey); err != nil {
		conn.Release()
		t.Fatalf("taking the exclusive lock: %v", err)
	}

	t.Cleanup(func() {
		// Releasing the connection would drop the lock anyway once the pool
		// recycles it, but that is a timing detail to rely on rather than a
		// guarantee, and the next package is waiting.
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", exclusiveKey)
		conn.Release()
	})
}

// ResetOccupancy empties room_occupancy so a test starts from a known state.
// Rooms and settings are left alone: they are seeded reference data, not
// fixtures.
func ResetOccupancy(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	if _, err := pool.Exec(context.Background(), "DELETE FROM room_occupancy"); err != nil {
		t.Fatalf("resetting occupancy: %v", err)
	}
}

// ResetJobs empties the job queue. The runner's periodic rows are re-created on
// the next start, so this leaves nothing that needed keeping.
func ResetJobs(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	if _, err := pool.Exec(context.Background(), "DELETE FROM jobs"); err != nil {
		t.Fatalf("resetting jobs: %v", err)
	}
}

// ResetBookings removes every booking and the guests left with nothing to their
// name, so a test that commits real bookings does not accumulate them in the
// developer's database.
//
// Deleting a booking cascades to its rooms and to the occupancy holding them,
// which is the direction that keeps this to one statement.
func ResetBookings(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DELETE FROM bookings"); err != nil {
		t.Fatalf("resetting bookings: %v", err)
	}
	if _, err := pool.Exec(ctx,
		"DELETE FROM guests g WHERE NOT EXISTS (SELECT 1 FROM bookings b WHERE b.guest_id = g.id)",
	); err != nil {
		t.Fatalf("resetting guests: %v", err)
	}
}
