package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"bealhouse/internal/db/migrations"
)

// restoreBox is a scratch database, a media directory and a backup directory,
// with deploy/backup.sh and deploy/restore.sh run against them for real.
type restoreBox struct {
	t    *testing.T
	conn *sql.DB
	env  []string
	sets string
}

// newRestoreBox builds one, migrated to version, or skips where the scripts
// cannot run: no Postgres, no client tools, or a pg_dump older than the server
// (it refuses, and CI's runner is a release behind its database).
func newRestoreBox(t *testing.T, version int64) *restoreBox {
	t.Helper()

	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL is unset")
	}
	for _, tool := range []string{"bash", "psql", "pg_dump", "pg_restore", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}

	admin, err := openForMigrations(base)
	if err != nil {
		t.Fatalf("opening the test database: %v", err)
	}
	t.Cleanup(func() { admin.Close() })
	if err := admin.Ping(); err != nil {
		t.Skipf("no Postgres reachable: %v", err)
	}
	if err := exec.Command("pg_dump", "--schema-only", "--file=/dev/null", base).Run(); err != nil {
		t.Skipf("pg_dump cannot read this server: %v", err)
	}

	name := fmt.Sprintf("bealhouse_restore_%d", os.Getpid())
	drop := func() { admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") }
	drop()
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Skipf("cannot create a scratch database: %v", err)
	}
	t.Cleanup(drop)

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL: %v", err)
	}
	u.Path = "/" + name

	conn, err := openForMigrations(u.String())
	if err != nil {
		t.Fatalf("opening the scratch database: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	// systemctl is the one command restore.sh runs that must not be real here.
	dir := t.TempDir()
	stub := filepath.Join(dir, "bin")
	if err := os.MkdirAll(stub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stub, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	media, sets := filepath.Join(dir, "media"), filepath.Join(dir, "sets")
	for _, d := range []string{media, sets} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	box := &restoreBox{t: t, conn: conn, sets: sets, env: append(os.Environ(),
		"PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DATABASE_URL="+u.String(), "MEDIA_DIR="+media, "BACKUP_DIR="+sets, "BACKUP_REMOTE=")}
	box.migrate(version)
	return box
}

// migrate brings the scratch database up to version; 0 is the newest.
func (b *restoreBox) migrate(version int64) {
	b.t.Helper()
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		b.t.Fatal(err)
	}
	err := error(nil)
	if version == 0 {
		err = goose.Up(b.conn, ".")
	} else {
		err = goose.UpTo(b.conn, ".", version)
	}
	if err != nil {
		b.t.Fatalf("migrating to %d: %v", version, err)
	}
}

func (b *restoreBox) run(script string, args ...string) (string, error) {
	b.t.Helper()
	cmd := exec.CommandContext(context.Background(), "bash",
		append([]string{filepath.Join("..", "..", "deploy", script)}, args...)...)
	cmd.Env = b.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// backup takes a set and answers its directory.
func (b *restoreBox) backup() string {
	b.t.Helper()
	if out, err := b.run("backup.sh"); err != nil {
		b.t.Fatalf("backup.sh: %v\n%s", err, out)
	}
	found, err := filepath.Glob(filepath.Join(b.sets, "*"))
	if err != nil || len(found) != 1 {
		b.t.Fatalf("sets after one backup = %v, %v", found, err)
	}
	return found[0]
}

func (b *restoreBox) exec(q string) {
	b.t.Helper()
	if _, err := b.conn.Exec(q); err != nil {
		b.t.Fatalf("%s: %v", q, err)
	}
}

func (b *restoreBox) text(q string) string {
	b.t.Helper()
	var s sql.NullString
	if err := b.conn.QueryRow(q).Scan(&s); err != nil {
		b.t.Fatalf("%s: %v", q, err)
	}
	return s.String
}

// Restoring a set taken before a deploy's migrations leaves nothing of those
// migrations behind, so the next deploy can run them again.
//
// pg_restore --clean drops only what the set names. The function of migration
// 00032 is newer than such a set: it stayed, the restored history said 00032
// had never run, and every later deploy stopped at "already exists".
func TestARestoreLeavesNothingNewerThanTheSet(t *testing.T) {
	b := newRestoreBox(t, 31)
	b.exec(`INSERT INTO email_templates (name, subject, body) VALUES ('checkout_reminder', 'before', 'before')`)
	set := b.backup()

	// The deploy, and one of everything a later migration could add.
	b.migrate(0)
	b.exec(`CREATE TYPE later_mood AS ENUM ('fine')`)
	b.exec(`CREATE TABLE later_table (id bigserial PRIMARY KEY, mood later_mood, "Odd Name" text)`)
	b.exec(`CREATE VIEW later_view AS SELECT id FROM later_table`)
	b.exec(`CREATE MATERIALIZED VIEW later_matview AS SELECT id FROM later_table`)
	b.exec(`CREATE SEQUENCE later_seq`)
	b.exec(`CREATE FUNCTION later_fn(a int, b text DEFAULT 'x') RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	b.exec(`UPDATE email_templates SET subject = 'after'`)

	if out, err := b.run("restore.sh", "restore", set, "--yes"); err != nil {
		t.Fatalf("restore.sh: %v\n%s", err, out)
	}

	if got := b.text(`SELECT max(version_id)::text FROM goose_db_version`); got != "31" {
		t.Errorf("schema version after the restore = %s, want 31", got)
	}
	if got := b.text(`SELECT subject FROM email_templates`); got != "before" {
		t.Errorf("the restored row reads %q, want the set's", got)
	}
	left := b.text(`
		SELECT string_agg(name, ', ' ORDER BY name) FROM (
		  SELECT relname::text AS name FROM pg_class WHERE relnamespace = 'public'::regnamespace
		  UNION ALL SELECT proname::text FROM pg_proc WHERE pronamespace = 'public'::regnamespace
		  UNION ALL SELECT typname::text FROM pg_type WHERE typnamespace = 'public'::regnamespace
		) o WHERE name LIKE '%later%' OR name = 'booking_status_transition'`)
	if left != "" {
		t.Errorf("left behind by the restore: %s", left)
	}
	if got := b.text(`SELECT count(*)::text FROM pg_extension WHERE extname = 'btree_gist'`); got != "1" {
		t.Error("the restore took btree_gist with it")
	}

	// The deploy after it.
	b.migrate(0)
	if got := b.text(`SELECT count(*)::text FROM pg_trigger WHERE tgname = 'booking_status_transition'`); got != "1" {
		t.Errorf("booking_status_transition triggers after migrating again = %s, want 1", got)
	}
}

// A set that cannot be read to the end changes nothing.
func TestARestoreOfADamagedSetChangesNothing(t *testing.T) {
	b := newRestoreBox(t, 0)
	b.exec(`INSERT INTO email_templates (name, subject, body) VALUES ('checkout_reminder', 'before', 'before')`)
	set := b.backup()
	b.exec(`UPDATE email_templates SET subject = 'after'`)

	dump := filepath.Join(set, "db.dump")
	info, err := os.Stat(dump)
	if err != nil {
		t.Fatal(err)
	}
	// Past the table of contents, so the damage shows only once rows are being
	// loaded and the live tables have already been dropped in the transaction.
	if err := os.Truncate(dump, info.Size()*3/4); err != nil {
		t.Fatal(err)
	}

	out, err := b.run("restore.sh", "restore", set, "--yes")
	if err == nil {
		t.Fatalf("restoring a cut-short set succeeded:\n%s", out)
	}
	if !strings.Contains(out, "RESTORE FAILED") || !strings.Contains(out, "database is as it was") {
		t.Errorf("the failure does not say the database is untouched:\n%s", out)
	}
	if got := b.text(`SELECT subject FROM email_templates`); got != "after" {
		t.Errorf("the live row reads %q after a failed restore, want it untouched", got)
	}
}

// The check that every photograph has its file reads all three tables that
// name one. The pages' own photographs were missing from it, so a restore
// that lost the home page's pictures passed.
func TestTheRestoreCheckCoversEveryKindOfPhotograph(t *testing.T) {
	b := newRestoreBox(t, 0)
	if out, err := b.run("restore.sh", "verify"); err != nil {
		t.Fatalf("verify with no photographs: %v\n%s", err, out)
	}

	b.exec(`INSERT INTO rooms (slug, name, max_occupancy) VALUES ('blue-room', 'Blue Room', 2)`)
	b.exec(`INSERT INTO events (title) VALUES ('Supper')`)
	for table, insert := range map[string]string{
		"room_photos":  `INSERT INTO room_photos (room_id, path, alt_text) SELECT id, '/media/r.jpg', 'x' FROM rooms`,
		"event_photos": `INSERT INTO event_photos (event_id, path, alt_text) SELECT id, '/media/e.jpg', 'x' FROM events`,
		"page_photos":  `INSERT INTO page_photos (slug, path, alt_text) VALUES ('home', '/media/p.jpg', 'x')`,
	} {
		b.exec(insert)
		if out, err := b.run("restore.sh", "verify"); err == nil || !strings.Contains(out, "MISSING /media/") {
			t.Errorf("a %s row with no file passed the check: %v\n%s", table, err, out)
		}
		b.exec("DELETE FROM " + table)
	}
}
