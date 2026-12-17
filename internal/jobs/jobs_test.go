package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	db "bealhouse/internal/db/gen"
	"bealhouse/internal/testdb"
)

// Most tests run inside a rolled-back transaction, so queued jobs vanish with
// the test and never reach a running server's runner.
//
// The queue is emptied inside that transaction first, the way the rates tests
// replace the season table. Without it these tests are only correct on a
// machine where nobody has started the server: `hold.sweep` is a committed row
// that lives in this table forever, and a runner under test would claim it,
// find no handler registered for it, and quietly ruin an assertion about what
// the queue contains. The delete is rolled back, so the real row survives.
//
// **And it takes Exclusive first**, as CLAUDE.md says both queue-running
// packages do. Emptying the queue only clears what was committed before the
// delete: under READ COMMITTED a job another package commits a moment later —
// payments queueing a refund, httpx a confirmation — is visible to the next
// statement here, so the runner claimed it, the handler saw somebody else's
// payload, and the count came out three instead of none, in most parallel
// runs of payments, jobs and httpx together.
func setup(t *testing.T) (context.Context, *db.Queries, pgx.Tx) {
	t.Helper()

	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	tx := testdb.Tx(t, pool)

	ctx := context.Background()
	if _, err := tx.Exec(ctx, "DELETE FROM jobs"); err != nil {
		t.Fatalf("clearing the queue: %v", err)
	}
	return ctx, db.New(tx), tx
}

func TestEnqueueDeduplicatesOnUniqueKey(t *testing.T) {
	ctx, q, _ := setup(t)

	added, err := Enqueue(ctx, q, Job{Kind: "test.thing", UniqueKey: "test.thing:1"})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if !added {
		t.Fatal("the first enqueue did not add a job")
	}

	// The scans that feed this table run every tick and keep finding the same
	// work, so this is the ordinary case and not an error.
	added, err = Enqueue(ctx, q, Job{Kind: "test.thing", UniqueKey: "test.thing:1"})
	if err != nil {
		t.Fatalf("second enqueue: %v", err)
	}
	if added {
		t.Error("the same unique key was queued twice")
	}

	// No key means no deduplication: two genuinely separate pieces of work.
	for range 2 {
		if _, err := Enqueue(ctx, q, Job{Kind: "test.thing"}); err != nil {
			t.Fatalf("keyless enqueue: %v", err)
		}
	}

	if n, err := q.CountJobs(ctx); err != nil || n != 3 {
		t.Errorf("queue holds %d jobs (err %v), want 3", n, err)
	}
}

