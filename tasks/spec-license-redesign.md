# Spec: License System Redesign (one entitlement per tenant)

Status: **approved 2026-12-22, ready for planning** · drafted 2026-12-20
Decisions source: Quiet note `Quiet Notes/re-architecture my aribone license system`,
section "Decisions (grilling session 2026-12-20)". This spec does not re-argue them,
and wins where the review of 2026-12-22 changed one (see "Resolved Questions");
where it says "D-x" it points at that list's subsection.

## Objective

Replace today's two parallel licensing paths with **one entitlement per tenant**, built
for the way AribONE is sold: one company, N branches, PCs and AribLink terminals per
branch, a one-time app price, yearly paid updates, and an optional cloud subscription.

The two paths today:

1. **Standalone**: `License` (one key = one machine) + `Device` + `TrialLedger`,
   carrying `Modules`, `Seats` (AribLink) and `UpdatesUntil`.
2. **Multi-tenant**: `Tenant` → `Company` → `Branch.Seats` → `BranchDevice`, with
   `Bill` for cloud periods.

After this work only path 2 remains, extended with the entitlement, a price catalogue
and invoices. Path 1 is migrated and retired.

**Users**
- **SaaS admin** (you, English admin panel): sets prices, issues and marks invoices
  paid, adjusts entitlements, extends/resets trials, releases devices remotely,
  toggles modules.
- **Merchant owner/staff** (Arabic console, existing roles): see entitlement, devices
  (read-only) and invoices; place orders (branch / PC / AribLink / update year /
  cloud months). "Activate device" becomes a role permission.
- **Desktop app**: activates online, holds a signed lease, releases itself, gates
  updates and the trial from the lease.

## Glossary (old → new)

| New term | Meaning | Today's code |
|---|---|---|
| **Tenant** | The merchant = the one company. ("Account" in the Quiet note.) | `Tenant` (the login person stays `model.Account`) |
| **Entitlement** | What the tenant owns: modules, updates-until, trial end, cloud paid-until. Embedded on Tenant. | spread over `License.Modules/UpdatesUntil/ExpiresAt`, `Tenant.Plan`, `Bill` |
| **Branch** | A paid branch; its existence *is* the branch entitlement. | `Branch` |
| **Slot** | One allowed PC or AribLink in a branch. | `Branch.Seats` (PC), `License.Seats` (AribLink) |
| **Binding** | A device holding a slot. | `BranchDevice` (and `Device`, retired) |
| **Lease** | Signed token on the device carrying the entitlement. Never an expiry clock for paid tenants. | license token (`pkg/licensetoken`) |
| **Release** | Freeing a slot. App-side or SaaS-admin only. | device release |
| **Catalogue** | Editable price list. | — (new) |
| **Invoice** | Priced order, pending → paid/cancelled; paid invoices grow the entitlement. | `Bill` (cloud-only, generalized) |

## Design

### Data (MongoDB)

- `Tenant.Entitlement` (embedded):
  `Modules []string` (existing catalogue codes, AribLink removed from it),
  `UpdatesUntil time.Time`, `TrialEndsAt *time.Time` (nil = paid),
  `GrantedVersion string` (critical-fix grant, see "Update gate"; empty = none),
  `Cloud *{ Interval: monthly|yearly|trial, PaidUntil time.Time }` (nil = no cloud;
  `trial` = the free one, see "Trial cloud"),
  `PendingBranch *{ PCSlots, AribLinkSlots }` (a paid first branch that has no `Branch`
  row yet, see "Migration").
- `Branch`: `Seats` stays the PC slot count (deployed desktops and the console read that
  JSON field; "PC slots" below means it); add `AribLinkSlots` (default 1).
  Branch count = active `Branch` rows; a branch is only created by a paid invoice
  (or admin adjustment). The desktop never adds one; its single exception is claiming
  `PendingBranch`, which is already paid for.
- `BranchDevice`: PCs only; add `ReleasedBy: app|admin`. `MachineID` is the fingerprint.
  `BranchID` is empty while the PC waits for `PendingBranch` to be claimed.
- `ReleaseEvent { SlotKey, At, By }` — backs the 3-per-slot-per-30-days limit.
- `CatalogItem { Code, Amount (minor units), Currency, UpdatedAt }` — codes:
  `base_package`, `extra_branch`, `extra_pc`, `extra_ariblink`, `updates_year`,
  `cloud_branch_month`, `cloud_branch_year`. Starting prices in EGP, editable in the admin
  panel: base 4,000; extra branch 2,000; extra PC 2,000; extra AribLink 1,000; updates year
  1,000; cloud per branch 1,000 a month or 10,000 a year (already discounted). An item
  whose price is empty cannot be ordered.
