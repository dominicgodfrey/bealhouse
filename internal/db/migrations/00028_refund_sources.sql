-- +goose Up

-- Which payment a refund was taken from, and which refund request it belongs to.
--
-- Without the first, a second refund has no way to know how much is left on each
-- intent: allocation used to match earlier refunds by amount, so two equal
-- partial refunds looked like one and the second was never sent, and two
-- unequal ones asked the deposit's intent for more than it had left — which
-- Stripe refuses, and the job then retried hourly forever.
--
-- Without the second, a request that got halfway cannot tell its own finished
-- slices from another request's, so a retry would either repeat them or skip
-- them.
--
-- Both nullable: rows written before this migration have neither, and only
-- refunds ever carry them. Additive, so the binary before this one keeps
-- writing rows that are still valid.
ALTER TABLE payments
  ADD COLUMN refund_of text,
  ADD COLUMN refund_request text,
  ADD CONSTRAINT payments_refund_source_only_on_refunds
    CHECK (kind = 'refund' OR (refund_of IS NULL AND refund_request IS NULL));

COMMENT ON COLUMN payments.refund_of IS
  'For a refund, the PaymentIntent it was taken from. NULL on charges, and on refunds recorded before 00028.';
COMMENT ON COLUMN payments.refund_request IS
  'For a refund, the refund request (one queued job) it belongs to, so a retried request skips its own finished slices and nobody else''s.';

-- +goose Down
ALTER TABLE payments
  DROP CONSTRAINT payments_refund_source_only_on_refunds,
  DROP COLUMN refund_request,
  DROP COLUMN refund_of;
