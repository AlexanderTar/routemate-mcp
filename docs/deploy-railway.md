# Deploying RouteMate to Railway

A hosted RouteMate is one Railway service built from this repo's `Dockerfile`
(distroless, non-root), one replica, with a volume at `/data` holding the
SQLite database and its daily snapshots. Railway's healthcheck hits `/healthz`
only; `/readyz` is the operator's probe (the store is migrated and the journey
backend answers). Below, `<your-domain>` is the public host: the public base is
`https://<your-domain>` and the connector is `https://<your-domain>/mcp`. The
first deploy serves the service's Railway URL instead (§2, §4 and §5) and
switches to the domain at §6.

To run RouteMate for yourself only, you do not need any of this: see
[Self-host](../README.md#self-host) in the README.

## 0. Ground rules (Railway traps)

- Check which account the CLI is using before you change anything:
  `railway whoami`. To work with a token without touching your global login,
  load your Railway token as `RAILWAY_API_TOKEN` for each command, with
  `RAILWAY_TOKEN` unset.
- The server listens on `$PORT`. Railway injects `PORT` at runtime; the
  image defaults to `8080` for local runs. Never hard-code a port in the
  service settings.
- Volumes mount at runtime only, never at build. Railway mounts volumes
  root-owned, so the image's non-root user cannot write them: the service
  sets `RAILWAY_RUN_UID=0` (§4), which runs the container as root,
  still distroless with no shell. The database itself arrives via the
  volume, with `ROUTEMATE_DB=/data/routemate.db` as a service variable.
- A service with a volume stays on one replica. Do not scale up: a second
  replica would get its own empty database and its own in-memory sign-in
  and budget state.
- `railway.json` carries the Dockerfile builder, the `/healthz`
  healthcheck, the restart policy, the EU West region
  (`europe-west4-drams3a`), one replica, and the required `/data` mount
  (a deploy without the volume is refused). Config-as-code is deprecated by
  Railway and keeps working for existing files until 2027-01-01; the
  dashboard stays the source of truth, so confirm region and replicas there
  too.

## 1. Prerequisites

1. A Railway account and token.
2. A TfL API key from the [TfL API portal](https://api-portal.tfl.gov.uk/).
   A hosted service shares one key between all its users, so ask TfL
   (`developers@tfl.gov.uk`) to confirm that and to raise the quota. The
   server's global limiter stays at 450 upstream calls a minute.
3. A Stripe account in live mode with Managed Payments set up, and a monthly
   and a yearly GBP price (found by lookup key `routemate_monthly` /
   `routemate_yearly`, or by explicit price ids, see §4).
4. A domain, a Firebase project for sign-in, and a Resend account for email.
   [sign-in.md](sign-in.md) covers Apple and Google.

The hosted pages name the operator of `routemate.city` in the footer, the
privacy policy, and the terms. Replace them with your own details
(`internal/hosted/pages.go` and `internal/hosted/templates/`) before you offer
a service to other people.

## 2. Create the project and service

1. Create the project and the service from this repo in the **EU West**
   region (Amsterdam, nearest to London). One service only.
2. Confirm the service builds from the `Dockerfile` (`railway.json` sets
   `builder: DOCKERFILE`), the healthcheck path is `/healthz`, the region
   is EU West and the replica count is 1 (both pinned in `railway.json`;
   confirm them on the dashboard too).
3. First deploys serve the default Railway URL (`https://<service>.up.railway.app`)
   with its callbacks registered (§7); the public launch waits for §6.
   The contact addresses stay at the sender's domain regardless: once
   `ROUTEMATE_RESEND_FROM` is set, the pages read `support@` and
   `privacy@` at that domain even on the Railway URL.

## 3. Volume (through the API, not the image)

1. Create the volume and attach it at `/data`:
   `railway volume add --service <service> --mount-path /data`
   (see `railway volume --help` for the exact flags). The mounted volume
   is root-owned, so the service additionally sets `RAILWAY_RUN_UID=0`
   (§4) to run as root; without it the boot fails opening the database.
2. The database file is `/data/routemate.db`; snapshots land in
   `/data/snapshots/` with 7-day retention. To restore, copy the chosen
   snapshot over `routemate.db` while the service is stopped
   (`railway volume files` manages files on the volume; see its `--help`).
3. Never bake the database into the image: `.dockerignore` excludes
   `*.db`.

## 4. Service variables

Set every variable with `railway variable set` (service and environment
selected or linked first). Values are secrets: pass the key file and other
long values through stdin
(`railway variable set ROUTEMATE_APPLE_KEY --stdin < AuthKey_<key-id>.p8`)
so they never land in shell history.

| Variable | Value |
|---|---|
| `RAILWAY_RUN_UID` | `0`: run as root so the root-owned `/data` volume is writable (the image is distroless with no shell, so there is no shell to escape to). |
| `PORT` | Leave to Railway (it injects it); the image defaults to `8080`. |
| `ROUTEMATE_DB` | `/data/routemate.db` |
| `ROUTEMATE_BASE_URL` | The service's `https://<service>.up.railway.app` URL for the first deploy; `https://<your-domain>` from §6 on. Unset fails the boot: there is no default. |
| `TFL_APP_KEY` | Your TfL key (sent as a header only; never in a URL). |
| `ROUTEMATE_FIREBASE_PROJECT` | Your Firebase project id. |
| `ROUTEMATE_FIREBASE_API_KEY` | Firebase Web API key (a public identifier). |
| `ROUTEMATE_GOOGLE_CLIENT_ID` / `ROUTEMATE_GOOGLE_CLIENT_SECRET` | Google OAuth client and secret (secret). |
| `ROUTEMATE_APPLE_SERVICES_ID` / `ROUTEMATE_APPLE_TEAM_ID` / `ROUTEMATE_APPLE_KEY_ID` | Your Apple Services ID, team ID, and key ID. |
| `ROUTEMATE_APPLE_KEY` | **The .p8 body itself** (preferred on Railway). Never commit it, never bake it into the image. The file form `ROUTEMATE_APPLE_KEY_PATH` stays for self-hosting. |
| `ROUTEMATE_RESEND_API_KEY` / `ROUTEMATE_RESEND_FROM` | Resend key and sending address, e.g. `RouteMate <signin@<your-domain>>` (sending domain waits on §7). The name part is what mail apps show beside the message. The sender's domain is also the contact mail domain: the privacy and terms pages and the footer write to `support@` and `privacy@` at that domain, whatever `ROUTEMATE_BASE_URL` is. |
| `ROUTEMATE_STRIPE_SECRET_KEY` | Restricted secret key (secret). |
| `ROUTEMATE_STRIPE_WEBHOOK_SECRET` | Webhook signing secret (secret). |
| `ROUTEMATE_STRIPE_PRICE_MONTHLY` / `ROUTEMATE_STRIPE_PRICE_YEARLY` | Optional explicit price ids; when set, checkout uses them instead of the catalogue lookup. |
| `ROUTEMATE_TOKEN_KEY` | Token signing key, at least 32 bytes (secret). |

A missing value fails the boot with the variable named and no
value printed; a too-short token key fails the same way.

## 5. Deploy and check

1. `railway up` from a clean checkout of the commit you are releasing, with
   `ROUTEMATE_BASE_URL` set to the service's Railway URL (§4).
2. Watch the deploy logs, then check from outside:
   `curl https://<service>.up.railway.app/healthz` → `{"ok":true}`.
   `/readyz` should answer 200 too once the store is migrated and the
   backend answers; it is the operator's probe, not Railway's.
3. Set the sign-up cap before anyone else signs up, through the
   production admin path (§9), e.g. `cap 0` plus `allow` for your own
   address.
4. Local rehearsal of the same image:
   `docker build -t routemate:local .` then
   `scripts/container-smoke.sh routemate:local`.

## 6. Custom domain

1. `railway domain <your-domain>` (or the dashboard) and add the CNAME
   and TXT records it returns in your DNS provider. With Cloudflare, add
   them as DNS-only, never proxied. Railway issues the certificate.
2. Set `ROUTEMATE_BASE_URL=https://<your-domain>` (replacing the Railway
   URL from the first deploy) and redeploy.
3. Confirm `https://<your-domain>/healthz` and the OAuth metadata
   (`https://<your-domain>/.well-known/oauth-authorization-server`)
   answer on the domain.

## 7. Steps that need the domain (after §6)

The public launch uses the final domain; testing on the Railway URL is
fine.

1. Resend sending domain: verify your domain in Resend, then set
   `ROUTEMATE_RESEND_FROM` to `RouteMate <signin@<your-domain>>`.
   Until then email sign-in reaches only the Resend account holder's own
   address. Set up incoming mail for `support@` and `privacy@`.
2. Firebase authorized domain: add your domain under Authentication,
   Settings, Authorized domains.
3. Apple return URL: register
   `https://<your-domain>/signin/apple/callback` on your Services ID. To
   sign in on the Railway URL before §6, register
   `https://<service>.up.railway.app/signin/apple/callback` too.
4. Google redirect URI: register
   `https://<your-domain>/signin/google/callback` on your OAuth client (it
   holds several redirect URIs), and the Railway URL's
   `/signin/google/callback` if you test there.
5. Stripe and OAuth URLs: point the Checkout return URLs and the webhook
   endpoint at `https://<your-domain>/...`, and confirm the OAuth issuer
   and the public MCP URL stored by connected clients are the domain, not
   the Railway URL.

## 8. Search and listings (optional, only after the domain is live)

1. Confirm `https://<your-domain>/sitemap.xml` resolves (served by the
   hosted server) before submitting it anywhere.
2. Google Search Console: verify your domain as a Domain property, then
   submit the sitemap.
3. Bing Webmaster Tools: verify the site and submit the sitemap.
4. MCP Registry and Glama: list the server once
   `https://<your-domain>/mcp`, the OAuth metadata, and the sitemap all
   answer on the domain. `server.json` names `routemate.city`; use your own
   name and URL.

## 9. Operating

- Production admin (`routemate admin cap`, `allow`, `comp`, ...) runs
  locally against a downloaded copy of the database. `railway ssh` opens
  a shell inside the container, and the distroless image ships no shell,
  so there is nothing to shell into; the volume round-trip below is the
  production admin path. Stop the service first (dashboard → service →
  Stop) so the copy is consistent, then, with your Railway token loaded
  per §0:
  `railway volume list` to name the volume,
  `railway volume files --volume <volume> list /` to confirm the database
  path and to check for `routemate.db-wal` / `routemate.db-shm` beside it
  (the store runs `PRAGMA journal_mode = WAL`, so those sidecars exist
  while the server runs),
  `railway volume files --volume <volume> download <path> ./routemate-prod.db --overwrite`
  (`--overwrite` replaces a local copy from an earlier round-trip), plus
  the `-wal` / `-shm` remote files too if the listing shows them: after
  a clean stop they should be gone; if they are present, download them as
  `./routemate-prod.db-wal` / `./routemate-prod.db-shm` (SQLite only
  replays a WAL stored beside the database file under its own name, so
  the sidecars must land next to the local copy under those names),
  `go run ./cmd/routemate admin --db ./routemate-prod.db ...` from the
  deployed commit (`routemate admin --help` lists the commands),
  `railway volume files --volume <volume> delete <path>-wal --yes` (and
  `-shm`) if the listing showed stale sidecars: never upload a new
  database file over old sidecars, SQLite would replay the old WAL onto
  it: then
  `railway volume files --volume <volume> upload ./routemate-prod.db <path> --overwrite`
  when anything changed (`upload` refuses to replace the remote file
  without `--overwrite`), then start the service and check `/healthz`.
  Delete the local copies (`./routemate-prod.db*`) when done.
  Flag notes, from CLI 5.62.1: `--volume` is an option of `volume files`
  (passing it to a subcommand fails with "error: unexpected argument
  '--volume' found"), and `--overwrite`/`--yes` belong to `upload`,
  `download`, and `delete`. Rehearse the round-trip on a throwaway service
  before you rely on it.
- `scripts/container-smoke.sh <image>` reproduces the platform
  healthcheck locally. CI runs the full verify list plus the docker build
  and the smoke on every pull request.
- Snapshots run daily inside the server and keep the newest 7 in
  `/data/snapshots/` (the boot take is skipped when the newest snapshot
  is less than a day old). Snapshots sit on the same volume as the
  database: they protect against bad writes, not against losing the
  volume.
- A sick backend fails `/readyz` (replica leaves rotation) without
  failing `/healthz`; a rejected key (401/403) fails readiness too, so a
  bad key shows up. The probe result is reused for 45 s, so looping on
  `/readyz` cannot spend the shared key's quota; caller budgets are
  unaffected by probes.
- TfL 403s requests with Go's default User-Agent, so every outbound TfL
  request must set RouteMate's (`tfl.UserAgent`).