- `Invoice` (generalizes `Bill`): `Number` (running), `TenantID`,
  `Lines [{ Code, Qty, UnitAmount, BranchID?, PeriodStart?, PeriodEnd? }]`,
  `Total`, `Status pending|paid|cancelled`, `Source manual_admin|gateway`,
  `ExternalRef`. Prices are copied onto lines at issue time.
- `AuditLog` (existing) for every entitlement adjustment, trial extend/reset,
  admin release, module toggle.
- `TrialLedger` (existing) keeps blocking repeat trials per fingerprint.

### Applying a paid invoice

One function, `entitlement.ApplyInvoice(invoice)`, idempotent per invoice id, maps
lines to effects: `base_package` ends the trial and sets `UpdatesUntil = paidAt + 12m`;
`extra_branch` creates a Branch with 1 PC slot; `extra_pc` / `extra_ariblink` raise a
branch's slots; `updates_year` sets `UpdatesUntil = paidAt + 12m × qty` (from payment
date, D-Pricing); `cloud_*` extends `Cloud.PaidUntil` (remaining-days charge for a
branch added mid-period is computed when the invoice is *built*, not here).
Marking paid in admin calls it; a gateway webhook later calls the same function.

Cloud is billed for every registered branch, also one that is switched off, since the
merchant can switch it on again at any time. An invoice that waited while branches or cloud
were added may no longer cover them all: paying it is then refused (`branches_changed`), and
admin cancels it and issues a new one.

### Lease v2

Same RSA envelope and key (`base64(payload).base64(sig)`), but the payload is JSON
with a version field, so adding fields never breaks parsing again:

```json
{ "v": 2, "tenantId": "tnt_…", "branchId": "…", "bindingId": "bdv_…",
  "fingerprint": "…", "kind": "pc", "modules": ["customers","inventory"],
  "aribLinkSlots": 2, "updatesUntil": "2027-12-20T00:00:00Z",
  "grantedVersion": null,
  "trialEndsAt": null, "cloudPaidUntil": null, "issuedAt": "…" }
```

No hard expiry for paid tenants. The server keeps issuing the legacy pipe token to
clients that don't advertise v2 support until the fleet has moved over.

### API (sketch, under `/v2`)

- Desktop: `POST /v2/activate` (session + fingerprint + branchId; owner or a staff
  member with the activate permission; same fingerprint retakes its slot),
  `POST /v2/lease` (refresh), `POST /v2/release` (from the bound device only).
- Console: `GET /v2/entitlement`, `GET /v2/devices`, `GET /v2/invoices`,
  `POST /v2/orders` → pending invoice.
- Admin: catalogue CRUD, invoice issue/pay/cancel, entitlement adjust, trial
  extend/reset, module toggle, remote release (overrides the release limit), grant a
  version to a tenant.

### Desktop

- Activation: sign in → pick branch → `POST /v2/activate`. Online only; no offline
  codes. Local `Branch` row stores the license branch id.
- Lease refresh: startup, every 24h while online, and a "Refresh now" button. A stale
  lease never locks a paid install.
- Release button in settings: enabled only when online.
- Update gate: see the next section.
- Trial: read-only (view + export) after `trialEndsAt`; monotonic last-seen time
  blocks clock rollback.
- AribLink count comes from the lease; local pairing enforcement stays
  (`Gateway/Seats/`). Terminals are not reported to the server: a terminal frees its
  slot by itself after 10 minutes without contact.

### Update gate

A build may run when **any** of these holds:

1. **Paid updates**: its release date ≤ `updatesUntil`.
2. **Cloud subscription**: its release date ≤ `cloudPaidUntil`. Cloud includes all
   updates while it is paid. After it lapses, the tenant keeps every version released up
   to that date. This also keeps sync working: the gateway accepts only an exact
   `SyncScope.SchemaVersion` match, so cloud tenants must be able to follow every bump.
3. **Granted to this tenant**: its version ≤ `grantedVersion`. For a critical bug that
   hits one customer: admin picks the version on the tenant page ("Grant version") and
   gives a reason (audit-logged). Free, covers every PC of the tenant, and does not move
   `updatesUntil`: the next release is gated again.
4. **Critical release**: the release was published with `critical: true`. For a bug that
   hits everyone (data loss, wrong money or stock, security). Free for all tenants.

Rules:

- Release date and `critical` are embedded in the build by the release script and copied
  to the changelog, so the desktop decides offline and the server
  filters the update feed by the same rule.
- A build with no embedded release date (dev builds) is allowed.
- `updates_year` is not offered while cloud is active, since it would add nothing. The
  app and console show "Updates included until" as the later of the two dates.
- **The gate runs before the database migration.** Otherwise a refused build would leave
  the database upgraded, and the paid-for version refuses to open a newer database.
- The refusal screen offers: *Check again* (refreshes the lease, so a new grant or
  renewal applies at once; needs internet for that moment), how to renew, and the newest
  version the tenant may run. No data is touched.
- Grants are tenant-wide because PCs sharing one database must run the same schema.
- Fixes ship in the normal latest release; there are no patch branches for old versions.
  A granted customer therefore also gets the features released up to that version.
- For v2 clients this replaces the server's `version_not_entitled` refusal: a lease is
  always issued. Legacy clients keep that refusal, extended to honour rules 2–4.

### Trial cloud

A new trial has no cloud and no central DB: most merchants will not use sync, and a
database for each would be wasted. During the trial the merchant can turn sync on in the
console, free of charge. It ends on the trial's end date with no grace week. Paying the
base package first does not change that: it stays free until the same date, and an extra
branch bought in those days is not charged for cloud. Buying cloud turns it into a paid
subscription whose first period starts where the free days end.

### Cloud lapse

`PaidUntil` passes → 7-day grace week, sync keeps working (as `spec-billing.md` ships
today, with its warnings from 30 days before) → sync stops, local apps keep working →
central data is kept 30 days from the day sync stops, warnings at 7 days and 1 day
left → admin lists the tenant and confirms the deletion; nothing is deleted automatically.

Renewing during the grace week starts the new period on the payment date, so the grace
days are free. The 30-day retention also applies to trial cloud that was never paid for.

Decided while building it (T186): the 30 days never start before the day the client was
migrated, so cloud that ended long ago also gets 30 days, with both warnings. A warning that
goes out late moves the date: at least 7 days after the first and 1 day after the second.
Without both warnings the data cannot be deleted. Clients still on the old system are not
part of this.

### Migration (one-shot, idempotent, dry-run first)

Grouped per account, because one account can hold several licenses (one per PC):

- **Entitlement**: union of the licenses' `Modules`; `UpdatesUntil` = the later of
  `migrationDate + 12m` (goodwill) and the latest existing value. Licenses with no
  value today are unlimited; they become `migrationDate + 12m`.
- **Tenant with company + branch** (the normal case): `PCSlots` = its active PCs (≥1),
  `AribLinkSlots` = 1 for every branch, each active `Device` → `BranchDevice`. With more than one
  branch, a device goes to the branch its machine is already bound to; a device with no
  such binding is listed in the dry-run report for admin to place.
- **No company or branch, or no tenant at all**: create the tenant if missing and store
  the slots as `PendingBranch`. Do **not** create company or branch rows: the desktop's
  local rows already have GUIDs, and invented ones would conflict with them
  (`CloudRegistrationConflictException`). The first PC to activate on v2 registers its
  local company and branch under their own GUIDs (as `EnsureRegisteredAsync` does today)
  and takes the pending slots.
- **Active trials** keep their current end date.
- Existing `Bill`s → `Invoice`s.

The dry-run report lists every device admin must place, every tenant that gets a
`PendingBranch`, and every license that goes from unlimited updates to 12 months.
Nobody is charged or locked.

Rules added while building it (T184, T185):

- **Cloud**: `PaidUntil` = the latest end of the paid bills, which is how the old system
  computes it, so the end date, the grace week and the sync state do not change by a second.
  Yearly if that bill spans 330 days or more, else monthly. Void bills do not count. No paid
  bill = no cloud. Every bill becomes an invoice that is already applied (void = cancelled).
- **Trials** keep their end date, also when it has passed. Updates end with the trial. A
  suspended trial that still has days left waits for a decision; `treat_as: trial` moves it as
  ended.
- **PC slots** follow the PCs in use, not the number of licenses. The report lists every
  client where the two differ, and `pc_slots` in the decisions sets another number. A PC whose
  own license stopped counts only if another license is free for it, as today.
- **Who waits for a decision** and stays on the old system until then: PCs to place, several
  tenants, a paid license with an end date, only suspended or expired licenses, a tenant
  without a license, a suspended tenant (that stops only cloud today), branches that are all
  switched off or have no company, and anything not understood.
- **Invited staff** without a paid license or a tenant are left alone: a tenant of their own
  would hide the one they were invited to.
- `Tenant.Entitlement` is written last. A stop before it leaves the client on the old system,
  a stop after it on the new one; the same command continues. Copied PCs are marked
  `from_license`, and `license_migrations` records what to undo.

## Tech Stack

- API: Go (`platform/api`), MongoDB, RSA signing in `pkg/licensetoken`.
- Admin + console: React 19 + Vite 8 + TypeScript (`platform/admin`, `platform/console`).
- Desktop: .NET 10 / Avalonia (`desktop/Services/License*.cs`, `TenantActivationService.cs`).

## Commands

