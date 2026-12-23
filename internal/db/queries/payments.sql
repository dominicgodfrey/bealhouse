-- Recording a payment is the one write in this system that a hostile network can
-- ask for twice. Stripe's delivery is at-least-once, so every statement here is
-- written to be safe to run again rather than guarded by a flag somewhere else.

-- Record a movement of money, once.
--
-- DO NOTHING rather than DO UPDATE: a redelivered event carries the same
-- amounts, so there is nothing to update, and the empty result is the signal
-- the caller needs — this event has already been applied, stop here and do not
-- add to amount_paid_cents a second time.
--
-- The conflict target is (stripe_id, status), not stripe_id alone. A guest
-- whose card is declined retries on the same PaymentIntent, so one intent
-- legitimately produces a failed row and then a succeeded one; keying on the id
-- alone made the success collide with the failure and the payment was dropped
-- on the floor while the guest's card was charged.
-- name: RecordPayment :one
INSERT INTO payments (booking_id, stripe_id, kind, amount_cents, status)
VALUES (
  sqlc.arg(booking_id),
  sqlc.arg(stripe_id),
  sqlc.arg(kind),
  sqlc.arg(amount_cents),
  sqlc.arg(status)
)
ON CONFLICT (stripe_id, status) DO NOTHING
RETURNING id;

-- Record a refund, once, with where it came from.
--
-- Its own statement rather than two more arguments on RecordPayment, because
-- only a refund names the intent it was taken from and the request it belongs
-- to — the CHECK on payments says so — and the charge paths have no business
-- passing either.
--
-- Nothing is written for a refund already marked failed. A failed refund never
-- succeeds later, but a retried job gets the same refund back from the
-- processor's idempotency, and the unique key is the id *and* the status: it
-- would go in again beside its failed row and count as money returned
-- (P3-REFMAIL-1). Zero rows, as for a refund already recorded.
-- name: RecordRefundPayment :one
INSERT INTO payments (booking_id, stripe_id, kind, amount_cents, status, refund_of, refund_request)
SELECT
  sqlc.arg(booking_id),
  sqlc.arg(stripe_id),
  'refund',
  sqlc.arg(amount_cents),
  'succeeded',
  sqlc.arg(refund_of),
  sqlc.arg(refund_request)
WHERE NOT EXISTS (
  SELECT 1 FROM payments
  WHERE stripe_id = sqlc.arg(stripe_id)
    AND kind = 'refund'
    AND status = 'failed'
)
ON CONFLICT (stripe_id, status) DO NOTHING
RETURNING id;

-- Whose payment this is, for a refund made outside the site, which names only
-- the payment it came off.
-- name: BookingCodeOfPayment :one
SELECT b.code
FROM payments p
JOIN bookings b ON b.id = p.booking_id
WHERE p.stripe_id = sqlc.arg(stripe_id)
  AND p.kind <> 'refund'
  AND p.status = 'succeeded';

-- A refund the processor accepted and then could not deliver: the card was
-- closed, or the bank sent it back. The row stays, as the history of what was
-- tried, and stops counting as money returned. Zero rows means there is no
-- such refund recorded as succeeded on this booking.
-- name: FailRefundPayment :one
UPDATE payments
SET status = 'failed'
WHERE booking_id = sqlc.arg(booking_id)
  AND stripe_id = sqlc.arg(stripe_id)
  AND kind = 'refund'
  AND status = 'succeeded'
RETURNING amount_cents;

