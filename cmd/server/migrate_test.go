package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"bealhouse/internal/testdb"
)

// A migration that needs a lock somebody else holds gives up quickly rather
// than waiting behind them (P7-OPS-4, the audit's OPS-12).
//
// Waiting is the expensive half: an ALTER TABLE queued for an exclusive lock
// makes every later query on that table — the search, a booking — queue behind
// it, so a deploy that lands during the nightly pg_dump stalled the site for as
// long as the dump took. Failing instead leaves the old binary serving and the
// migration to run again; goose runs each one in a transaction, so nothing is
// left half applied.
func TestAMigrationGivesUpOnALockItCannotHave(t *testing.T) {
	pool := testdb.Connect(t)
	ctx := context.Background()

	table := fmt.Sprintf("p7ops_lock_probe_%d", os.Getpid())
	if _, err := pool.Exec(ctx, "CREATE TABLE "+table+" (id int)"); err != nil {
		t.Fatalf("creating the probe table: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table) })

	// What pg_dump holds on every table for as long as it runs.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "LOCK TABLE "+table+" IN ACCESS SHARE MODE"); err != nil {
		t.Fatalf("taking the lock: %v", err)
	}

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is unset")
	}
	conn, err := openForMigrations(url)
	if err != nil {
		t.Fatalf("opening: %v", err)
	}
	defer conn.Close()

	// The bound on the test, not the property: without a lock_timeout this
	// statement waits for the holder for ever.
	alterCtx, cancel := context.WithTimeout(ctx, 3*migrationLockTimeout)
	defer cancel()
	start := time.Now()
	_, err = conn.ExecContext(alterCtx, "ALTER TABLE "+table+" ADD COLUMN later text")

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("after %v: err = %v; want lock_not_available (55P03) from the lock timeout",
			time.Since(start).Round(time.Millisecond), err)
	}
}
