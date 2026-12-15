-- +goose Up

-- The day-before balance email is withdrawn, and with it the job that sent it.
-- Left in place, the runner would claim the row, find no handler and log an
-- error every time it came round. bookings.balance_warned_at stays, unused, so
-- an older binary running against this schema during a deploy still works.
DELETE FROM jobs WHERE kind = 'balance.warn';

-- +goose Down
-- Nothing to undo: the older binary's runner recreates the row on start.
SELECT 1;
