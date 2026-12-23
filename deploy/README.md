# Deploying Beal House

One binary, one Postgres, Caddy in front (decision #2: Hetzner CX23, Falkenstein).
Nothing here is containerised — `docker-compose.yml` is the local database only.

Files in this directory:

| File | Goes to | What it is |
|---|---|---|
| `bealhouse.service` | `/etc/systemd/system/` | the binary as a service, hardened |
| `Caddyfile` | `/etc/caddy/` | TLS, the www redirect, the reverse proxy |
| `deploy.sh` | stays here | build → ship → migrate → swap → verify → roll back |
| `backup.sh` | `/usr/local/share/bealhouse/` | nightly dump **and** photographs |
| `restore.sh` | `/usr/local/share/bealhouse/` | verify, drill, restore |
| `bealhouse-backup.{service,timer}` | `/etc/systemd/system/` | 04:00 nightly |
| `bealhouse-verify.{service,timer}` | `/etc/systemd/system/` | Sunday 05:30, the restore drill |

---

## Provisioning, once

**Debian 12, or an Ubuntu LTS.** The live box is **Ubuntu 26.04 LTS** — Hetzner's
picker had it selected at creation, and an LTS supported to 2031 was a better
answer than rebuilding — so substitute the release codename (`resolute`; `noble`
for 24.04) for `bookworm` in the PostgreSQL source below. Everything else is
identical. Everything here is root, over ssh, and the box needs no domain yet —
nothing until the Caddy step cares.

If the provider's console does not offer the CX line where the box is wanted,
take the **AMD equivalent** at the same memory rather than dropping a size —
decision #2 rests on the 4 GB, not on the processor, because the image pipeline
is what a smaller box fails on.

**Attach the ssh key when the server is created**, in the provider's console
rather than afterwards. That writes it to root's `authorized_keys` on first boot
and leaves password authentication off; adding it later means a window with a
root password answering on the public internet.

### The clock

`internal/civil` resolves in America/New_York and the backup timer fires on
local time, so a box left on UTC dumps at the wrong hour and disagrees with the
inn about which day it is.

```bash
timedatectl set-timezone America/New_York
```

### Base packages, and security updates

```bash
apt update && apt -y full-upgrade && apt install -y curl ca-certificates gnupg unattended-upgrades
```

Unattended upgrades are safe here because the service was written for them:
`bealhouse.service` says `Wants=postgresql.service` and not `Requires=`, and the
binary is built to survive a database it cannot reach. A Postgres restart for a
security patch is a couple of seconds of `"db":"down"` on `/api/health`, not an
outage — which is the same property the health endpoint exists to report.

### Swap

The CX23 ships with none, and 4 GB with an image pipeline decoding 4000px phone
photographs is where the OOM killer picks something. On this box the something
it picks would be Postgres.

```bash
fallocate -l 2G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile && echo '/swapfile none swap sw 0 0' >> /etc/fstab
```

### Firewall

Three ports in. Postgres binds to loopback by default and must stay there —
`DATABASE_URL` carries `sslmode=disable`, which is only defensible while the
connection never leaves the machine.

```bash
apt install -y ufw && ufw allow 22/tcp && ufw allow 80/tcp && ufw allow 443/tcp && ufw --force enable
```

### PostgreSQL 17, from PGDG

**Not `apt install postgresql`,** which on Debian 12 is PostgreSQL 15 and on
Ubuntu 26.04 is 18 — either side of what this project is developed and tested
against.
`docker-compose.yml` and both CI jobs pin `postgres:17-alpine`, and the whole
architecture is a bet on Postgres behaviour: the exclusion constraint,
`pg_advisory_xact_lock`, range types, `now()` meaning the transaction's start,
`SKIP LOCKED` in the jobs runner. All of those are stable well before 15, so 15
would very probably be fine — but "probably fine" is a strange thing to say
about the layer that prevents double-booking, and closing the gap costs one apt
source.

```bash
install -d /usr/share/postgresql-common/pgdg && curl -o /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc --fail https://www.postgresql.org/media/keys/ACCC4CF8.asc
```

```bash
echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt bookworm-pgdg main" > /etc/apt/sources.list.d/pgdg.list && apt update && apt install -y postgresql-17
```

### Caddy, from Caddy

**Not `apt install caddy` either.** Debian 12 does carry a `caddy` package and
it is **2.6.2**, from late 2022. For the process terminating TLS on the public
internet, take the current stable from the repository Caddy itself documents.

```bash
apt install -y debian-keyring debian-archive-keyring apt-transport-https && curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg && curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list && apt update && apt install -y caddy
```

The package starts Caddy immediately, serving its own default page on port 80
until the Caddyfile below replaces it. That page is a useful sign the box is
reachable before there is anything else to ask for.

### The service account, the database, the directories

**Two different things are called `bealhouse` here and they are unrelated**: a
Unix system account the binary runs as, and a Postgres role. Same name on
purpose, no connection between them.

```bash
adduser --system --group --home /var/lib/bealhouse bealhouse
```

```bash
sudo -u postgres createuser --createdb bealhouse
sudo -u postgres createdb --owner bealhouse bealhouse
sudo -u postgres psql -c "ALTER USER bealhouse WITH PASSWORD '<a long random one>'"
```

`--createdb` is for the restore drill, which builds a scratch database as this
role and drops it again. It is the one privilege beyond its own database the
role has; the first drill on the live box failed for want of it.

Keep that password; it goes into `DATABASE_URL` below.

`btree_gist` is what the exclusion constraint that prevents double-booking is
built on. The first migration creates the extension and needs a superuser to do
it, which is why it is here and not in the migration path:

```bash
sudo -u postgres psql -d bealhouse -c 'CREATE EXTENSION IF NOT EXISTS btree_gist'
```

```bash
install -d -o bealhouse -g bealhouse /var/lib/bealhouse/media
install -d -o bealhouse -g bealhouse -m 0700 /var/backups/bealhouse
install -d -o root -g root -m 0755 /usr/local/share/bealhouse
install -d -o root -g root -m 0750 /etc/bealhouse
```

### The deploy account

`deploy.sh` connects as `$BEAL_HOST` and runs `sudo` over a **non-interactive**
ssh, so the account it uses needs passwordless sudo — a password prompt there is
a hang with no output and nothing in any log.

```bash
adduser --disabled-password --gecos "" inn
adduser inn systemd-journal
install -d -m 700 -o inn -g inn /home/inn/.ssh
cp /root/.ssh/authorized_keys /home/inn/.ssh/ && chown inn:inn /home/inn/.ssh/authorized_keys
```

```bash
echo 'inn ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/inn && chmod 440 /etc/sudoers.d/inn && visudo -c
```

The `systemd-journal` group is what lets this account read the service's log.
Without it `journalctl -u bealhouse` answers "No entries", which reads as a
quiet log; `sudo journalctl` works either way.

Deploying as `root@` instead works and skips this entirely. The trade is that
every deploy is then a root session, where this way the account with passwordless
sudo is one that exists only to deploy.

### Before moving on

```bash
psql -h 127.0.0.1 -U bealhouse -d bealhouse -c 'SELECT version()'
ss -ltnp | grep 5432
```

PostgreSQL 17.x, and 5432 bound to `127.0.0.1` — never `0.0.0.0`. It is the
default and it is worth seeing rather than assuming, for the `sslmode=disable`
reason above.

```bash
ssh inn@<the box> 'sudo systemctl is-active caddy && timedatectl | head -3'
```

`active`, `America/New_York`, and no prompt for anything.

### `/etc/bealhouse/env`

Root-owned, `chmod 0600`. systemd reads it before dropping privileges, so the
service user never needs to. Everything in `.env.example` applies; these are the
lines that are specific to being deployed:

```ini
ADDR=127.0.0.1:8080
ENV=production

# Not optional behind Caddy. Caddy appends to X-Forwarded-For rather than
# replacing it, and the app only believes the header when this says a proxy
# exists. Unset, every guest shares one rate-limit bucket and the booking limit
# looks like a mysterious 429 under normal traffic.
BEHIND_PROXY=true

DATABASE_URL=postgres://bealhouse:<password>@127.0.0.1:5432/bealhouse?sslmode=disable
# The staging address during the cutover period; the canonical and every
# og:url are built on it, so it changes at the DNS cutover and not before.
SITE_URL=https://new.thebealhouse.com

# In neither the binary nor pg_dump. Under /var/lib so a deploy does not
# overwrite it and backup.sh does reach it (decision #16).
MEDIA_DIR=/var/lib/bealhouse/media

# No default and it must not get one: generated at boot, every outstanding
# manage-booking link dies on each restart; compiled in, anyone with the source
# can cancel any guest's stay. `openssl rand -base64 32`. Treat as permanent.
BOOKING_LINK_SECRET=

# Sandbox keys on the staging box; the live set goes in at the cutover, with the
# webhook endpoint re-registered on the final domain. Until both Stripe keys are
# set the endpoints that move money refuse and everything else works.
STRIPE_SECRET_KEY=
STRIPE_WEBHOOK_SECRET=
STRIPE_PUBLISHABLE_KEY=
RESEND_API_KEY=
EMAIL_FROM=
# Optional: where guests' replies go. Empty means info@thebealhouse.com, the
# address the site publishes. Without RESEND_API_KEY and EMAIL_FROM, mail is
# held in the queue (ENV=production) and goes out once they are set.
EMAIL_REPLY_TO=
OWNER_EMAIL=
```

`STRIPE_FAKE` must never appear in this file. The binary refuses to start with it
set unless no Stripe variable is configured *and* `ENV` is dev, but the reason it
is checked at all is that `ENV` defaults to dev — an unconfigured production
deploy would otherwise look exactly like a laptop.

**Outside dev the binary also refuses to start** with a `BOOKING_LINK_SECRET`
shorter than 32 bytes, a `SITE_URL` that is missing or not `https://`, or a
secret and publishable Stripe key from different modes (`sk_test_` beside
`pk_live_`). All the reasons come out in one `fatal` line in the journal, and
`deploy.sh` rolls back to the previous binary when health does not come up.
Test-mode keys are allowed, since staging runs on them, and logged at error
level on every start until the live set goes in. Check the secret's length
before the first deploy that carries this:

```bash
sudo awk -F= '/^BOOKING_LINK_SECRET=/ { print length(substr($0, index($0, "=") + 1)) }' /etc/bealhouse/env
```

### The Caddyfile

```bash
cp deploy/Caddyfile /etc/caddy/Caddyfile
# new.thebealhouse.com while staging; thebealhouse.com from the swap on
printf 'BEAL_DOMAIN=new.thebealhouse.com\nBEAL_ADMIN_EMAIL=info@thebealhouse.com\n' > /etc/default/caddy
install -d /etc/systemd/system/caddy.service.d
printf '[Service]\nEnvironmentFile=/etc/default/caddy\nLogsDirectory=caddy\n' > /etc/systemd/system/caddy.service.d/env.conf
systemctl daemon-reload
bash -c 'set -a; . /etc/default/caddy; caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile'
systemctl restart caddy
```

The domain is the owner's, so it is read from the environment rather than
committed here — which is also why `caddy validate` is run with
`/etc/default/caddy` loaded: bare, it has no `BEAL_ADMIN_EMAIL` and stops at
the `email` line. The drop-in is what makes that work for the service: **the
packaged unit does not read `/etc/default/caddy` on its own**, and without `LogsDirectory`
the unit's sandbox refuses to open the log file the Caddyfile names. Both
were found on the live box.

**During the staging period the `www.` block is commented out** in the copy
on the box, because `www.new.thebealhouse.com` has no record and Caddy would
otherwise ask Let's Encrypt for it forever. Reinstalling `deploy/Caddyfile` at
cutover restores it.

**The access log redacts two query parameters**, through the `format filter`
block: `t`, which is the signed manage-booking link and enough to cancel a
stay for thirty days after checkout, and `payment_intent_client_secret`, which
Stripe appends to the return URL. It also drops the `Referer` header, which
carries both a second time on every request the manage and payment pages
make. Everything else about the request is logged as before. When the
Caddyfile on the box is edited by hand, keep that block.

### The units

```bash
cp deploy/bealhouse.service \
   deploy/bealhouse-backup.service deploy/bealhouse-backup.timer \
   deploy/bealhouse-verify.service deploy/bealhouse-verify.timer \
   /etc/systemd/system/
install -m 0755 deploy/backup.sh deploy/restore.sh /usr/local/share/bealhouse/
systemctl daemon-reload
systemctl enable --now bealhouse bealhouse-backup.timer bealhouse-verify.timer
systemctl list-timers bealhouse-backup.timer bealhouse-verify.timer
```

The second line is the check. A timer that is *enabled* but shows no next
trigger is one that was enabled without `--now` and will not fire until the
next boot — which is how the live box sat for a day with the nightly backup
never having run.

### The seed, once

Reference data the owner then edits. **Not** run by `deploy.sh`: re-running it
over a live database is not something a deploy should be able to do by accident.
All four files are re-runnable.

**The order is not decoration and neither is what is missing from it.**
`rooms.sql` describes the seven rooms as facts — occupancy, beds, views — and
deliberately leaves every description as the literal string
`PLACEHOLDER`, so that one reaching the live site is unmistakable rather than
plausible. `content.sql` is what clears them: the owner's own sentences,
transcribed from the inn's current site, and with them the amenities and the
prose on six pages. **Run rooms and stop, and seven room pages say
"PLACEHOLDER: final copy to be supplied by the owner." to the public internet.**

```bash
cd /path/to/checkout
sudo -u postgres psql -d bealhouse -v ON_ERROR_STOP=1 -f internal/db/seed/rooms.sql
sudo -u postgres psql -d bealhouse -v ON_ERROR_STOP=1 -f internal/db/seed/content.sql
sudo -u postgres psql -d bealhouse -v ON_ERROR_STOP=1 -f internal/db/seed/attractions.sql
sudo -u postgres psql -d bealhouse -v ON_ERROR_STOP=1 -f internal/db/seed/rates.sql
```

Then check that none of it stayed behind, which is one query and is worth the
ten seconds:

```bash
sudo -u postgres psql -d bealhouse -c "SELECT slug FROM rooms WHERE description LIKE 'PLACEHOLDER%'"
```

**`internal/db/seed/menu-mock.sql` is not in that list and must not be run on
this box.** It is invented food, written to exercise the menu editor, and it is
the only seeded content that is nobody's real words. A restaurant page with no
menu correctly says the menu is not up and to ring the inn; a restaurant page
with five invented dishes on it is a lie that stays up until somebody remembers.

`rates.sql` is the one seed whose numbers charge a card — the inn's real grid, a
Standard season and a Fall season per year through 2030, as the owner confirmed
them. Reading it once on the console is the first item in
[OWNER-SETUP.md](../OWNER-SETUP.md), and the only item there that can charge
somebody the wrong amount.

### The photographs, once — already done

**No seed carries a photograph**, and the console is the only route for one
from here on. The thirty that were on the development machine — five rooms and
five pages, every picture the inn's old site had plus three it had added since
— were carried to the live box on 2026-09-09 by hand: a tarball of their
`MEDIA_DIR` files unpacked into `/var/lib/bealhouse/media` and `chown`ed to
`bealhouse`, then thirty `INSERT ... SELECT id FROM rooms WHERE slug = ...`
rows guarded by `NOT EXISTS`. Keyed on slug, not id, because the two databases
were seeded separately and nothing guarantees their ids agree. That is a
one-time move and not a procedure: a photograph added in the console lands in
both places itself, and the nightly backup carries both from there.

Three things bit on the way and are worth knowing before the next hand-run
change on the box, from this Windows machine:

- **Windows ssh drops unescaped double quotes** before bash sees them, and
  PowerShell has its own ideas about the escaped ones. A `psql -c "..."` sent
  as a one-line remote command arrives as loose words. **Open a shell on the
  box and type it there**; one-liners are for commands with no quoting in them.
- **`$LOCALAPPDATA` is not a PowerShell variable** (`$env:LOCALAPPDATA` is), so
  a path built on it is silently a path from the root of the drive. Use a plain
  path in an `scp`.
- **`postgres` cannot read `/home/inn`**, so `sudo -u postgres psql -f
  ~/file.sql` is "Permission denied" from psql. Feed it on standard input
  instead: `sudo -u postgres psql -d bealhouse -1 < ~/file.sql`.

### The first phone

There is no password anywhere (decision #15), and `bealhouse enroll` proving
shell access to this server is the only way in when no phone is enrolled. Every
enrollment after the first can be minted from an already-signed-in console.

```bash
sudo systemd-run --pipe --wait --collect --quiet --property=User=bealhouse --property=EnvironmentFile=/etc/bealhouse/env /usr/local/bin/bealhouse enroll "Owner's iPhone"
```

Through `systemd-run` with the environment file, the same way `deploy.sh` runs
a migration, and not `env $(cat /etc/bealhouse/env)`: that form expands every
secret onto the command line, where `ps` shows it to any process on the box for
as long as the command runs and the shell's history keeps it afterwards.

The token is printed and never logged, and it travels in the URL **fragment** —
not sent to the server, not in an access log, not in a Referer.

### The passkeys, before the DNS cutover

A passkey belongs to the domain it was registered under (its RP ID), for good.
By default that is `SITE_URL`'s host, so every phone enrolled during staging
holds a passkey for `new.thebealhouse.com`, and **none of them will sign in
once `SITE_URL` is `https://thebealhouse.com`**. `WEBAUTHN_RP_ID` fixes that
ahead of time: a page on `new.thebealhouse.com` may register a passkey for the
domain above it, and that passkey works on the bare domain afterwards. Only
the site's own origin can complete a sign-in either way; the setting widens
what a passkey is scoped to, not who can use it.

Any time before the swap:

1. Add `WEBAUTHN_RP_ID=thebealhouse.com` to `/etc/bealhouse/env` and
   `sudo systemctl restart bealhouse`. The journal's "admin console enabled"
   line shows `rp_id` as `thebealhouse.com`. **From here the old passkeys no
   longer sign in**, but a phone that is already signed in stays signed in —
   a session is a cookie, not a passkey. So do this while both phones are.
2. On each phone, in the console: Account → Add a phone → Copy, then paste
   the link into the browser **on that same phone** and confirm with Face ID.
   That registers a second passkey on it, scoped to `thebealhouse.com`, and
   signs the phone in with it. A phone that is not signed in gets its link
   from `bealhouse enroll`, as under *The first phone*.
3. Check it: sign out on one phone and sign back in. The prompt should offer
   the new passkey.

At the swap, `SITE_URL=https://thebealhouse.com`. `WEBAUTHN_RP_ID` can stay or
go; empty, it is `SITE_URL`'s host, which is now the same domain. The cookie
from `new.thebealhouse.com` does not carry over, so each phone signs in once
on `https://thebealhouse.com/admin` with the new passkey. Then revoke the old
staging passkeys under Account, turn notifications on again from the bare
domain (a push subscription belongs to the origin that made it), and add the
home-screen app again from there. The subscriptions made on
`new.thebealhouse.com` keep working after the swap, so each phone would then get
everything twice: once both phones have turned notifications on at the new
address, drop the old ones.

```sql
DELETE FROM push_subscriptions WHERE created_at < '<time of the swap>';
```

Taking the line back out of the env file before the swap brings the old
passkeys back and strands the new ones, so it is safe to try.

---

## Deploying

From a checkout, on any machine with ssh and the Go and Node toolchains:

```bash
BEAL_HOST=inn@203.0.113.10 ./deploy/deploy.sh
```

It builds the SPA before the binary (the bundle is embedded — the other order
ships yesterday's front end inside today's server and nothing says so),
cross-compiles static for linux/amd64, copies one file, runs `bealhouse migrate
up` **with the new binary before installing it**, swaps atomically, restarts,
and rolls back to the previous binary if health does not come up.

Two consequences of that order worth knowing:

- A failed migration leaves the old binary serving guests, which is the point.
- The old binary runs against the new schema for a second or two. Migrations
  should therefore be additive: add a column and backfill in one deploy, start
  requiring it in the next.

A rollback restores the binary and **not** the database. The script says so when
it happens. That is why, when the new binary has migrations the database has not
seen, the script runs `bealhouse-backup.service` first and waits for it; a
failed backup stops the deploy before anything has changed.

**Which commit is live** is in `/api/health` as `"revision"`, stamped into the
binary at build time (`-dirty` if the tree had uncommitted changes). The health
check after the restart waits for that exact revision, so an answer from the
old process does not pass for the new one. Each deploy also appends a line —
time, revision, `live` or `rolled-back` — to
`/usr/local/share/bealhouse/deploys.log` on the box. The Caddyfile, units and
scripts are still copied by hand and are not covered by it.

---

## Testing payments against Stripe's test mode

Before the live keys go in, and after any change to `internal/payments`,
`internal/gateway` or the webhook, run every money path against Stripe's own
test mode from a laptop. `scripts/stripe-test-mode.sh` books, pays with
Stripe's test cards (success, 3-D Secure, declined, insufficient funds,
authentication needed at T-7, a refund that fails), cancels and refunds, lets
the Stripe CLI deliver the real webhooks, then delivers every one again out of
order. It checks that each booking ends where it should, that the ledger
matches what Stripe holds, that nobody got a second confirmation or receipt,
and that no two stays share a room, and prints a PASS/FAIL table.

It uses **test keys only** (a live key is refused before anything is sent) and a
scratch database, `bealhouse_stripetest`, that it drops and rebuilds on the
laptop's own Postgres. It never touches the inn's database or the server.

1. Install the Stripe CLI: `brew install stripe/stripe-cli/stripe` on a Mac,
   or see <https://docs.stripe.com/stripe-cli>.
2. `stripe login`, and pick the Beal House account. Best is a separate sandbox
   just for this, so the staging site's webhook does not also receive these
   test events (it ignores them, but its log will mention them).
3. Local Postgres up, as for development: `docker compose up -d postgres`.
4. In the dashboard, with that sandbox selected: Developers → API keys → copy
   the **secret** key (`sk_test_…`). Then:

   ```bash
   export STRIPE_SECRET_KEY=sk_test_...
   scripts/stripe-test-mode.sh
   ```

   On Windows, from Git Bash or WSL.

It takes a few minutes and ends with the table and `RESULT: PASS` or
`RESULT: FAIL`; the full log's path is printed under it. Two rows say more than
pass or fail: the **MOTO** row (the console's "take a card over the phone"),
which shows whatever Stripe answered if it refused, and the last `INFO` line,
which shows the API version the events came in on.

The same paths, with every delivery order and duplicate, run on every push
without Stripe (`internal/httpx/stripe_chaos_test.go`), and every request the
gateway sends is checked against Stripe's published API by the `stripemock` job
in CI.

---

## Backups, and actually restoring one

`pg_dump` does not contain `MEDIA_DIR`. The database holds the photographs'
paths and the disk holds their bytes, so a backup scheme can be healthy on both
halves separately and still restore to a site of broken images with nothing in
any log to say so. `backup.sh` writes both under one timestamp and `restore.sh`
checks the pair.

Off-box copies go wherever rclone can address — set `BACKUP_REMOTE` in
`/etc/bealhouse/backup.env`. A provider snapshot is not a substitute and is not
a tested restore.

`rclone` is not in the provisioning list above, because until a destination is
chosen there is nothing for it to talk to:

```bash
apt install -y rclone
sudo -u bealhouse rclone config      # writes ~bealhouse/.config/rclone
```

**Make the remote an rclone `crypt` remote** layered over the bucket, not the
bucket itself. Every set holds every guest's name, email and phone, and a
plain copy puts them in clear on somebody else's disk. Where the crypt
password lives (a password manager the owner can reach, not only this box) is
the decision to make when the destination is chosen: a key that exists only
on the server is lost with the server, which is the one case the off-box copy
is for. A key that cannot delete, or object lock, keeps a compromised box from
taking the copies with it.

**Sets are private to the service account.** The backup unit runs with
`UMask=0077`, so each new set is 0700/0600. A box provisioned before that line
has a 0755 top directory and older sets that are world-readable until they age
out; tighten it once:

```bash
sudo chmod 0700 /var/backups/bealhouse
```

Do both, or neither. `backup.sh` runs under `set -e`, so a `BACKUP_REMOTE` set
with no `rclone` installed makes the nightly unit fail *after* it has written a
perfectly good local set — which reads like a broken backup and is really a
missing package.

**The drill runs itself**, from `bealhouse-verify.timer` every Sunday at 05:30 —
after Sunday's backup has finished, on the set it just wrote. It restores into a
scratch database and a temporary directory, checks every photo row against a
real file, and throws both away, so it touches nothing live.

It is a **systemd timer and not a job on the application's runner**, which is
where an earlier draft of ARCHITECTURE.md put it, for three reasons. The drill
needs `CREATE DATABASE`, `pg_restore` and a writable scratch directory, and
granting those to the process serving the public internet is strictly worse than
a oneshot unit that has them for four minutes a week. It runs for minutes, where
the jobs runner exists for work that belongs to a transaction. And the backup it
proves is already a timer, so a drill on a different mechanism is the surprising
arrangement rather than the consistent one.

```bash
# Did last Sunday's drill pass?
systemctl status bealhouse-verify.service --no-pager
systemctl list-timers bealhouse-\* --no-pager

# Run one now, against the newest set. This is exactly what the timer runs.
sudo systemctl start --wait bealhouse-verify.service

# Or against a particular set, as the service user with the service's settings.
sudo systemd-run --pipe --wait --collect --property=User=bealhouse --property=EnvironmentFile=/etc/bealhouse/env /usr/local/share/bealhouse/restore.sh drill /var/backups/bealhouse/20260807T040000Z

# The same integrity check against what is live right now.
sudo systemd-run --pipe --wait --collect --property=User=bealhouse --property=EnvironmentFile=/etc/bealhouse/env /usr/local/share/bealhouse/restore.sh verify

# The bad morning. Stops the service, replaces the database and MEDIA_DIR,
# re-checks, and leaves the service stopped until the reconciling below is
# done. Refuses without --yes. As root, because it stops the unit.
sudo systemd-run --pipe --wait --collect --property=EnvironmentFile=/etc/bealhouse/env /usr/local/share/bealhouse/restore.sh restore /var/backups/bealhouse/20260807T040000Z --yes
```

Every one of these needs `DATABASE_URL` and `MEDIA_DIR`, which live only in the
root-only `/etc/bealhouse/env`, so the script run bare stops at "set
DATABASE_URL". `systemd-run` reads that file the way the units do; sourcing it
into a shell instead breaks on an unquoted value with spaces or `<`, such as
`EMAIL_FROM` in display form.

A restore throws away everything written since the set was taken — bookings,
payments, refunds, queued emails — while the money behind them stays moved at
Stripe. List what would be lost first, with the set's `taken_at` (Postgres
reads it as a time), and put each row right by hand afterwards against the
Stripe dashboard:

```sql
SELECT code, status, created_at, updated_at FROM bookings WHERE updated_at >= '<taken_at>' ORDER BY updated_at;
SELECT b.code, p.kind, p.amount_cents, p.status, p.stripe_id, p.created_at
FROM payments p JOIN bookings b ON b.id = p.booking_id WHERE p.created_at >= '<taken_at>' ORDER BY p.created_at;
```

Then start the binary that matches the set: a set taken before a migration
needs the binary from before it. `deploy.sh` keeps one previous binary, so
after a second deploy that one is gone unless it was copied aside.

**Take a set of the database as it is before restoring over it**, with the
service stopped, unless the database cannot be read at all. It is the only copy
of what the restore throws away, and rows can be put back from it:

```bash
sudo systemctl stop bealhouse
sudo systemctl start --wait bealhouse-backup.service
```

**When the ledger is short of what Stripe has taken, hold the noon charge
before starting the service.** It would ask again for a balance the restore
forgot, and Stripe treats that as a new charge once a day has passed. Payments
of the last three days come back by themselves within a minute of starting: the
site reads them from Stripe. An older one comes back by pressing Resend on its
`payment_intent.succeeded` event in the Stripe dashboard (up to 15 days after
it happened), which is safe to repeat. Either way the booking has to be there:
one made since the set is named in the log ("names a booking that does not
exist"), and its payment arrives once it is typed in again and given its old
code. A refund or a cancellation does not come back and has to be written in by
hand.

```sql
UPDATE jobs SET run_at = now() + interval '7 days' WHERE kind = 'balance.charge';
-- and once every payment is back:
UPDATE jobs SET run_at = now() WHERE kind = 'balance.charge';
```

**On a new server the restore comes before the first deploy.** Provision as
above, copy the set into `/var/backups/bealhouse` (owned by `bealhouse`), run
`restore.sh restore`, then `deploy.sh`. The other way round the deploy stops:
it takes a backup before migrating, and an empty database is refused as one.

**A failed drill is a failed unit and nothing else** — it is in the journal and
in `systemctl list-units --failed`, and nobody is told. That is the honest state
of it: the drill answers the question, and reading the answer is still a person's
job until something watches the box from outside (see below). It is a far better
place to be than a backup nobody has ever restored, and it is not the same as
being alerted.

---

## Still to do at launch

- **Sentry** — **the wiring is built**; what is left is a project and its DSN in
  `/etc/bealhouse/env` as `SENTRY_DSN`. It is an `slog` handler, so it reports
  what is already reported and there was no audit of call sites; `ENV` becomes
  the Sentry environment, and only Error and above are sent, because WARN here
  is how the binary says "no Stripe key". Empty means the journal on this box is
  the only copy.
- **Uptime monitoring** — something outside this box asking for
  `/api/health`. Note that it answers **200 with `"db":"down"`** rather than
  failing, so the check has to read the field; `deploy.sh` does the same. This
  is also what would turn a failed restore drill from a line in the journal into
  something somebody hears about.
- **DNS cutover**, Search Console (`/sitemap.xml` is live and generated), and
  the Google Business Profile. `SITE_URL` in the env file and `BEAL_DOMAIN` in
  `/etc/default/caddy` change in the same breath as the A records.
- **Stripe live keys.** The verification matrix in ARCHITECTURE.md was run in
  full against a sandbox on 2026-09-09 and the box runs on sandbox keys. Swap
  the three keys for the live set, register the webhook on the final domain for
  the events below, and run one success and one decline against it.
  <!-- webhook events -->
  - `payment_intent.succeeded`
  - `payment_intent.payment_failed`
  - `payment_intent.canceled`
  - `refund.created`
  - `refund.updated`
  - `refund.failed`
  <!-- /webhook events -->

  The sandbox endpoint wants the same list, if it lists events rather than
  taking all of them. **The site does not depend on the endpoint alone**: every
  minute it reads the same events from Stripe for the last three days and
  records any the webhook did not bring, so one missing from the endpoint, or an
  endpoint that is down or wrong, costs a minute and not a guest's room. That is
  the net and not the plan. A wrong signing secret shows as "rejected an
  unverified webhook delivery" at error level, in the journal and in Sentry; a
  restricted API key needs read access to Events.
- ~~Resend DNS~~ — done: DKIM at `resend._domainkey` and the `send.` subdomain
  at Resend (decision #17, revised). DMARC is `p=none`; tighten it once a few
  weeks of real mail have gone out clean.
- **The two timers, started.** On 2026-09-09 the box had
  `bealhouse-backup.timer` and `bealhouse-verify.timer` *enabled* and
  *inactive* — enabled without `--now` and no reboot since — so the nightly
  backup had never fired and the one set on disk predated the photographs.
  `systemctl list-timers` after provisioning is the check; an enabled timer
  with no next trigger is one that will not run until the next boot.
- **An off-box copy of the backups.** The nightly set and the weekly drill both
  live on the same disk as the database they protect, which covers a bad
  migration and a deleted row and does not cover losing the box. That needs a
  destination somebody has to choose and pay for — see `BACKUP_REMOTE` above.
