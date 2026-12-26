# Implementation Plan: License System Redesign

Spec: `tasks/spec-license-redesign.md` (approved 2026-12-22) · Tasks: `tasks/todo.md` §Phase 16 (T157–T187)
Status: **approved 2026-12-22** — group A may start

## Overview

Move every merchant onto one entitlement stored on `Tenant`, sold through invoices, and
carried to each PC in a signed lease. Built **beside** the current system and switched on
**per tenant**, so nothing changes for a customer until their tenant is migrated, and a
migrated tenant can be switched back.

## Architecture decisions (grounded in the code)

- **`Tenant.Entitlement != nil` is the switch.** Present: every endpoint, old and new, reads
  the entitlement. Absent: today's `License`/`Bill` code runs untouched. Migration writes
  the entitlement and leaves `License`, `Device` and `Bill` documents in place, so rollback
  is removing one field. This allows a pilot tenant before the fleet.
- **Old desktops are served from the entitlement by a v1 facade.** `/v1/devices/bind`,
  `validate` and `release` keep their request and response shapes and mint the legacy pipe
  token from the tenant's entitlement. There is never a second source of truth to sync.
  A version grant or paid cloud is expressed to them by raising the token's `updatesUntil`.
- **New desktops fall back to v1.** For a tenant not migrated yet, `/v2` answers
  `not_migrated` and the desktop continues on v1. The desktop can ship before the migration.
- **The startup update gate applies only to v2 leases.** Many current licenses got a
  5-month window (`UPDATES_WINDOW`) that has since ended. Gating them on their old token
  would make the new desktop release refuse to start for them.
- **No Mongo transactions.** Production Mongo is a single node, not a replica set.
  `ApplyInvoice` is made safe by design: `PaidAt` is stored first and all dates derive from
  it; each line's effect is one conditional update guarded by an `applied` marker in the
  same document; a new branch's id is derived from the invoice line; `AppliedAt` is written
  last. A crash midway is repaired by calling it again.
- **The device proves itself with its lease, not a user session.** Refresh tokens last 30
  days (`REFRESH_TOKEN_TTL`), so a PC offline longer could not refresh or release without
  someone signing in. `/v2/lease` and `/v2/release` accept the signed lease plus a matching
  machine id. This also makes "release only from the PC itself" enforceable.
- **A PC can be bound before its branch is known.** On a fresh install, activation happens
  before the local company exists. Such a binding has an empty `BranchID` and counts against
  `PendingBranch`. The same mechanism carries migrated tenants without a branch. The PC
  registers its local company and branch, GUIDs unchanged, once they exist.
- **A cached legacy token keeps a paid PC running** on new builds, including manually signed
  ones on PCs that never go online. It is swapped for a lease on the first successful contact.
- **One owned tenant per account.** `Register` allows several today, which would allow a
  new trial for each.

## Changes from the spec (approved 2026-12-22, spec updated)

1. **AribLink pairings are not reported to the server.** The spec added this so admin could
   release one remotely. `SeatStore` already frees a terminal by itself after 10 minutes
   without contact, so there is nothing to release remotely. The slot count still comes
   from the lease. This removes `BranchDevice.Kind`.
2. **One AribLink per branch for everyone**, existing and new. Today the desktop gives 2
   when the license has no count (`AribLinkSeats.Default`), and any count on a license is
   not carried over. Owner decision: no customer uses AribLink yet.
3. **No live push to the desktop.** No such channel exists for merchants without cloud. The
   lease refreshes at startup, every 24 hours, and with a "Refresh now" button.
4. **Deleting lapsed cloud data waits for your click.** Admin lists tenants past 30 days
   and you confirm each one, instead of a job deleting customer data on its own.
5. **Existing names stay.** `Branch.Seats` remains the PC slot count, because deployed
   desktops and the console read that JSON field. `MachineID` is the fingerprint.

## Dependency graph

```
A foundations   T157 entitlement rules ─┬─ T158 lease v2 ─┬─ T159 catalogue
                                        │                 │
B invoices      T160 pricing ── T161 ApplyInvoice ── T162 admin API ── T163 cloud gate
                                        │
C devices       T164 trial/pending ── T165 activate/lease/release ── T166 claim branch
                                        └── T167 v1 facade ── T168 feed gate
                ├── D admin UI   T169 → T170 · T171 · T172
                ├── E console    T173 → T174 · T175
                └── F desktop    T176 → T177 → T178 · T179 → T180 → T181 · T182 · T183
G migration     T184 dry run → T185 apply/rollback · T186 cloud retention → T187 rollout
```

A → B → C is sequential. After checkpoint 16C, **D, E and F are independent**. T176 and
T177 need only T158's format and can start early.

## Rollout order (T187)

1. Deploy API, admin and console with `ENTITLEMENTS_FOR_NEW_TENANTS=false`. No customer
   sees a change.
2. Release the desktop on `canary`, then `lts`.
3. Run the migration dry run on production and review the report together.
4. Migrate one pilot tenant. Check an old and a new desktop, and cloud sync if it has it.
5. Migrate the rest in batches, then turn the flag on for new signups.
6. Not before a year later, and once no old build has checked in for 90 days: remove the
   facade, `License`, `Device` and the legacy token. Not part of this phase.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Migration miscounts and a paying PC loses its slot | High | Slots are never below active PCs; dry-run report; pilot; rollback by removing the entitlement; a PC keeps running on its cached token meanwhile |
| Invoice applied twice or halfway | High | Guarded updates; tests that stop after each step and re-run |
| Update gate blocks a customer wrongly | High | v2 leases only; missing release date is allowed; runs before the database is touched; admin can grant a version |
| Two PCs share a machine id. On Windows it is CPU model id + motherboard serial, and cheap boards often share a placeholder serial | Med | Exists today. Under this design such PCs would share one slot, and a trial could be refused unfairly. The dry run lists ids used by more than one account, to show how common it is before deciding on a fix |
| Read-only trial misses a write path | Med | Block at the flow openers and again in a `SaveChanges` interceptor; T183 reviews the 64 direct-SQL call sites |
| Console merchants can add branches for free today (`POST /branches`) | Med | Limited by the entitlement once a tenant is migrated (T164) |

## Needed from you

- Nothing open. **Prices** were decided 2026-12-26: extra AribLink 1,000 EGP, cloud month
  1,000 EGP and cloud year 10,000 EGP per branch (already the discounted price). All seven
  starting prices are in `internal/catalog/service.go` and stay editable in the admin panel.