-- Whether any of these refunds has since come back undelivered. The guest's
-- "a refund is on its way" email asks this just before it goes, and is dropped
-- when the answer is yes (decision #34).
-- name: AnyRefundFailed :one
SELECT EXISTS (
  SELECT 1 FROM payments
  WHERE kind = 'refund'
    AND status = 'failed'
    AND stripe_id = ANY(sqlc.arg(stripe_ids)::text[])
)::bool AS failed;

-- name: ListPaymentsForBooking :many
SELECT id, stripe_id, kind, amount_cents, status, created_at,
       coalesce(refund_of, '')::text      AS refund_of,
       coalesce(refund_request, '')::text AS refund_request
FROM payments
WHERE booking_id = sqlc.arg(booking_id)
ORDER BY created_at, id;

-- What has gone back on a booking, or is queued to.
--
-- The gross in amount_paid_cents never shrinks (decision #25), so "how much is
-- left to refund" is that less this. The queued half matters as much as the
-- recorded one: an owner's goodwill refund still waiting for the processor is
-- money already promised, and a cancellation that ignored it would tell the
-- guest a figure the jobs could not both send. A queued request counts for what
-- it has not yet recorded under its own name, so one halfway through is not
-- counted twice. A request for "everything" (no amountCents) has no figure to
-- add; QueuedFullRefund is how a caller sees one.
-- name: SumRefundsForBooking :one
SELECT ((
  SELECT coalesce(sum(p.amount_cents), 0)
  FROM payments p
  WHERE p.booking_id = sqlc.arg(booking_id)
    AND p.kind = 'refund'
    AND p.status = 'succeeded'
) + (
  SELECT coalesce(sum(greatest(
    (j.payload->>'amountCents')::bigint - coalesce((
      SELECT sum(p.amount_cents)
      FROM payments p
      WHERE p.booking_id = sqlc.arg(booking_id)
        AND p.kind = 'refund'
        AND p.status = 'succeeded'
        AND p.refund_request = j.payload->>'request'
    ), 0),
    0)), 0)
  FROM jobs j
  WHERE j.kind = sqlc.arg(job_kind)::text
    AND j.payload->>'code' = sqlc.arg(code)::text
    AND j.payload ? 'amountCents'
))::bigint AS total;

-- Whether a request for "everything still held" is waiting on a booking:
-- decision #24's refund of a stay the inn could not honour. It carries no
-- amount because the job reads the figure off the ledger when it runs, so
-- while it waits nothing else is left to refund.
-- name: QueuedFullRefund :one
SELECT EXISTS (
  SELECT 1 FROM jobs j
  WHERE j.kind = sqlc.arg(job_kind)::text
    AND j.payload->>'code' = sqlc.arg(code)::text
    AND NOT j.payload ? 'amountCents'
)::bool AS queued;

-- How every refund request started on a booking and not yet finished was divided
-- over its payments (PlanRefund). A job queued by a binary from before requests
-- had names goes by the name given.
-- name: ListRefundPlans :many
SELECT coalesce(nullif(j.payload->>'request', ''), sqlc.arg(unnamed)::text)::text AS request,
       (j.payload->'slices')::jsonb AS slices
FROM jobs j
WHERE j.kind = sqlc.arg(job_kind)::text
  AND j.payload->>'code' = sqlc.arg(code)::text
  AND j.payload ? 'slices'
ORDER BY j.id;

-- Keep how a refund request is divided on its own job, before any of it is sent.
-- It lives exactly as long as the request has something left to do, and a binary
-- that does not know the field ignores it.
-- name: PlanRefund :exec
UPDATE jobs
SET payload = payload || jsonb_build_object('slices', sqlc.arg(slices)::jsonb)
WHERE kind = sqlc.arg(job_kind)::text
  AND payload->>'code' = sqlc.arg(code)::text
  AND coalesce(nullif(payload->>'request', ''), sqlc.arg(unnamed)::text) = sqlc.arg(request)::text;

-- Whether one named refund request is already known on a booking: still
-- queued, or already on the ledger. The owner's manual refund carries a name
-- the console chose before sending it, so pressing the button again after an
-- answer that never arrived finds the first one here instead of queueing the
-- money a second time. A finished job is deleted, which is why the ledger is
-- asked as well as the queue.
-- name: RefundRequestKnown :one
SELECT (
  EXISTS (
    SELECT 1 FROM jobs j
    WHERE j.kind = sqlc.arg(job_kind)::text
      AND j.payload->>'code' = sqlc.arg(code)::text
      AND j.payload->>'request' = sqlc.arg(request)::text
  )
  OR EXISTS (
    SELECT 1 FROM payments p
    JOIN bookings b ON b.id = p.booking_id
    WHERE b.code = sqlc.arg(code)::text
      AND p.kind = 'refund'
      AND p.refund_request = sqlc.arg(request)::text
  )
)::bool AS known;

-- Note this event as handled. Zero rows affected means it already was.
-- name: RecordStripeEvent :execrows
INSERT INTO stripe_events (id, type)
VALUES (sqlc.arg(id), sqlc.arg(type))
ON CONFLICT (id) DO NOTHING;

-- Which of these events have been handled already. Asked by the job that reads
-- Stripe's own list of them, most of which the webhook has long since recorded.
-- name: KnownStripeEvents :many
SELECT id FROM stripe_events WHERE id = ANY(sqlc.arg(ids)::text[]);

-- Add to the gross collected.
--
-- amount_paid_cents only ever grows. A refund is a row in payments, never a
-- subtraction here: pricing.Refund derives what to return from what was
-- collected, so reducing this column would make a second cancellation compute a
-- smaller refund off an already-reduced figure.
--
-- Separate from confirming the booking on purpose. Money can arrive for a stay
-- that cannot happen — the room was resold while the guest was paying — and the
-- ledger has to record that honestly without the status claiming the guest has
-- a room.
-- name: AddPaymentToBooking :exec
UPDATE bookings
SET amount_paid_cents = amount_paid_cents + sqlc.arg(amount_cents),
    updated_at        = now()
WHERE id = sqlc.arg(id);

-- name: ConfirmBooking :exec
UPDATE bookings
SET status     = 'confirmed',
    updated_at = now()
WHERE id = sqlc.arg(id);

-- How much of the room this booking still holds.
--
-- Asked after a promotion affects no rows, to tell the two reasons apart: a
-- stay that was already confirmed and is now taking its balance charge still
-- has its occupancy, while a hold the sweeper reclaimed has none — and only the
-- second one has to go and take the room back.
-- name: CountBookingOccupancy :one
SELECT count(*) FROM room_occupancy WHERE booking_id = sqlc.arg(booking_id);

-- Whether anything other than this booking now occupies any of its nights.
--
-- Asked before opening a payment for a pending booking (ADV-BOOK-2). Its hold
-- may have lapsed while the guest sat on the pay page, which the grace period
-- deliberately allows; but once somebody else has the room, a payment opened
-- now can only be taken and then sent back.
-- name: BookingRoomTakenByAnother :one
SELECT EXISTS (
  SELECT 1
  FROM booking_rooms br
  JOIN room_occupancy o
    ON o.room_id = br.room_id
   AND o.during && daterange(br.checkin, br.checkout, '[)')
   AND o.booking_id IS DISTINCT FROM br.booking_id
  WHERE br.booking_id = sqlc.arg(booking_id)
)::bool AS taken;

-- Turn the checkout hold into the stay itself.
--
-- kind and expires_at have to move together: occupancy_holds_expire asserts
-- (kind = 'hold') = (expires_at IS NOT NULL), so setting either one alone would
-- violate it. Doing both in one statement is what makes the promotion legal
-- without ever dropping the row — the room is never, for any instant,
-- unoccupied and available to somebody else.
--
-- It takes the same per-room advisory lock CreateOccupancy does, first, and in
-- room-id order (ADV-BOOK-1). An UPDATE of a row the exclusion constraint
-- covers is checked against the constraint again, so without the lock a block
-- or a re-claim inserted in the same instant could wait on this promotion
-- while this promotion's re-check waited on it: a deadlock, which reached the
-- owner as an error on the block and the webhook as a 500. Under the lock the
-- insert simply queues behind the promotion and gets its clean 23P01.
--
-- The count() is what makes every lock be taken before the row is touched,
-- whatever plan the join gets, rather than one per row as the update goes.
-- name: PromoteHoldToBooking :execrows
WITH room_lock AS (
  SELECT count(*) AS rooms
  FROM (
    SELECT pg_advisory_xact_lock(4771, h.room_id::int)
    FROM room_occupancy h
    WHERE h.booking_id = sqlc.arg(booking_id) AND h.kind = 'hold'
    ORDER BY h.room_id
  ) locked
)
UPDATE room_occupancy o
SET kind = 'booking', expires_at = NULL
FROM room_lock
WHERE o.booking_id = sqlc.arg(booking_id) AND o.kind = 'hold';

-- Take the booking's row lock for the rest of the transaction.
--
-- For the writes that decide something from what they read: a payment, a
-- refused payment, a cancellation and the refund it queues, the owner's manual
-- refund, a refund that came back, the balance run's flag. Without it two at
-- once both read the stay as it was and act on it — two refunds for money only
-- one of them can send, a room re-claimed for a stay just cancelled. The next
-- statement reads whatever the transaction that held the lock committed.
-- name: LockBooking :one
SELECT id FROM bookings
WHERE code = sqlc.arg(code)
FOR UPDATE;

-- What the payment path needs to know about a booking.
--
-- The guest comes with it. Opening a payment names them to the processor for
-- its receipt, and confirming one queues the inn's own confirmation inside the
-- same transaction that recorded the money -- so a second lookup would be a
-- second thing that can fail after the money has moved.
--
-- Still narrower than GetBookingByCode: no rooms, no nightly prices. Nothing on
-- this path renders a stay.
-- name: GetBookingForPayment :one
SELECT
  b.id,
  b.code,
  b.status,
  b.checkin,
  b.checkout,
  b.total_cents,
  b.deposit_cents,
  b.balance_due_cents,
  b.amount_paid_cents,
  b.balance_charge_at,
  b.balance_charge_failed_at,
  b.payment_intent_id,
  g.email AS guest_email,
  coalesce(b.guest_name, g.name)::text AS guest_name
FROM bookings b
JOIN guests g ON g.id = b.guest_id
WHERE b.code = sqlc.arg(code);

-- Note that a PaymentIntent now exists for this booking, which is what stops
-- the sweeper expiring it out from under a guest who is mid-payment.
-- name: StartPayment :exec
UPDATE bookings
SET payment_intent_id  = sqlc.arg(payment_intent_id),
    payment_started_at = now(),
    updated_at         = now()
WHERE id = sqlc.arg(id);

-- Keep the card the processor saved, so the T-7 charge has something to bill.
--
-- Written in the same transaction as the payment that produced it. A stay that
-- reached confirmed without these is one whose balance can never be collected,
-- and the guest would find out at the door.
-- name: SaveBookingCard :exec
UPDATE bookings
SET stripe_customer_id       = sqlc.arg(stripe_customer_id),
    stripe_payment_method_id = sqlc.arg(stripe_payment_method_id),
    updated_at               = now()
WHERE id = sqlc.arg(id);

-- The T-7 charge was declined. The stay stays confirmed — the guest is still
-- arriving — and the owner gets an unmissable flag instead.
-- The T-7 charge was accepted and is still settling: a bank debit. The scan
-- leaves the stay alone from now on, so it never starts a second debit for the
-- same balance once the first one's idempotency key has lapsed (00033).
-- name: MarkBalanceChargeSettling :exec
UPDATE bookings
SET balance_charge_settling_at = coalesce(balance_charge_settling_at, now()),
    updated_at                 = now()
WHERE code = sqlc.arg(code);

-- name: MarkBalanceChargeFailed :exec
UPDATE bookings
SET balance_charge_failed_at = now(),
    updated_at               = now()
WHERE id = sqlc.arg(id);

-- The balance has now been paid in full, so the refusal flag has done its job.
-- Cleared rather than left to sit on the console's frame as a stay somebody
-- still has to ring: the failed attempt stays in the ledger as the record of
-- what happened.
-- name: ClearSettledBalanceFlag :exec
UPDATE bookings
SET balance_charge_failed_at = NULL,
    updated_at               = now()
WHERE id = sqlc.arg(id)
  AND balance_charge_failed_at IS NOT NULL
  AND amount_paid_cents >= total_cents;

-- name: CancelBooking :exec
UPDATE bookings
SET status     = 'cancelled',
    updated_at = now()
WHERE id = sqlc.arg(id);

-- Put the room back on sale. Used when a stay is cancelled, and on the path
-- where a payment succeeded for a room we could not re-claim.
-- name: ReleaseBookingOccupancy :execrows
DELETE FROM room_occupancy WHERE booking_id = sqlc.arg(booking_id);

-- Confirmed stays whose balance is due and not yet collected.
--
-- The amount_paid_cents < total_cents test is what makes the scan idempotent:
-- once the charge lands, the booking stops matching, so re-running the scan is
-- free and a missed day catches up by itself.
--
-- The guest and the saved card come back with it. Both scans exist only to send
-- a guest a message or take their money, and a second round trip per row to
-- find out who they are would be a query that can fail halfway through a batch.
-- name: ListBookingsDueForBalanceCharge :many
SELECT
  b.id,
  b.code,
  b.checkin,
  b.checkout,
  b.balance_charge_at,
  b.total_cents,
  b.amount_paid_cents,
  b.balance_due_cents,
  b.stripe_customer_id,
  b.stripe_payment_method_id,
  g.email AS guest_email,
  coalesce(b.guest_name, g.name)::text AS guest_name
FROM bookings b
JOIN guests g ON g.id = b.guest_id
WHERE b.status = 'confirmed'
  AND b.balance_charge_at IS NOT NULL
  AND b.balance_charge_at <= sqlc.arg(on_date)
  AND b.amount_paid_cents < b.total_cents
  AND b.balance_charge_failed_at IS NULL
  AND b.balance_charge_settling_at IS NULL
ORDER BY b.balance_charge_at, b.id;
