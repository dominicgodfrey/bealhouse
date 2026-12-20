-- +goose Up

-- A T-7 balance charge the processor accepted and has not settled (BD-1).
--
-- A card succeeds or fails on the call, but the Payment Element's automatic
-- methods can save a bank debit, which answers "processing" and settles days
-- later. Nothing was recorded for it, so the stay stayed in the 15-minute scan
-- for those days, and the charge's idempotency key ("balance:<code>") is only
-- honoured by the processor for about 24 hours. Once it lapsed, the next scan
-- would have started a second debit for the same balance.
--
-- The time the processor said "processing". DueBalances leaves such a stay
-- alone; the webhook settles it either way (the money recorded, or the
-- refusal flagged), and either one takes it out of the scan for good.
ALTER TABLE bookings ADD COLUMN balance_charge_settling_at timestamptz;

-- +goose Down
ALTER TABLE bookings DROP COLUMN IF EXISTS balance_charge_settling_at;
