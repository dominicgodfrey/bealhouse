// Package jobs is the durable background worker: one Postgres table, polled.
//
// ARCHITECTURE.md's job runner, and deliberately not a queue server. The work
// this inn has to do in the background — reclaim a lapsed hold, charge a
// balance at T-7, write to a guest leaving today — is measured in a handful of
// rows a day. What matters is that none of it is lost when the process
// restarts, and that two servers could run it without doing anything twice.
// A table with FOR UPDATE SKIP LOCKED gives both, and there is nothing else to
// operate.
//
// A claimed job is leased, not deleted: the claim pushes run_at into the future
// so nobody else takes it, and a runner that dies mid-job leaves work that
// comes back on its own when the lease lapses. Every handler therefore has to
// tolerate being run twice, which is the same discipline the webhook path
// already lives under.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "bealhouse/internal/db/gen"
)

const (
	// PollInterval is how often the runner looks for work. The tightest
	// deadline in the table is hold.sweep's minute, and this is well inside it
	// on purpose: a job put back for a minute from when it finished is not due
	// yet at a tick exactly a minute on, so polling every minute ran it every
	// other one. A poll that finds nothing is one indexed read.
	PollInterval = 15 * time.Second

	// Lease is how long a claimed job is hidden from other runners. Comfortably
	// longer than any handler here should take, and short enough that a crashed
	// runner's work is picked up while the guest is still on the page.
	Lease = 5 * time.Minute

	// backoffCap bounds the retry delay. A job failing for an hour is a problem
	// a person needs to look at, and stretching the interval further only
	// delays their finding out.
	backoffCap = time.Hour
)

// jobDeadline is how long one handler may run before its context is cancelled
// (SWEEP-2). The lease, because that is already this package's statement of
// how long a job should take, and past it the row is claimable again anyway.
//
// It exists because the runner runs one job at a time: a handler stuck on a
// call with no deadline of its own would otherwise hold the hold sweeper, the
// balance charges, refunds and every email behind it until the next restart.
// Cutting it off is the same thing a shutdown does mid-job, which every
// handler here already survives — a charge or a refund retried under its
// idempotency key, a transaction rolled back. A variable so the test need not
// wait five minutes.
var jobDeadline = Lease

// shutdownGrace is how long a job already running when the server is told to
// stop may go on to finish (P7-OPS-2).
//
// A deploy is a restart, and the signal used to cancel the job's context at
// once: a charge or an email cut off mid-call, retried later under its
// idempotency key, which was safe — but the row's own bookkeeping ran on that
// same cancelled context, failed, and left the job sitting out its whole
// lease, with two errors in Sentry for every deploy that caught one. Most jobs
// here take milliseconds; this is the allowance for the one that is waiting on
// Stripe or Resend when the signal lands. Well inside the unit's
// TimeoutStopSec, and it runs alongside the HTTP server's own drain rather
// than after it. A variable so the test need not wait ten seconds.
var shutdownGrace = 10 * time.Second

// bookkeepingTimeout bounds recording a job's outcome once shutdown has begun,
// so a database that has stopped answering cannot hold the process open.
const bookkeepingTimeout = 5 * time.Second

// Handler does one job's work.
//
// It must be safe to run twice: leases lapse, processes die between finishing
// the work and recording that they finished, and Postgres is the only thing
// that knows for certain what has already happened.
type Handler func(ctx context.Context, payload []byte) error

type registration struct {
	fn Handler

	// repeat is non-zero for periodic work. A periodic job is rescheduled
	// rather than deleted when it succeeds, so one row lives in the table
	// forever and the schedule survives restarts without anything having to
	// re-create it.
	repeat time.Duration
}

// Runner polls the jobs table and runs what it finds.
type Runner struct {
	q     *db.Queries
	kinds map[string]registration
}

func New(q *db.Queries) *Runner {
	return &Runner{q: q, kinds: make(map[string]registration)}
}

// Handle registers a one-shot job kind. The row is deleted when it succeeds.
func (r *Runner) Handle(kind string, fn Handler) {
	r.kinds[kind] = registration{fn: fn}
}

// Every registers periodic work, which the runner keeps rescheduling.
//
// The row is created once, keyed on the kind, so restarting the server does not
// accumulate duplicates and two servers do not run it twice.
func (r *Runner) Every(kind string, interval time.Duration, fn Handler) {
	r.kinds[kind] = registration{fn: fn, repeat: interval}
}

