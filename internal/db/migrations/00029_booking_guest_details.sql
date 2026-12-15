-- +goose Up

-- The name and telephone number a booking was made with (ADV-BOOK-3).
--
-- guests is one row per email address, and every booking under that address
-- updates it, which is right for the guest file and wrong for the stays already
-- pointing at it: whoever booked last under an address — a second person using
-- the same inbox, or anybody who knew it and held a free room for nothing —
-- became the name and the number on every one of them, confirmed stays
-- included. The owner rang that number about a late arrival, and the inn's own
-- emails greeted the guest by that name.
--
-- Nullable and additive: bookings made before this migration have neither and
-- read the guest's row as before, and the binary before this one keeps writing
-- valid rows. The email address stays on guests alone, since it is the row's
-- identity and cannot be changed by a later booking.
ALTER TABLE bookings
  ADD COLUMN guest_name text,
  ADD COLUMN guest_phone text;

COMMENT ON COLUMN bookings.guest_name IS
  'The name this booking was made with. NULL on bookings made before 00029, which read guests.name.';
COMMENT ON COLUMN bookings.guest_phone IS
  'The telephone number this booking was made with. NULL on bookings made before 00029, which read guests.phone.';

-- +goose Down
ALTER TABLE bookings
  DROP COLUMN guest_phone,
  DROP COLUMN guest_name;
