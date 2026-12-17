-- +goose Up

-- Two rebuilds of the rate calendar take turns (P7-SERVER-4).
--
-- A rebuild deletes the calendar from its start and inserts it again. Two at
-- once — two owners saving a season in the same minute, or a save while the
-- monthly job runs — collided: the second one's DELETE ran on a snapshot taken
-- before the first committed, so it could not see the rows the first had just
-- written, and its INSERT then hit them on the primary key. The owner who
-- pressed Save second got "something went wrong"; the job failed and retried.
--
-- A transaction-scoped advisory lock, taken before the DELETE, so the second
-- rebuild waits for the first to commit or roll back, and its DELETE then
-- starts on a fresh snapshot that sees whatever the first left. Held to the
-- end of the caller's transaction: a season saved and its calendar rebuilt
-- commit together, and nothing else can rebuild in between. 4775 because 4771
-- is the per-room booking lock (two-key) and 4772 to 4774 are the test
-- suites'. Otherwise unchanged from 00015.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION rebuild_rate_calendar(p_from date, p_to date) RETURNS bigint AS $$
DECLARE
  inserted bigint;
BEGIN
  PERFORM pg_advisory_xact_lock(4775);

  DELETE FROM rate_calendar WHERE date >= p_from;

  INSERT INTO rate_calendar (room_id, date, price_cents, min_stay)
  SELECT room_id, night, price_cents, min_stay
  FROM generated_rate_calendar(p_from, p_to);

  GET DIAGNOSTICS inserted = ROW_COUNT;
  RETURN inserted;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION rebuild_rate_calendar(p_from date, p_to date) RETURNS bigint AS $$
DECLARE
  inserted bigint;
BEGIN
  DELETE FROM rate_calendar WHERE date >= p_from;

  INSERT INTO rate_calendar (room_id, date, price_cents, min_stay)
  SELECT room_id, night, price_cents, min_stay
  FROM generated_rate_calendar(p_from, p_to);

  GET DIAGNOSTICS inserted = ROW_COUNT;
  RETURN inserted;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
