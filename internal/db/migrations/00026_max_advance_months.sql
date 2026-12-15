-- +goose Up

-- How far ahead a guest may book: an arrival no later than this many months
-- from today at the inn. Additive with a default, so the live settings row keeps
-- every value the owner has saved and simply gains this one.
ALTER TABLE settings
  ADD COLUMN max_advance_months integer NOT NULL DEFAULT 6
    CHECK (max_advance_months >= 1);

COMMENT ON COLUMN settings.max_advance_months IS
  'Latest bookable arrival, in months from today. The picker stops offering arrivals beyond it and the availability query refuses them.';

-- +goose Down
ALTER TABLE settings DROP COLUMN max_advance_months;
