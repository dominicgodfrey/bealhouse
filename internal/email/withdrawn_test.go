package email

import (
	"strings"
	"testing"

	"bealhouse/internal/db/migrations"
)

// upSection returns a goose migration's Up statements, without its Down.
func upSection(t *testing.T, file string) string {
	t.Helper()

	raw, err := migrations.FS.ReadFile(file)
	if err != nil {
		t.Fatalf("reading %s: %v", file, err)
	}
	up, _, found := strings.Cut(string(raw), "-- +goose Down")
	if !found {
		t.Fatalf("%s has no Down section", file)
	}
	return up
}

// A balance_warning still sitting in the queue when the day-before email was
// withdrawn must not go out, and nothing else in the queue may be touched on the
// way (EMAIL-3).
func TestQueuedBalanceWarningsAreDropped(t *testing.T) {
	ctx, q, tx := setupQueue(t)

	for _, env := range []Envelope{
		{To: "ada@example.com", Template: "balance_warning"},
		{To: "ada@example.com", Template: BookingConfirmation},
	} {
		if err := Queue(ctx, q, env); err != nil {
			t.Fatalf("queueing %s: %v", env.Template, err)
		}
	}

	if _, err := tx.Exec(ctx, upSection(t, "00027_drop_queued_balance_warnings.sql")); err != nil {
		t.Fatalf("running the migration: %v", err)
	}

	var left []string
	rows, err := tx.Query(ctx, "SELECT payload->>'template' FROM jobs WHERE kind = $1", JobKind)
	if err != nil {
		t.Fatalf("reading the queue: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scanning: %v", err)
		}
		left = append(left, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the queue: %v", err)
	}

	if len(left) != 1 || left[0] != BookingConfirmation {
		t.Errorf("queue after the migration holds %v, want only the confirmation", left)
	}
}
