-- +goose Up

-- A season can raise the house's minimum stay and never lower it (decision
-- #20, and what the Rates screen tells the owner).
--
-- The generator took a season's own number whatever it was. A 1 typed into a
-- season under a house minimum of 2 sold single nights, and a season's own 2
-- went on selling two-night stays after the house minimum was raised to 3.
-- Otherwise unchanged from 00015. The nights already generated are corrected
-- by the next rebuild: any season or settings save, or the monthly job.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION generated_rate_calendar(p_from date, p_to date)
RETURNS TABLE (room_id bigint, night date, price_cents integer, min_stay integer) AS $$
  -- DISTINCT ON keeps the first row per (room, night) after ordering, so the
  -- highest-priority season covering that night wins. Ties go to the most
  -- recently created season, which is what an owner expects after adding an
  -- override on top of an existing range.
  --
  -- Nights no season covers get no row, and a room with no rate for a night is
  -- simply not sellable then. That is the correct failure: an unbookable night
  -- beats one sold at a guessed price.
  --
  -- The minimum stay is the season's own or the house's, whichever is longer;
  -- greatest() ignores the NULL of a season that leaves it to the house.
  SELECT DISTINCT ON (p.room_id, g.night::date)
    p.room_id,
    g.night::date,
    p.price_cents,
    greatest(s.min_stay, (SELECT default_min_stay FROM settings WHERE id))
  FROM generate_series(p_from, p_to, '1 day'::interval) AS g(night)
  JOIN rate_seasons s
    ON g.night::date BETWEEN s.starts_on AND s.ends_on
  JOIN rate_season_prices p
    ON p.season_id = s.id
  ORDER BY p.room_id, g.night::date, s.priority DESC, s.id DESC;
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION generated_rate_calendar(p_from date, p_to date)
RETURNS TABLE (room_id bigint, night date, price_cents integer, min_stay integer) AS $$
  -- DISTINCT ON keeps the first row per (room, night) after ordering, so the
  -- highest-priority season covering that night wins. Ties go to the most
  -- recently created season, which is what an owner expects after adding an
  -- override on top of an existing range.
  --
  -- Nights no season covers get no row, and a room with no rate for a night is
  -- simply not sellable then. That is the correct failure: an unbookable night
  -- beats one sold at a guessed price.
  SELECT DISTINCT ON (p.room_id, g.night::date)
    p.room_id,
    g.night::date,
    p.price_cents,
    coalesce(s.min_stay, (SELECT default_min_stay FROM settings WHERE id))
  FROM generate_series(p_from, p_to, '1 day'::interval) AS g(night)
  JOIN rate_seasons s
    ON g.night::date BETWEEN s.starts_on AND s.ends_on
  JOIN rate_season_prices p
    ON p.season_id = s.id
  ORDER BY p.room_id, g.night::date, s.priority DESC, s.id DESC;
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd
