# Arib License API

License-management backend for **AribPOS**. It replaces the old manual flow
(client sends a machine ID → you hand-sign a license string → client pastes it)
with self-serve accounts, automatic device binding, periodic revalidation, and
centralized client records — while keeping the **same RSA signed-token format**
the desktop app already trusts.

- Language: **Go** (stdlib `net/http` + chi router)
- Storage: **MongoDB** (Atlas)
- Deploy: single static binary on a **VPS behind HAProxy** (HAProxy terminates TLS)

---

## How licensing works

### Players

| Player | What they do |
|---|---|
| **Client** (business owner) | Signs up / logs in inside the POS app (Google, Facebook, or email code). Owns one or more licenses. |
| **Device** | One physical PC, identified by a hashed `machineId`. Each license binds to exactly one device. |
| **Admin** (you) | Assigns paid licenses to clients, suspends them, force-releases devices, issues offline fallback strings. Via the admin dashboard / admin endpoints. |

### The token (unchanged envelope, extended payload)

A license is a string the desktop caches as `license.lic`:

```
base64(payload) "." base64(rsaSignature)
payload = machineId | features | hardExpiry | revalidateBy | licenseId
```

- Signed with **RSA-SHA256 (PKCS#1 v1.5)** using the private key in `keys/PrivateKey.xml`.
- Verifies against the **public key already embedded** in
  `AribPOS/Services/LicenseValidator.cs`. The server reuses the exact same keypair,
  so old 3-field offline licenses still validate too.

### Lifecycle

1. **Sign up / log in** in the POS app (email OTP, Google, or Facebook). First
   signup auto-creates a **7-day trial** license.
2. **Bind** — the app sends its `machineId`; the server picks a free license seat
   (paid preferred, else trial) and returns a signed token. One active device per seat.
3. **Run** — the app verifies the token offline on every launch.
4. **Revalidate** — after **14 days** (`revalidateBy`) the app calls `/devices/validate`
   and gets a fresh token, resetting the clocks.
   - **Offline grace:** if it can't reach the server it keeps running but **nags on
     every launch**. After **28 days** (`hardExpiry`) with no successful revalidation it **blocks**.
5. **Move PC** — the client releases the old device themselves (self-service, with a
   cooldown) — or you force-release it — then binds the new PC.

### Trial anti-abuse

A trial is tied to the **account** *and* the **first device's machineId** (a
`trial_ledger` entry). A machine that already used a trial cannot start another,
even under a fresh email.

### Hidden manual fallback

For no-internet installs / special cases, you generate an **offline signed string**
from the dashboard (`POST /v1/admin/licenses/{id}/sign-offline` with a `machine_id`).
The client pastes it into a hidden screen in the POS app (secret hotkey on the login
screen); it verifies offline against the public key — no account or internet needed.

---

## Architecture

```
cmd/api/main.go            wiring + graceful shutdown
cmd/migrate-licenses/      moves clients to the new license system: dry run, apply, roll back
internal/
  config/                  env loading + validation
  httpapi/                 chi router, middleware, handlers
  auth/                    OTP, Google/Facebook OAuth, session JWT + refresh
  license/                 license provisioning + RSA token signing
  device/                  bind / validate / release (+ trial & cooldown rules)
  admin/                   client/license/device management, offline signing, audit
  mail/                    SMTP: login codes and invitations (logged in dev), cloud data warnings
  migrate/                 moves clients to entitlements and back (see below)
  model/                   MongoDB document types
  store/mongo/             repositories + index setup
pkg/licensetoken/          .NET-compatible RSA sign/verify codec  (unit-tested)
keys/                      PrivateKey.xml / PublicKey.xml  (gitignored)
```

---

## Configuration

Copy `.env.example` to `.env` and fill it in. Key variables:

| Var | Meaning |
|---|---|
| `HTTP_ADDR` | Bind address (HAProxy forwards here, e.g. `127.0.0.1:8080`). |
| `PUBLIC_BASE_URL` | Public https URL; used to build OAuth callback URLs. |
| `MONGO_URI` / `MONGO_DB` | Atlas connection string + database name. |
| `PRIVATE_KEY_XML_PATH` | Path to the .NET RSA private key (same keypair as the POS public key). |
| `JWT_SECRET` | 32+ random bytes; signs session access tokens and OAuth state. |
| `REVALIDATE_AFTER` / `HARD_EXPIRE_AFTER` | Token clocks (default 14d / 28d). |
| `TRIAL_DURATION` | Free trial length (default 7d). |
| `ENTITLEMENTS_FOR_NEW_TENANTS` | `true` puts new signups on the new license system (default off). |
| `RELEASE_COOLDOWN` / `RELEASE_MAX_PER_MONTH` | Self-service rebind throttle (old license system). |
| `SMTP_*` | OTP email delivery. Leave `SMTP_HOST` empty in dev to log codes instead. |
| `GOOGLE_*` / `FACEBOOK_*` | OAuth client credentials. A provider with no ID is disabled. |
| `ADMIN_EMAILS` | Comma-separated emails granted admin access. |

---

## Run locally

```bash
cp .env.example .env      # set MONGO_URI + JWT_SECRET at minimum
make run                  # or: go run ./cmd/api
make test                 # crypto codec round-trip tests
```

With `SMTP_HOST` empty, OTP codes are printed to the server log so you can test
email login without a mail provider.

---

## API reference

### Auth (public)
| Method | Path | Body | Notes |
|---|---|---|---|
| POST | `/v1/auth/email/start` | `{email}` | Emails a 6-digit code (rate-limited). |
| POST | `/v1/auth/email/verify` | `{email, code, first_name?, last_name?}` | Returns a session; creates account + trial on first login. |
| GET | `/v1/auth/{google\|facebook}/start?cb=<loopback>` | – | Browser redirect to consent. `cb` must be `http://127.0.0.1:<port>`. |
| GET | `/v1/auth/{provider}/callback` | – | Provider returns here; redirects back to `cb?code=<one-time>`. |
| POST | `/v1/auth/exchange` | `{code}` | Swaps the one-time OAuth code for a session. |
| POST | `/v1/auth/refresh` | `{refresh_token}` | Rotates and returns a new session pair. |
| POST | `/v1/auth/logout` | `{refresh_token}` | Revokes the refresh token. |

A session is `{access_token, refresh_token, expires_in}`. Send the access token as
`Authorization: Bearer <token>`.

### Client (authenticated)
| Method | Path | Body | Notes |
|---|---|---|---|
| GET | `/v1/me` | – | Account + licenses + devices. |
| POST | `/v1/devices/bind` | `{machine_id, machine_name?, os?}` | Binds a seat, returns a signed token. |
| POST | `/v1/devices/validate` | `{machine_id}` | Revalidates; returns a fresh token. |
| POST | `/v1/devices/release` | `{device_id}` | Self-service release (cooldown enforced). |

### Devices, license redesign (`/v2`)
| Method | Path | Body | Notes |
|---|---|---|---|
| POST | `/v2/activate` | `{machine_id, machine_name, os, tenant_id?, branch_id?}` | Session. Needs `devices.activate`; starts the trial of a new merchant. |
| POST | `/v2/lease` | `{lease, machine_id, company?, branch?}` | No session: the lease is the credential. `company` and `branch` register the PC's local ones. |
| POST | `/v2/release` | `{lease, machine_id}` | No session. Three times per slot in 30 days. |

Refusals are `{code, error}`. Only `released`, `suspended` and `unknown_binding` mean the PC lost its slot.

### Console, license redesign (`/v2/tenants/{id}`)
| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/entitlement` | `branches.view` | `{tenant_id, trial, updates_included_until, cloud, branches}`. A member limited to branches gets only those. |
| GET | `/devices` | `branches.view` | `{devices}`: PCs that hold a slot, of the member's branches. |
| GET | `/invoices` | `branches.view` * | `{invoices}`, newest first. `applied: false` on a paid one: not in effect yet. |
| GET | `/catalog` | `company.manage` * | `{items: [{code, amount, currency}]}`: only what can be ordered now. |
| POST | `/orders/preview` | `company.manage` * | `{lines}` → `{lines, total, currency}`. Stores nothing. |
| POST | `/orders` | `company.manage` * | `{lines, expected_total}` → `201 {invoice}`, pending. `409 order_pending` has the open `invoice` for the same order. |
| POST | `/trial-cloud` | `company.manage` * | No body; answers like `/entitlement`. `503 provision_failed`: call it again. |

\* Also needs a member who is not limited to branches (`403 forbidden_unscoped`).

A line is `{code, qty, branch_id?, branch_name?}`. Refusals are `{code, error}`: `not_migrated`, `invalid_line`,
`no_price`, `no_company`, `total_changed`, `order_pending`, `no_trial`, `cloud_exists`, `provision_failed`.
For these tenants `POST /v1/tenants/{id}/devices/{deviceId}/release` answers `409 release_in_app` for a PC in use.

### Admin (`Authorization` of an `ADMIN_EMAILS` account)
| Method | Path | Body |
|---|---|---|
| GET | `/v1/admin/clients?q=` | – |
| POST | `/v1/admin/clients` | `{email, first_name?, last_name?, notes?}` |
| GET | `/v1/admin/clients/{id}` | – |
| POST | `/v1/admin/licenses` | `{email, features, expires_at, count, notes?}` |
| POST | `/v1/admin/licenses/{id}/status` | `{status: active\|suspended\|expired}` |
| POST | `/v1/admin/licenses/{id}/sign-offline` | `{machine_id}` → `{license}` |
| POST | `/v1/admin/devices/{id}/release` | – (force release) |
| GET | `/v1/admin/audit?account=` | – (newest 200; `account` = one client; each record names its client and branches) |

For a client on the new license system, the `/v1` calls that change licenses, devices, bills and
branch seats answer `409 entitlement_tenant`.

### Admin, license redesign (`/v2/admin`)
| Method | Path | Body | Notes |
|---|---|---|---|
| GET | `/catalog` | – | Price list. `Amount: null` = no price, cannot be invoiced. |
| PATCH | `/catalog/{code}` | `{amount}` | Minor units. |
| POST | `/tenants/{id}/invoices/preview` | `{lines}` | Prices an order, stores nothing. |
| POST | `/tenants/{id}/invoices` | `{lines, notes?, expected_total?}` | `409 total_changed` if the total is no longer the expected one. |
| GET | `/tenants/{id}/invoices` | – | |
| POST | `/invoices/{id}/pay`, `/apply`, `/cancel` | –, –, `{reason}` | `apply` retries a paid invoice. `pay`: `409 branches_changed` if it no longer covers every branch with cloud; cancel it and issue a new one. |
| GET | `/tenants/{id}/entitlement` | – | What the tenant owns, its slots and PCs. |
| POST | `/tenants/{id}/slots` | `{branch_id, kind, from, to, reason}` | `kind`: `pc` or `ariblink`. Empty `branch_id`: the first branch. |
| POST | `/tenants/{id}/slots/move` | `{kind, from_branch_id, to_branch_id, from_slots, reason}` | Repeating it finishes a move that stopped halfway. |
| POST | `/tenants/{id}/modules` | `{modules, reason}` | |
| POST | `/tenants/{id}/trial/extend` | `{trial_ends_at, reason}` | |
| POST | `/tenants/{id}/trial/reset` | `{machine_id?, reason}` | `machine_id`: a PC that used its trial elsewhere. |
| POST | `/tenants/{id}/grant` | `{version, reason}` | |
| POST | `/tenants/{id}/devices/{deviceId}/release` | `{reason}` | No monthly limit. |
| GET | `/releases` | – | Versions that can be granted. |
| GET | `/cloud-data` | – | Clients whose sync stopped and whose central data is still there: dates, warnings, `deletable`. |
| POST | `/tenants/{id}/cloud-data/delete` | `{}` | Deletes it. 409 while cloud runs, before the date, or before both warnings; the dates are checked again here. |

Every change to an entitlement is audited and answers like `GET …/entitlement`. Refusals are `{code, error}`.

---

## curl walkthrough (local, email login)

```bash
BASE=http://127.0.0.1:8080