```bash
# API
cd platform/api && make test && make vet && make fmt
# Admin / console
cd platform/admin && npm run lint && npm run build
cd platform/console && npm run lint && npm run build
# Desktop
cd desktop && dotnet build AribONE.csproj && dotnet test AribONE.Tests/AribONE.Tests.csproj
```

## Project Structure

- `platform/api/internal/entitlement/` — **new**: entitlement model ops, `ApplyInvoice`,
  release limit, trial rules.
- `platform/api/internal/catalog/` — **new**: price catalogue.
- `platform/api/internal/billing/` — `Bill` → `Invoice`.
- `platform/api/internal/device/`, `internal/license/` — absorbed / retired after migration.
- `platform/api/pkg/licensetoken/` — add lease v2 encode/verify beside the legacy form.
- `platform/api/cmd/migrate-licenses/` — **new** one-shot migration.
- `desktop/Services/` — lease v2 parsing, activation, release, update gate.

## Code Style

Follow the existing packages: services with a store interface, table-driven tests
next to the code, PascalCase JSON with no tags on models the console mirrors, ids
from `internal/idgen`. Money as `int64` minor units, as `Bill.Amount` does today.

```go
// ApplyInvoice grows the tenant's entitlement from a paid invoice. Idempotent:
// a second call for the same invoice id is a no-op.
func (s *Service) ApplyInvoice(ctx context.Context, inv model.Invoice) error
```

## Testing Strategy

- **API (Go unit, table-driven)**: `ApplyInvoice` per line code and idempotency;
  release limit window and admin override; each update-gate rule in the feed filter; same-fingerprint retake; trial repeat
  block; remaining-days cloud charge; lease v2 sign/verify and legacy fallback.
- **Migration**: runs against a seeded Mongo fixture; second run changes nothing;
  dry-run writes nothing.
- **Desktop (xUnit, pure logic only)**: lease v2 parsing (both formats), the four
  update-gate rules, trial monotonic clock. No UI tests (per desktop CLAUDE.md).
- Manual: activate → refresh → release → reactivate against the local stack.

## Boundaries

- **Always**: keep issuing legacy tokens to clients that don't advertise v2; go through
  `ApplyInvoice` for every entitlement growth; audit-log every admin action; dry-run the
  migration before running it.
- **Ask first**: running the migration against production; changing the RSA key or
  envelope; deleting the `License`/`Device` collections; any desktop EF migration
  (also needs the Postgres twin, per desktop CLAUDE.md).
- **Never**: lock a paid install for being offline; let the desktop create or edit a
  branch or its slots; refund or reverse a paid invoice's entitlement automatically.

## Success Criteria

- One merchant flow works end to end on the local stack: signup → trial (7 days, all
  modules) → admin issues and marks paid a base-package invoice → trial ends,
  updates-until = +12m → admin sells an extra branch and extra PC → second PC activates
  into it → release from the app → reactivate on a new PC.
- A 4th release of the same slot within 30 days is refused; admin release still works.
- A desktop build dated after `updatesUntil` refuses to run with the renew message and
  leaves the database unmigrated; the previous build still opens it.
- After admin grants that version, *Check again* lets the same build run on every PC of
  the tenant; the next release is refused again.
- A `critical` release runs on a tenant whose updates lapsed.
- A tenant with paid cloud and lapsed `updatesUntil` gets every new release; after cloud
  lapses, releases dated after `cloudPaidUntil` are refused and earlier ones still run.
- A tenant with no company or branch comes through the migration, and its first PC to
  activate registers its local company and branch with their GUIDs unchanged.
- A trial past 7 days is read-only; a paid install offline for any length of time is not.
- The migration converts every existing license with no merchant charged or locked;
  a second run changes nothing.
- Deployed desktop versions that only understand the legacy token keep working.

## Resolved Questions (2026-12-22)

1. **Cloud lapse**: keep the 7-day grace week. See "Cloud lapse".
2. **AribLink remote release**: dropped during planning; terminals free themselves after
   10 minutes. Every branch, existing or new, has 1 AribLink slot.
3. **Legacy token cut-off**: not before the goodwill year ends, and only once no pre-v2
   build has checked in for 90 days.
4. **Existing tenants**: they have one company and branch, but some never created them.
   Handled by `PendingBranch`, see "Migration".
5. **Critical fixes for lapsed customers**: a per-tenant version grant, or a release
   marked `critical` for everyone. See "Update gate".
6. **Cloud includes updates**: a paid cloud subscription covers all updates, with no
   separate yearly renewal.
7. **Licenses with unlimited updates today** become 12 months from the migration date.
8. **Trial cloud is opt-in**, and stays free until the original trial end even if the base
   package is paid first. See "Trial cloud".
9. **Renewing cloud in the grace week** counts from the payment date. See "Cloud lapse".
