#!/usr/bin/env bash
# Runs every money path against Stripe's TEST mode and prints a pass/fail
# table. deploy/README.md, "Testing payments against Stripe's test mode", says
# when and how.
#
# What it touches: Stripe in test mode, with the key you export, and a scratch
# database (bealhouse_stripetest) on this machine's Postgres that the test drops
# and rebuilds every run. Never the inn's database: DATABASE_URL is unset here
# and the test refuses any Postgres that is not on this machine. A live key
# stops it before anything is sent.
#
#   export STRIPE_SECRET_KEY=sk_test_...
#   scripts/stripe-test-mode.sh
#
# Optional: STRIPELIVE_ADDR (default 127.0.0.1:4243), where the test serves the
# webhook and the Stripe CLI forwards to; STRIPELIVE_ADMIN_URL (default
# postgres://bealhouse:bealhouse@localhost:5432/postgres?sslmode=disable), the
# local Postgres to build the scratch database in.
set -euo pipefail

cd "$(dirname "$0")/.."

key="${STRIPE_SECRET_KEY:-}"
case "$key" in
sk_test_* | rk_test_*) ;;
sk_live_* | rk_live_*)
	echo "Refusing to run: STRIPE_SECRET_KEY is a LIVE key. This charges cards; use the TEST secret key (sk_test_...)." >&2
	exit 1
	;;
*)
	echo "Export STRIPE_SECRET_KEY as a Stripe TEST secret key (sk_test_...) first." >&2
	exit 1
	;;
esac

if ! command -v stripe >/dev/null 2>&1; then
	echo "The Stripe CLI is not installed: https://docs.stripe.com/stripe-cli" >&2
	exit 1
fi

# The scratch database is built from scratch by the test, never from these.
unset DATABASE_URL TEST_DATABASE_URL

addr="${STRIPELIVE_ADDR:-127.0.0.1:4243}"
out="$(mktemp -d "${TMPDIR:-/tmp}/stripe-test-mode.XXXXXX")"
table="$out/table.txt"

# --api-key keeps the CLI on the same account and mode as the key the server
# uses, whatever `stripe login` last pointed it at.
whsec="$(stripe listen --api-key "$key" --print-secret)"
case "$whsec" in
whsec_*) ;;
*)
	echo "The Stripe CLI did not print a webhook secret: $whsec" >&2
	exit 1
	;;
esac

stripe listen --api-key "$key" --forward-to "http://$addr/webhooks/stripe" >"$out/listen.log" 2>&1 &
listen=$!
trap 'kill "$listen" 2>/dev/null || true' EXIT

for _ in $(seq 1 30); do
	grep -q "Ready" "$out/listen.log" && break
	if ! kill -0 "$listen" 2>/dev/null; then
		echo "stripe listen stopped:" >&2
		cat "$out/listen.log" >&2
		exit 1
	fi
	sleep 1
done
grep -q "Ready" "$out/listen.log" || {
	echo "stripe listen did not get ready in 30s:" >&2
	cat "$out/listen.log" >&2
	exit 1
}

echo "Running the money paths against Stripe test mode (a few minutes)..."
status=0
STRIPE_SECRET_KEY="$key" STRIPE_WEBHOOK_SECRET="$whsec" STRIPELIVE_ADDR="$addr" STRIPELIVE_TABLE="$table" \
	go test -tags stripelive -run '^TestStripeLive$' -count=1 -v -timeout 30m ./internal/httpx/ \
	>"$out/test.log" 2>&1 || status=$?

echo
if [ -s "$table" ]; then
	cat "$table"
else
	echo "The test stopped before it could print its table:"
	grep -E "^\s+stripe_live_test.go|^(--- )?FAIL|^ok|panic" "$out/test.log" | head -40
fi
echo
echo "Full log: $out/test.log    Stripe CLI log: $out/listen.log"
if [ "$status" -eq 0 ]; then
	echo "RESULT: PASS"
else
	echo "RESULT: FAIL (the log has each failure, under the path's name)"
fi
exit "$status"