// Run works the queue until the context is cancelled.
//
// A failure to reach the database is logged and retried on the next tick rather
// than being fatal: Postgres being briefly unreachable is not a reason to bring
// down a server that is otherwise taking bookings.
func (r *Runner) Run(ctx context.Context) {
	if err := r.ensurePeriodic(ctx); err != nil {
		slog.Error("scheduling periodic jobs", "err", err)
	}

	ticker := time.NewTicker(PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.drain(ctx)
		}
	}
}

// drain runs whatever is due right now, one job at a time until the queue is
// empty. Sequential on purpose: this is a seven-room inn, and a runner that
// cannot keep up with its own workload is telling you something a worker pool
// would hide.
func (r *Runner) drain(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		ran, err := r.Once(ctx)
		if err != nil {
			slog.Error("running a job", "err", err)
			return
		}
		if !ran {
			return
		}
	}
}

// Once claims and runs a single job, reporting whether there was one.
//
// Exported so tests can drive the runner a step at a time rather than waiting
// on a ticker.
//
// ctx is the server's: once it is cancelled nothing new is claimed, and a job
// already claimed gets shutdownGrace to finish before its own context is
// cancelled. Recording the outcome happens either way, on a context shutdown
// does not cancel, so a job interrupted at a deploy is rescheduled on the
// ordinary backoff rather than left holding its lease.
func (r *Runner) Once(ctx context.Context) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	job, err := r.q.ClaimJob(ctx, int32(Lease.Seconds()))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("jobs: claiming: %w", err)
	}

	work, finished := graceful(ctx)
	defer finished()
	ctx = work

	reg, ok := r.kinds[job.Kind]
	if !ok && job.UniqueKey != nil && *job.UniqueKey == job.Kind {
		// The periodic row of a kind this binary no longer runs (P7-OPS-3).
		// Only ensurePeriodic keys a row on its bare kind, a periodic row has
		// no payload, and any binary that does run the kind writes it again
		// when it starts — so it is dropped, where failing it would log an
		// error every hour for as long as the row lives. A rollback to a binary
		// that still had the job is how one comes back after its migration.
		slog.Warn("dropping a periodic job no handler runs", "kind", job.Kind, "id", job.ID)
		ctx, cancel := bookkeeping(ctx)
		defer cancel()
		if err := r.q.DeleteJob(ctx, job.ID); err != nil {
			return true, fmt.Errorf("jobs: dropping %s: %w", job.Kind, err)
		}
		return true, nil
	}
	if !ok {
		// Not an error worth retrying quickly: nothing will change until
		// somebody deploys a handler. Push it out and say so in the row, so it
		// is visible rather than spinning.
		slog.Error("no handler registered for job kind", "kind", job.Kind, "id", job.ID)
		return true, r.fail(ctx, job.ID, backoffCap, "no handler registered for "+job.Kind)
	}

	if err := run(ctx, reg.fn, job.Payload); err != nil {
		if errors.Is(context.Cause(ctx), errShutdown) {
			// Not a fault: the deploy that is stopping this process will start
			// one that runs it again in a few seconds.
			slog.Warn("job interrupted by shutdown; it will be retried",
				"kind", job.Kind, "id", job.ID, "attempts", job.Attempts)
		} else {
			slog.Error("job failed",
				"kind", job.Kind, "id", job.ID, "attempts", job.Attempts, "err", err)
		}

		// A periodic job is never retried later than its own next run would
		// have been. Backing the balance charge off by the full hour cap would
		// leave every other stay's noon charge waiting behind one failure.
		delay := backoff(job.Attempts)
		if reg.repeat > 0 && delay > reg.repeat {
			delay = reg.repeat
		}
		return true, r.fail(ctx, job.ID, delay, err.Error())
	}

	ctx, cancel := bookkeeping(ctx)
	defer cancel()

	if reg.repeat > 0 {
		// Periodic work: put it back rather than deleting it, and clear the
		// error and the attempt count from any previous failure now that it has
		// worked, so the next failure backs off from the start.
		if err := r.q.RepeatJob(ctx, db.RepeatJobParams{
			ID:           job.ID,
			DelaySeconds: int32(reg.repeat.Seconds()),
		}); err != nil {
			return true, fmt.Errorf("jobs: rescheduling %s: %w", job.Kind, err)
		}
		return true, nil
	}

	if err := r.q.DeleteJob(ctx, job.ID); err != nil {
		return true, fmt.Errorf("jobs: deleting %s: %w", job.Kind, err)
	}
	return true, nil
}

// errShutdown is the cause a job's context carries when shutdownGrace ran out.
var errShutdown = errors.New("jobs: the server is shutting down")

