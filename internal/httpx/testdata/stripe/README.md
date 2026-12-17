Stripe's own object shapes, for the webhook chaos suite (`stripe_chaos_test.go`).

Each file is the fixture stripe-mock serves for that object, fetched unchanged
from `stripe/stripe-mock:v0.205.0` (Stripe's OpenAPI spec at 2026-08-26.dahlia,
the nearest published to the 2026-07-29.dahlia that stripe-go v86 pins):

    docker run -d -p 12111:12111 stripe/stripe-mock:v0.205.0
    curl -s localhost:12111/v1/payment_intents/pi_123 -u sk_test_x: > payment_intent.json
    curl -s localhost:12111/v1/refunds/re_123         -u sk_test_x: > refund.json
    curl -s localhost:12111/v1/charges/ch_123         -u sk_test_x: > charge.json
    curl -s localhost:12111/v1/events/evt_123         -u sk_test_x: > event.json

The suite starts every object from one of these and overwrites only the fields
a real payment would have set (ids, amounts, status, metadata, the card), so
what reaches the webhook carries every field Stripe sends, not only the five
the handler reads. Refresh them when the SDK's pinned API version moves.