func TestOneShotJobRunsThenDisappears(t *testing.T) {
	ctx, q, _ := setup(t)

	// Decoded rather than compared as bytes: the column is jsonb, so Postgres
	// hands back its own normalised rendering rather than what was sent.
	var got struct {
		Code string `json:"code"`
	}
	r := New(q)
	r.Handle("test.thing", func(_ context.Context, payload []byte) error {
		return json.Unmarshal(payload, &got)
	})

	if _, err := Enqueue(ctx, q, Job{Kind: "test.thing", Payload: map[string]string{"code": "BH-ABC123"}}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	ran, err := r.Once(ctx)
	if err != nil {
		t.Fatalf("running: %v", err)
	}
	if !ran {
		t.Fatal("the runner found nothing to do")
	}
	if got.Code != "BH-ABC123" {
		t.Errorf("handler saw code %q, want BH-ABC123", got.Code)
	}

	if n, err := q.CountJobs(ctx); err != nil || n != 0 {
		t.Errorf("%d jobs left (err %v); a finished one-shot job should be gone", n, err)
	}

	// And nothing is left to pick up.
	if ran, err := r.Once(ctx); err != nil || ran {
		t.Errorf("ran=%v err=%v, want nothing left", ran, err)
	}
}

// Periodic work keeps its row. The schedule is the table, so it has to survive
// both the job succeeding and the server restarting.
func TestPeriodicJobIsRescheduledRatherThanDeleted(t *testing.T) {
	ctx, q, _ := setup(t)

	var runs atomic.Int64
	r := New(q)
	r.Every("test.tick", time.Minute, func(context.Context, []byte) error {
		runs.Add(1)
		return nil
	})

	if err := r.ensurePeriodic(ctx); err != nil {
		t.Fatalf("scheduling: %v", err)
	}
	// Starting again must not queue a second copy.
	if err := r.ensurePeriodic(ctx); err != nil {
		t.Fatalf("scheduling again: %v", err)
	}
	if n, err := q.CountJobs(ctx); err != nil || n != 1 {
		t.Fatalf("%d periodic rows (err %v), want exactly 1", n, err)
	}

	if ran, err := r.Once(ctx); err != nil || !ran {
		t.Fatalf("ran=%v err=%v, want a job to have run", ran, err)
	}
	if runs.Load() != 1 {
		t.Errorf("handler ran %d times, want 1", runs.Load())
	}

	if n, err := q.CountJobs(ctx); err != nil || n != 1 {
		t.Errorf("%d jobs after a periodic run (err %v), want the row kept", n, err)
	}

	// ...but not again until its interval is up.
	if ran, err := r.Once(ctx); err != nil || ran {
		t.Errorf("ran=%v err=%v; a rescheduled job ran early", ran, err)
	}
}

func TestFailedJobIsKeptRetriedAndExplains(t *testing.T) {
	ctx, q, tx := setup(t)

	r := New(q)
	r.Handle("test.flaky", func(context.Context, []byte) error {
		return errors.New("the card machine is on fire")
	})

	if _, err := Enqueue(ctx, q, Job{Kind: "test.flaky"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if ran, err := r.Once(ctx); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}

	var attempts int32
	var lastError string
	var runAt time.Time
	if err := tx.QueryRow(ctx,
		"SELECT attempts, last_error, run_at FROM jobs WHERE kind = 'test.flaky'",
	).Scan(&attempts, &lastError, &runAt); err != nil {
		t.Fatalf("reading the job back: %v", err)
	}

	// A failed job that vanished would be money silently not collected.
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
	if lastError != "the card machine is on fire" {
		t.Errorf("last_error = %q, want the handler's message", lastError)
	}
	if !runAt.After(time.Now()) {
		t.Error("a failed job is runnable again immediately; it should back off")
	}
}

// A panicking handler must cost its job a retry, not the process.
//
// The runner is a goroutine: an unrecovered panic in any handler takes the
// whole binary down, and with it the API serving bookings. This test passing at
// all is most of the point — without the recover the test binary itself dies.
func TestPanickingHandlerFailsTheJobRatherThanTheProcess(t *testing.T) {
	ctx, q, tx := setup(t)

	r := New(q)
	var payload []byte
	r.Handle("test.panics", func(context.Context, []byte) error {
		_ = payload[3] // the sort of thing a Stripe response makes easy
		return nil
	})

	if _, err := Enqueue(ctx, q, Job{Kind: "test.panics"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if ran, err := r.Once(ctx); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}

	// The runner survived, and the next job is still reachable.
	var lastError string
	var runAt time.Time
	if err := tx.QueryRow(ctx,
		"SELECT last_error, run_at FROM jobs WHERE kind = 'test.panics'",
	).Scan(&lastError, &runAt); err != nil {
		t.Fatalf("reading the job back: %v", err)
	}
	if !strings.HasPrefix(lastError, "panic:") {
		t.Errorf("last_error = %q, want it to start with the panic", lastError)
	}
	// The stack is what makes a caught panic findable afterwards.
	if !strings.Contains(lastError, "jobs.run") {
		t.Error("last_error carries no stack; a recovered panic with no trace is hard to chase")
	}
	if !runAt.After(time.Now()) {
		t.Error("a panicking job is runnable again immediately; it should back off")
	}
}

// A job whose kind nobody handles must not spin: it is rescheduled far out and
// says why, so it is visible in the table instead of burning a poll every tick.
func TestUnhandledKindBacksOffInsteadOfSpinning(t *testing.T) {
	ctx, q, tx := setup(t)

	r := New(q)
	if _, err := Enqueue(ctx, q, Job{Kind: "test.nobody"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if ran, err := r.Once(ctx); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}

	var lastError string
	var runAt time.Time
	if err := tx.QueryRow(ctx,
		"SELECT last_error, run_at FROM jobs WHERE kind = 'test.nobody'",
	).Scan(&lastError, &runAt); err != nil {
		t.Fatalf("reading the job back: %v", err)
	}
	if lastError == "" {
		t.Error("an unhandled job kind left no explanation in the row")
	}
	if time.Until(runAt) < 30*time.Minute {
		t.Errorf("an unhandled job retries in %v; it should back off hard", time.Until(runAt))
	}
}

// Claiming leases: a job in flight is invisible to the next caller, which is
// what stops two servers doing the same work.
func TestClaimingLeasesTheJob(t *testing.T) {
	ctx, q, _ := setup(t)

	if _, err := Enqueue(ctx, q, Job{Kind: "test.thing"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	first, err := q.ClaimJob(ctx, int32(Lease.Seconds()))
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if first.Attempts != 1 {
		t.Errorf("attempts = %d after claiming, want 1", first.Attempts)
	}

	if _, err := q.ClaimJob(ctx, int32(Lease.Seconds())); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a leased job was claimable again: %v", err)
	}
}

// The reason this table exists rather than a ticker: several runners polling at
// once must each get different work, and no job may run twice.
//
// This one commits, so it takes its turn with the other destructive packages.
func TestConcurrentRunnersNeverShareAJob(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	testdb.ResetJobs(t, pool)
	t.Cleanup(func() { testdb.ResetJobs(t, pool) })

	ctx := context.Background()
	q := db.New(pool)

	const total = 40
	for i := range total {
		if _, err := Enqueue(ctx, q, Job{
			Kind:      "test.contended",
			UniqueKey: fmt.Sprintf("test.contended:%d", i),
		}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}

	// ran counts handler invocations, which is the duplicate check itself: a
	// job is deleted once it succeeds, so a second runner claiming the same row
	// would push this above the number queued.
	var ran atomic.Int64

	// Every runner drains the queue through the real handler path. Between them
	// they must run each job exactly once: a job claimed twice here is, in
	// production, a card charged twice.
	const runners = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range runners {
		wg.Add(1)
		go func() {
			defer wg.Done()

			r := New(q)
			r.Handle("test.contended", func(context.Context, []byte) error {
				ran.Add(1)
				return nil
			})

			<-start
			for {
				worked, err := r.Once(ctx)
				if err != nil {
					t.Errorf("running: %v", err)
					return
				}
				if !worked {
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := ran.Load(); got != total {
		t.Errorf("%d handler runs for %d jobs; anything above means a job was claimed twice", got, total)
	}

	left, err := q.CountJobs(ctx)
	if err != nil {
		t.Fatalf("counting: %v", err)
	}
	if left != 0 {
		t.Errorf("%d jobs left behind, want 0", left)
	}
}

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	if a, b := backoff(1), backoff(4); a >= b {
		t.Errorf("backoff did not grow: attempt 1 = %v, attempt 4 = %v", a, b)
	}
	if d := backoff(40); d > backoffCap+time.Second {
		t.Errorf("backoff at attempt 40 is %v, want it capped near %v", d, backoffCap)
	}
	// Bounded so a large attempt count cannot overflow the shift into a
	// negative duration and make a failing job runnable immediately.
	if d := backoff(64); d <= 0 {
		t.Errorf("backoff overflowed to %v", d)
	}
}

// A periodic job's success resets its attempt count, and its failures are
// never retried later than its own next run. The count used to climb with
// every success, so after a few hours of quarter-hour runs one transient
// failure pushed the balance charge out by the full hour cap.
func TestAPeriodicJobRecoversFromOneFailureAtItsOwnPace(t *testing.T) {
	ctx, q, tx := setup(t)

	fail := false
	r := New(q)
	r.Every("test.periodic", 15*time.Minute, func(context.Context, []byte) error {
		if fail {
			return errors.New("one transient network error")
		}
		return nil
	})
	if err := r.ensurePeriodic(ctx); err != nil {
		t.Fatalf("scheduling: %v", err)
	}

	due := func() {
		t.Helper()
		if _, err := tx.Exec(ctx,
			"UPDATE jobs SET run_at = now() - interval '1 second' WHERE kind = 'test.periodic'",
		); err != nil {
			t.Fatalf("making the job due: %v", err)
		}
	}
	next := func() (int32, float64) {
		t.Helper()
		var attempts int32
		var delay float64
		if err := tx.QueryRow(ctx,
			"SELECT attempts, extract(epoch FROM run_at - now()) FROM jobs WHERE kind = 'test.periodic'",
		).Scan(&attempts, &delay); err != nil {
			t.Fatalf("reading the job: %v", err)
		}
		return attempts, delay
	}

	// Five hours of healthy quarter-hour runs.
	for range 20 {
		due()
		if _, err := r.Once(ctx); err != nil {
			t.Fatalf("running: %v", err)
		}
	}
	if attempts, _ := next(); attempts != 0 {
		t.Errorf("attempts = %d after twenty successes, want 0", attempts)
	}

	fail = true
	due()
	if _, err := r.Once(ctx); err != nil {
		t.Fatalf("running: %v", err)
	}
	if attempts, delay := next(); attempts != 1 || delay > 10 {
		t.Errorf("after one failure: attempts = %d, next run in %.0fs; want 1 and a retry within seconds", attempts, delay)
	}

	// However many times it fails, never later than its own interval.
	for range 15 {
		due()
		if _, err := r.Once(ctx); err != nil {
			t.Fatalf("running: %v", err)
		}
	}
	if _, delay := next(); delay > (15 * time.Minute).Seconds() {
		t.Errorf("after many failures the next run is %.0fs away, want no more than the 900s interval", delay)
	}
}

// A handler that never returns must cost its own job a retry, not the queue
// (SWEEP-2).
//
// One runner works through the queue one job at a time, so a handler stuck on
// a network call with no deadline of its own — a push service that never
// answers, a lock that is never released — used to stop the hold sweeper, the
// balance charges, refunds and every email behind it until the next restart.
// The lease already says how long a job may take; past it the job is cut off
// and retried like any other failure.
func TestAJobThatNeverFinishesIsCutOffAndRetried(t *testing.T) {
	ctx, q, tx := setup(t)

	old := jobDeadline
	jobDeadline = 200 * time.Millisecond
	defer func() { jobDeadline = old }()

	r := New(q)
	r.Handle("test.stuck", func(jobCtx context.Context, _ []byte) error {
		select {
		case <-jobCtx.Done():
			return jobCtx.Err()
		case <-time.After(10 * time.Second):
			return nil
		}
	})

	if _, err := Enqueue(ctx, q, Job{Kind: "test.stuck"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	start := time.Now()
	if ran, err := r.Once(ctx); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the runner waited %v on a job that never finishes", took)
	}

	var attempts int32
	var lastError string
	var runAt time.Time
	if err := tx.QueryRow(ctx,
		"SELECT attempts, last_error, run_at FROM jobs WHERE kind = 'test.stuck'",
	).Scan(&attempts, &lastError, &runAt); err != nil {
		t.Fatalf("reading the job back: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "deadline") {
		t.Errorf("attempts = %d, last_error = %q; want one attempt cut off at its deadline", attempts, lastError)
	}
	if !runAt.After(time.Now()) {
		t.Error("a job cut off at its deadline is runnable again immediately; it should back off")
	}
}

// A deploy restarts the server, and a job already running when the signal
// lands is allowed to finish rather than being cut off mid-call (P7-OPS-2).
//
// Cut off, the work was safe — a charge or a send retried under its
// idempotency key — but the row could not be updated with a cancelled context,
// so it sat out its whole five-minute lease, and every deploy that caught a
// job logged two errors to Sentry for something that was not a fault.
func TestAJobRunningAtShutdownIsAllowedToFinish(t *testing.T) {
	ctx, q, _ := setup(t)

	shutdown, stop := context.WithCancel(ctx)
	defer stop()

	r := New(q)
	r.Handle("test.slow", func(jobCtx context.Context, _ []byte) error {
		stop() // the signal arrives while the job is in flight
		time.Sleep(50 * time.Millisecond)
		return jobCtx.Err()
	})

	if _, err := Enqueue(ctx, q, Job{Kind: "test.slow"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	ran, err := r.Once(shutdown)
	if err != nil || !ran {
		t.Fatalf("ran=%v err=%v; a job finishing during shutdown should be recorded", ran, err)
	}
	if n, err := q.CountJobs(ctx); err != nil || n != 0 {
		t.Errorf("%d jobs left (err %v); the job finished, so its row should be gone", n, err)
	}

	// And nothing new is claimed once the signal has arrived.
	if _, err := Enqueue(ctx, q, Job{Kind: "test.slow"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if ran, _ := r.Once(shutdown); ran {
		t.Error("a job was claimed after shutdown began")
	}
}

// One that outlasts the grace is cut off the way a deadline cuts it off: it
// fails, says why, and is rescheduled on the usual backoff — not left holding
// its lease, which is what a cancelled context used to do to the bookkeeping.
func TestAJobOutlastingTheShutdownGraceIsRescheduled(t *testing.T) {
	ctx, q, tx := setup(t)

	old := shutdownGrace
	shutdownGrace = 50 * time.Millisecond
	defer func() { shutdownGrace = old }()

	shutdown, stop := context.WithCancel(ctx)
	defer stop()

	// The shape an HTTP client reports it in: the context's cause, wrapped.
	r := New(q)
	r.Handle("test.stuck", func(jobCtx context.Context, _ []byte) error {
		stop()
		<-jobCtx.Done()
		return fmt.Errorf("posting: %w", context.Cause(jobCtx))
	})

	if _, err := Enqueue(ctx, q, Job{Kind: "test.stuck"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(logger)

	start := time.Now()
	if ran, err := r.Once(shutdown); err != nil || !ran {
		t.Fatalf("ran=%v err=%v; the failure should have been recorded", ran, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("shutdown waited %v on a job that never finishes", took)
	}

	var lastError string
	var runAt time.Time
	if err := tx.QueryRow(ctx,
		"SELECT last_error, run_at FROM jobs WHERE kind = 'test.stuck'",
	).Scan(&lastError, &runAt); err != nil {
		t.Fatalf("reading the job back: %v", err)
	}
	if !strings.Contains(lastError, "shutting down") {
		t.Errorf("last_error = %q; want the interruption", lastError)
	}
	// A deploy is not a fault, and Sentry's floor is error.
	if strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("an interruption at shutdown should be one warning, not an error:\n%s", logs.String())
	}
	if !runAt.After(time.Now()) {
		t.Error("an interrupted job is runnable again immediately; it should back off")
	}
	if wait := time.Until(runAt); wait > Lease-time.Minute {
		t.Errorf("an interrupted job waits %v; it should back off, not sit out its lease", wait)
	}
}

// A periodic row whose kind no handler runs any more is dropped rather than
// failed every hour for ever (P7-OPS-3, the audit's OPS-11).
//
// It is how a withdrawn periodic job outlives its migration: roll back to a
// binary that still had it, and its ensurePeriodic writes the row again; deploy
// forward, and the new binary logged "no handler registered" at error level —
// one Sentry event an hour, for good. A periodic row carries no payload and is
// recreated by any binary that does run it the moment that binary starts, so
// dropping it loses nothing.
func TestAnOrphanedPeriodicJobIsDropped(t *testing.T) {
	ctx, q, tx := setup(t)

	if _, err := Enqueue(ctx, q, Job{Kind: "balance.warn", UniqueKey: "balance.warn"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	r := New(q)
	if ran, err := r.Once(ctx); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}

	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE kind = 'balance.warn'").Scan(&n); err != nil {
		t.Fatalf("counting: %v", err)
	}
	if n != 0 {
		t.Error("the orphaned periodic row is still queued")
	}
}

// ...and only that shape. A one-shot job of a kind this binary does not know
// may be work a newer binary queued before a rollback — a refund, a letter —
// and is kept, backed off, for the binary that can run it.
func TestAnUnknownOneShotJobIsKept(t *testing.T) {
	ctx, q, tx := setup(t)

	for _, j := range []Job{
		{Kind: "test.future", Payload: map[string]string{"code": "BH-ABC234"}},
		{Kind: "test.future", UniqueKey: "test.future:BH-ABC234"},
	} {
		if _, err := Enqueue(ctx, q, j); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	r := New(q)
	for range 2 {
		if ran, err := r.Once(ctx); err != nil || !ran {
			t.Fatalf("ran=%v err=%v", ran, err)
		}
	}

	var n int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM jobs WHERE kind = 'test.future' AND run_at > now() + interval '30 minutes'",
	).Scan(&n); err != nil {
		t.Fatalf("counting: %v", err)
	}
	if n != 2 {
		t.Errorf("%d of 2 unknown one-shot jobs kept and backed off", n)
	}
}