# 1. Request a code (printed in the server log in dev).
curl -s $BASE/v1/auth/email/start -d '{"email":"client@example.com"}'

# 2. Verify -> session (also creates the 7-day trial on first login).
curl -s $BASE/v1/auth/email/verify \
  -d '{"email":"client@example.com","code":"123456","first_name":"Sara","last_name":"A"}'
ACCESS=...   # access_token from the response

# 3. Bind this machine -> signed license token.
curl -s $BASE/v1/devices/bind -H "Authorization: Bearer $ACCESS" \
  -d '{"machine_id":"abc123","machine_name":"Front Till","os":"windows"}'

# 4. Revalidate (fresh token, clocks reset).
curl -s $BASE/v1/devices/validate -H "Authorization: Bearer $ACCESS" \
  -d '{"machine_id":"abc123"}'
```

---

## OAuth provider setup

Register **one** redirect URI per provider, pointing at this API (not the desktop):

- Google: `https://<PUBLIC_BASE_URL>/v1/auth/google/callback`
- Facebook: `https://<PUBLIC_BASE_URL>/v1/auth/facebook/callback`

The desktop app passes its own loopback URL via `?cb=http://127.0.0.1:<port>`; the
API validates it is loopback and hands back a one-time code there after consent.
Because the API is a confidential client (it holds the client secret) and the
handoff code is single-use and short-lived, no PKCE is required.

---

## Deploy (VPS + HAProxy + Docker Compose)

Production runs the whole `platform/` stack (mongodb, api, admin, console) via
`docker-compose.yml`, one level up from this directory. Workflow is git-pull based,
not CI/CD:

1. On the VPS: `git pull`, then `docker compose up -d --build` from `platform/`.
2. The `api` container binds `127.0.0.1:8080` only (see `docker-compose.yml`) —
   HAProxy in front terminates TLS and reverse-proxies to it, e.g.:
   ```
   frontend https
     bind :443 ssl crt /etc/haproxy/certs/license.arib.pem
     default_backend arib_license
   backend arib_license
     server api 127.0.0.1:8080
   ```
3. Set `PUBLIC_BASE_URL=https://license.arib...` (in `api/.env`) so OAuth callbacks
   use https.
4. `keys/PrivateKey.xml` is bind-mounted read-only into the container
   (`./api/keys:/app/keys:ro`) — keep it readable only by the deploy user on the
   host. **Never commit it.**
5. The Velopack update feed is served from the host path bind-mounted at
   `/srv/arib/updates:/app/updates:ro` — populated by `desktop/ops/release.sh`
   (`--url`/`--remote` mode), not by this repo.

---

## Moving clients to the new license system

`migrate-licenses` is in the API image. Without `--apply` or `--rollback` it only reads. It
takes `MONGO_URI` and `MONGO_DB` from the environment and never reads a `.env` file.

```bash
migrate-licenses --out DIR [--decisions FILE]                      # report + plan file
migrate-licenses --apply=DATABASE --plan FILE --tenant ID_OR_EMAIL # or --all [--limit N]
migrate-licenses --rollback=DATABASE --tenant TENANT_ID [--accept-loss=TENANT_ID]
```

The report holds customer data: `DIR` must be outside every git repository. How it writes, and
why it may stop anywhere: `internal/migrate/apply.go`. Production steps:
`desktop/ops/rollout-runbook.md`, section 6.

---

## Desktop integration (AribPOS)

- `LicenseApiClient` calls the auth + device endpoints; stores the refresh token in
  the existing remember-me secure storage.
- The login view offers email-code, Google and Facebook; on success it auto-binds the
  device and writes `license.lic`.
- `LicenseValidator` parses the 5-field token, enforces signature + machine + `hardExpiry`,
  and triggers a background `/devices/validate` after `revalidateBy` (nag on offline,
  block past `hardExpiry`).
- A hidden hotkey on the login screen opens the manual paste box for an admin-signed
  offline string.