// graceful returns the context a claimed job runs under: cancelled not when
// the server's context is, but shutdownGrace after it, with errShutdown as the
// cause. Call finished once the job is done with it. The handler's own
// deadline still comes from run, on top of this.
func graceful(server context.Context) (context.Context, func()) {
	work, cancel := context.WithCancelCause(context.WithoutCancel(server))
	allowance := shutdownGrace
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
			return
		case <-server.Done():
		}
		grace := time.NewTimer(allowance)
		defer grace.Stop()
		select {
		case <-done:
		case <-grace.C:
			cancel(errShutdown)
		}
	}()
	return work, func() {
		close(done)
		cancel(nil)
	}
}

// run calls a handler and turns a panic into an ordinary job failure.
//
// The runner is a goroutine, so without this a nil map or a short slice
// anywhere in a handler does not fail the job — it takes down the process, and
// with it the API that is serving bookings. Background work misbehaving must
// cost the inn that job and a retry, never the front door.
//
// The stack goes in the error, and so into the row's last_error, because a
// panic that has been caught is otherwise the hardest kind to find later.
func run(ctx context.Context, fn Handler, payload []byte) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, jobDeadline)
	defer cancel()
	return fn(ctx, payload)
}

func (r *Runner) fail(ctx context.Context, id int64, delay time.Duration, reason string) error {
	ctx, cancel := bookkeeping(ctx)
	defer cancel()
	if err := r.q.RescheduleJob(ctx, db.RescheduleJobParams{
		ID:           id,
		DelaySeconds: int32(delay.Seconds()),
		LastError:    reason,
	}); err != nil {
		return fmt.Errorf("jobs: rescheduling after failure: %w", err)
	}
	return nil
}

// bookkeeping is the context a job's outcome is written under: one a shutdown
// or the job's own cut-off has not cancelled, since an outcome that cannot be
// recorded leaves the job holding its lease, and bounded, so a database that
// has stopped answering cannot hold the runner forever.
func bookkeeping(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
}

// ensurePeriodic makes sure every periodic kind has its one row.
//
// Keyed on the kind, so this is safe to call on every start and from every
// server: the second insert affects nothing.
func (r *Runner) ensurePeriodic(ctx context.Context) error {
	for kind, reg := range r.kinds {
		if reg.repeat == 0 {
			continue
		}
		if _, err := Enqueue(ctx, r.q, Job{Kind: kind, UniqueKey: kind}); err != nil {
			return err
		}
	}
	return nil
}

// Job is work to be queued.
type Job struct {
	Kind string

	// RunAt is when the job becomes runnable. Zero means now.
	RunAt time.Time

	// Payload is optional JSON-encodable detail. Nil becomes an empty object.
	Payload any

	// UniqueKey deduplicates. Two jobs with the same key cannot both be queued,
	// which is what lets a scan enqueue the same work every tick without
	// checking first. Empty means no deduplication.
	UniqueKey string
}

// Enqueue adds work to the table, reporting whether it was actually added.
//
// False means an identical job was already queued, which is an ordinary answer
// rather than a failure: the T-7 scan finds the same booking every minute until
// its charge lands.
func Enqueue(ctx context.Context, q *db.Queries, j Job) (bool, error) {
	payload := []byte("{}")
	if j.Payload != nil {
		encoded, err := json.Marshal(j.Payload)
		if err != nil {
			return false, fmt.Errorf("jobs: encoding the payload for %s: %w", j.Kind, err)
		}
		payload = encoded
	}

	// Left NULL for "as soon as possible", so the database's clock decides what
	// that means. See the query: the claim compares against now(), and stamping
	// this from Go makes due-ness depend on the skew between two machines.
	var runAt pgtype.Timestamptz
	if !j.RunAt.IsZero() {
		runAt = pgtype.Timestamptz{Time: j.RunAt, Valid: true}
	}

	var key *string
	if j.UniqueKey != "" {
		key = &j.UniqueKey
	}

	added, err := q.EnqueueJob(ctx, db.EnqueueJobParams{
		Kind:      j.Kind,
		RunAt:     runAt,
		Payload:   payload,
		UniqueKey: key,
	})
	if err != nil {
		return false, fmt.Errorf("jobs: enqueueing %s: %w", j.Kind, err)
	}
	return added > 0, nil
}

// backoff grows with the attempt count and is jittered, so a batch of jobs that
// failed together for the same reason does not retry in lockstep and fail
// together again.
func backoff(attempts int32) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	// 1<<attempts seconds, capped. attempts is bounded well below the point
	// where this could overflow, because the cap bites within a dozen tries.
	delay := backoffCap
	if attempts < 32 {
		if d := time.Duration(1<<uint(attempts)) * time.Second; d < backoffCap {
			delay = d
		}
	}
	return delay + time.Duration(rand.IntN(1000))*time.Millisecond
}
