package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib" // database/sql, for goose only
	"github.com/pressly/goose/v3"

	"bealhouse/internal/config"
	"bealhouse/internal/db/migrations"
)

// migrate runs the embedded migrations against DATABASE_URL.
//
// The same files `go tool goose` reads locally, so there is one history and not
// two. What this adds is that they travel *inside* the binary: a deploy copies
// one file to the server and that file knows how to bring the database up to
// the shape it expects. Nothing else has to be installed there, and the code
// and the schema cannot come from different commits.
//
// It is a separate command rather than something `run` does at startup. A
// migration is a change to shared state that can fail halfway, take a lock, or
// need somebody watching it — and a server that migrates on boot does all of
// that during a restart, with the site down and the output going wherever the
// logs go. Worse, two instances starting together would both try.
func migrate(args []string) error {
	action := "up"
	if len(args) > 0 {
		action = args[0]
	}

	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		return errors.New("migrate: DATABASE_URL is not set")
	}

	// database/sql purely because that is goose's interface. Everything else in
	// this binary talks to Postgres through pgx directly; the stdlib adapter is
	// the same driver underneath.
	conn, err := openForMigrations(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("migrate: opening the database: %w", err)
	}
	defer conn.Close()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	switch action {
	case "up":
		err = goose.Up(conn, ".")
	case "status":
		err = goose.Status(conn, ".")
	case "version":
		err = goose.Version(conn, ".")
	case "down":
		// One step, and never in a deploy script. Rolling back a migration on a
		// database with real bookings in it is a decision somebody makes at a
		// prompt, having read what the down step actually drops.
		err = goose.Down(conn, ".")
	default:
		return fmt.Errorf("migrate: unknown action %q; want up, down, status or version", action)
	}
	if err != nil {
		return fmt.Errorf("migrate %s: %w", action, err)
	}
	return nil
}

// migrationLockTimeout is the longest a migration waits for a lock another
// session holds before it gives up (P7-OPS-4).
//
// The wait is what costs: an ALTER TABLE queued for its exclusive lock makes
// every later query on that table queue behind it, so a migration deployed
// while the nightly pg_dump held its share lock used to stall the search and
// every booking for as long as the dump ran. Giving up fails the deploy with
// the old binary still serving, and goose runs each migration in its own
// transaction, so nothing is left half applied; run it again in a quiet
// minute. Five seconds is far longer than any lock this application's own
// queries hold.
const migrationLockTimeout = 5 * time.Second

// openForMigrations opens DATABASE_URL for goose with lock_timeout set on
// every connection, unless the URL already sets one.
func openForMigrations(url string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if _, set := cfg.RuntimeParams["lock_timeout"]; !set {
		cfg.RuntimeParams["lock_timeout"] = fmt.Sprintf("%dms", migrationLockTimeout.Milliseconds())
	}
	return stdlib.OpenDB(*cfg), nil
}
