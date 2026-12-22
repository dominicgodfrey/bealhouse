-- +goose Up

-- The moves a booking's status may make, held by the database.
--
-- ConfirmBooking and CancelBooking are plain UPDATEs with no condition on the
-- status they start from. Every caller locks the booking and checks first, and
-- that is all that kept a cancelled stay from being confirmed again by a late
-- payment. This makes the rule the database's, as the exclusion constraint is
-- for double booking (CLAUDE.md: the database enforces the invariants):
--
--   pending   -> confirmed, cancelled, expired
--   expired   -> confirmed (a payment that landed after the hold lapsed and
--                re-claimed the room), cancelled (the same, room gone)
--   confirmed -> cancelled
--   cancelled -> nothing
--
-- Writing the status a booking already has is allowed and changes nothing, so
-- a confirmation that runs again on a confirmed stay (the T-7 balance landing)
-- and a refund path that cancels an already-cancelled stay both still pass.
--
-- OR REPLACE, because the function can already be there: a database restored
-- from a backup older than this file by a restore that dropped only what the
-- backup names kept the function and lost the table its trigger was on.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION booking_status_transition() RETURNS trigger AS $$
BEGIN
  IF NEW.status = OLD.status THEN
    RETURN NEW;
  END IF;
  IF (OLD.status = 'pending'   AND NEW.status IN ('confirmed', 'cancelled', 'expired'))
  OR (OLD.status = 'expired'   AND NEW.status IN ('confirmed', 'cancelled'))
  OR (OLD.status = 'confirmed' AND NEW.status = 'cancelled') THEN
    RETURN NEW;
  END IF;
  RAISE EXCEPTION 'booking % cannot go from % to %', OLD.code, OLD.status, NEW.status
    USING ERRCODE = 'check_violation';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER booking_status_transition
  BEFORE UPDATE OF status ON bookings
  FOR EACH ROW EXECUTE FUNCTION booking_status_transition();

-- +goose Down
DROP TRIGGER IF EXISTS booking_status_transition ON bookings;
DROP FUNCTION IF EXISTS booking_status_transition();
