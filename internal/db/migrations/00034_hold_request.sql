-- +goose Up

-- Which press of "Hold this room" made a booking, so that a press repeated
-- because its answer was lost is answered with the booking it made.
--
-- A hash of the page's own random name for the request together with the room,
-- the dates and the party. Hashed because the name brings back a payment token
-- and a dump should not hold one; the stay is in it so that one name used for
-- two rooms is two requests. Unique among pending bookings only: once a hold
-- has run out, or been paid for, the name is free.
ALTER TABLE bookings ADD COLUMN hold_request text;
CREATE UNIQUE INDEX bookings_pending_hold_request
  ON bookings (hold_request) WHERE status = 'pending';

-- +goose Down
DROP INDEX IF EXISTS bookings_pending_hold_request;
ALTER TABLE bookings DROP COLUMN IF EXISTS hold_request;
