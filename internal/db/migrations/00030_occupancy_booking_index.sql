-- +goose Up

-- room_occupancy.booking_id is a foreign key with nothing to look it up by
-- (P7-DB-5). The exclusion constraint's index leads with room_id, so every
-- query that starts from a booking read the whole table: the hold countdown on
-- the confirmation page, promoting a hold, releasing a cancelled stay's room,
-- the sweeper's "is the hold gone" test, and the cascade when a booking row is
-- deleted. The table only grows — a finished stay's row stays — so that is a
-- scan that gets a little longer every week, several of them under a booking's
-- row lock.
--
-- Partial, because blocks carry no booking and are never looked up this way.
-- A plain CREATE INDEX rather than CONCURRENTLY: goose runs each migration in a
-- transaction, and on a table of a few thousand rows the write lock it takes
-- lasts milliseconds.
CREATE INDEX room_occupancy_booking_id_idx
  ON room_occupancy (booking_id)
  WHERE booking_id IS NOT NULL;

-- +goose Down
DROP INDEX room_occupancy_booking_id_idx;
