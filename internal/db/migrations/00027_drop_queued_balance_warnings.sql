-- +goose Up

-- 00025 withdrew the day-before balance email and the scan that queued it, but
-- left behind any copy of that email already waiting in the queue. Each one
-- would either fail every hour for good, the shipped template being gone, or,
-- where the owner had saved their own wording for it, render and send the very
-- message that was withdrawn. So they go too.
--
-- Only queued sends of that one template. The owner's saved wording for it, if
-- any, stays in email_templates: nothing reads it once these are gone, and it is
-- their text rather than ours to throw away.
--
-- A new migration rather than an edit to 00025, because a database that has
-- already applied 00025 would never run the edit.
DELETE FROM jobs
 WHERE kind = 'email.send'
   AND payload->>'template' = 'balance_warning';

-- +goose Down
-- Nothing to put back: these were messages nobody should receive.
SELECT 1;
