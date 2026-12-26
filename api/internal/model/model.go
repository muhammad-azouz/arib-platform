// Package model holds the domain types persisted in MongoDB.
package model

import "time"

// Provider identifies an authentication method linked to an account.
type Provider string

const (
	ProviderEmail    Provider = "email"
	ProviderGoogle   Provider = "google"
	ProviderFacebook Provider = "facebook"
)

// LicenseType distinguishes a free trial from a paid/assigned license.
type LicenseType string

const (
	LicenseTrial LicenseType = "trial"
	LicensePaid  LicenseType = "paid"
)

// LicenseStatus is the admin-controlled lifecycle of a license.
type LicenseStatus string

const (
	LicenseActive    LicenseStatus = "active"
	LicenseSuspended LicenseStatus = "suspended"
	LicenseExpired   LicenseStatus = "expired"
)

// DeviceStatus reflects whether a device currently holds the license seat.
type DeviceStatus string

const (
	DeviceActive   DeviceStatus = "active"
	DeviceReleased DeviceStatus = "released"
)

// Account is a client (business owner) who owns licenses.
type Account struct {
	ID          string            `bson:"_id"`
	Email       string            `bson:"email"`
	FirstName   string            `bson:"first_name"`
	LastName    string            `bson:"last_name"`
	Providers   []Provider        `bson:"providers"`
	ProviderIDs map[string]string `bson:"provider_ids,omitempty"` // provider -> external subject id
	Notes       string            `bson:"notes,omitempty"`        // admin notes (replaces ad-hoc notes)
	// HasBeenMember durably marks that this account was invited as a
	// non-owner member of some tenant at least once. Set in
	// tenant.Service.InviteMember and never cleared — TenantMember rows are
	// hard-deleted on revoke, so this is the only surviving signal that
	// stops a (possibly since-revoked) member from self-serve creating
	// their own tenant via Register, a path meant only for owner signups.
	HasBeenMember bool      `bson:"has_been_member,omitempty"`
	CreatedAt     time.Time `bson:"created_at"`
	UpdatedAt     time.Time `bson:"updated_at"`
}

// License is a single-device seat owned by an account.
type License struct {
	ID        string      `bson:"_id"`
	Key       string      `bson:"key"`
	AccountID string      `bson:"account_id"`
	Type      LicenseType `bson:"type"`
	Features  string      `bson:"features"`
	Modules   []string    `bson:"modules,omitempty"`
	// Seats is the AribLink terminal count, written to the token as
	// "ariblink=N" when the ariblink module is granted. 0 = the desktop's
	// built-in default.
	Seats     int           `bson:"seats,omitempty"`
	Status    LicenseStatus `bson:"status"`
	ExpiresAt *time.Time    `bson:"expires_at,omitempty"` // nil = perpetual
	// UpdatesUntil ends the update-entitlement window (maintenance model,
	// desktop/tasks/spec-app-updates.md): releases published before it stay
	// installable forever; later ones need a paid extension. nil = unlimited
	// (grandfathered pre-entitlement licenses). Independent of ExpiresAt.
	UpdatesUntil *time.Time `bson:"updates_until,omitempty"`
	AssignedBy   string     `bson:"assigned_by,omitempty"` // admin email, empty for trial
	Notes        string     `bson:"notes,omitempty"`
	// Source/ExternalRef are a forward seam for Phase-2 billing issuance
	// (provider webhooks); Phase 1 only writes signup_trial/manual_admin and
	// leaves ExternalRef empty.
	Source      string    `bson:"source,omitempty"`
	ExternalRef string    `bson:"external_ref,omitempty"`
	CreatedAt   time.Time `bson:"created_at"`
	UpdatedAt   time.Time `bson:"updated_at"`
}

// Device is the binding of a license to one physical machine.
type Device struct {
	ID              string       `bson:"_id"`
	LicenseID       string       `bson:"license_id"`
	AccountID       string       `bson:"account_id"`
	MachineID       string       `bson:"machine_id"`
	MachineName     string       `bson:"machine_name,omitempty"`
	OS              string       `bson:"os,omitempty"`
	Status          DeviceStatus `bson:"status"`
	BoundAt         time.Time    `bson:"bound_at"`
	LastSeenAt      time.Time    `bson:"last_seen_at"`
	LastValidatedAt time.Time    `bson:"last_validated_at"`
	ReleasedAt      *time.Time   `bson:"released_at,omitempty"`
	ReleaseCount    int          `bson:"release_count"`
	LastReleaseAt   *time.Time   `bson:"last_release_at,omitempty"`
}

// TrialLedger records that a machine has already consumed a free trial,
// independent of which account it was under (anti-abuse).
type TrialLedger struct {
	MachineID string    `bson:"_id"`
	AccountID string    `bson:"account_id"`
	UsedAt    time.Time `bson:"used_at"`
	// TenantID is the trial the machine used. Empty on records written by the
	// old license system.
	TenantID string `bson:"tenant_id,omitempty"`
}

// OTP is a one-time email login code (hashed at rest).
type OTP struct {
	ID        string    `bson:"_id"`
	Email     string    `bson:"email"`
	CodeHash  string    `bson:"code_hash"`
	Attempts  int       `bson:"attempts"`
	ExpiresAt time.Time `bson:"expires_at"`
	CreatedAt time.Time `bson:"created_at"`
}

// Session is a refresh-token record for a logged-in device (token hashed).
type Session struct {
	ID         string    `bson:"_id"`
	AccountID  string    `bson:"account_id"`
	TokenHash  string    `bson:"token_hash"`
	MachineID  string    `bson:"machine_id,omitempty"`
	CreatedAt  time.Time `bson:"created_at"`
	ExpiresAt  time.Time `bson:"expires_at"`
	LastUsedAt time.Time `bson:"last_used_at"`
}

// OAuthExchange is a short-lived one-time code handed to the desktop loopback
// listener after a successful browser OAuth, swapped for a real session.
type OAuthExchange struct {
	Code      string    `bson:"_id"`
	AccountID string    `bson:"account_id"`
	ExpiresAt time.Time `bson:"expires_at"`
}

// AuditLog records sensitive admin/client actions.
type AuditLog struct {
	ID        string         `bson:"_id"`
	Actor     string         `bson:"actor"` // email or account id
	Action    string         `bson:"action"`
	Target    string         `bson:"target,omitempty"`
	Meta      map[string]any `bson:"meta,omitempty"`
	CreatedAt time.Time      `bson:"created_at"`
}

// ---------------------------------------------------------------------------
// Multi-tenant registry (control plane for the centralized sync architecture).
// Company/Branch IDs are SQL-Server uniqueidentifier GUIDs (lowercase string
// form): the cloud mints them, or adopts the tenant's existing local GUIDs
// when a standalone install subscribes. They flow into every tenant DB as FKs.
// ---------------------------------------------------------------------------

// TenantStatus is the admin/subscription-controlled lifecycle of a tenant.
type TenantStatus string

const (
	TenantActive    TenantStatus = "active"
	TenantSuspended TenantStatus = "suspended"
)

// BranchStatus reflects whether a branch is licensed for use.
type BranchStatus string

const (
	BranchActive      BranchStatus = "active"
	BranchDeactivated BranchStatus = "deactivated"
)

// RolloutStatus tracks where a tenant's central DB is in a fleet schema
// rollout (roadmap E3).
type RolloutStatus string

const (
	RolloutIdle      RolloutStatus = "idle"      // at the recorded schema_version, nothing pending
	RolloutMigrating RolloutStatus = "migrating" // a migrate call is in flight
	RolloutFailed    RolloutStatus = "failed"    // last migrate failed; retried on the next rollout
)

// ShardStatus is the operational state of a sync shard.
type ShardStatus string

const (
	ShardActive   ShardStatus = "active"
	ShardDraining ShardStatus = "draining"
)

// Shard is one gateway process + the SQL instance it fronts. The control plane
// only stores the gateway URL; the connection string stays gateway-side
// (SQL_CS_TEMPLATE env), so moving a shard's SQL to an elastic pool is pure ops.
type Shard struct {
	ID         string      `bson:"_id"`
	GatewayURL string      `bson:"gateway_url"`
	Status     ShardStatus `bson:"status"`
	CreatedAt  time.Time   `bson:"created_at"`
	UpdatedAt  time.Time   `bson:"updated_at"`
}

// Tenant is the multi-tenant subscription unit owned by an account. DBName is
// the tenant's central DB on the single sync server; it stays empty until the
// tenant subscribes to sync and a central DB is provisioned (sync is optional).
type Tenant struct {
	ID        string       `bson:"_id"` // tnt_...
	AccountID string       `bson:"account_id"`
	Name      string       `bson:"name"` // business display name
	Status    TenantStatus `bson:"status"`
	Plan      string       `bson:"plan,omitempty"`     // subscription plan code; empty = standalone
	DBName    string       `bson:"db_name,omitempty"`  // central DB; set on sync provisioning
	ShardID   string       `bson:"shard_id,omitempty"` // assigned shard; empty = unassigned (legacy)
	CreatedAt time.Time    `bson:"created_at"`
	UpdatedAt time.Time    `bson:"updated_at"`

	// --- Schema-version registry (roadmap E3) ---
	// SchemaVersion is the last version the gateway verified applied to this
	// tenant's central DB; 0 = never provisioned. The fleet rollout updates
	// these via the gateway's ops API. It is on the SyncScope.SchemaVersion
	// scale — the same one /healthz advertises, which is the only thing it is
	// ever compared against. Rows written before 2026-08-08 instead hold an EF
	// migration count (~37) and self-correct on the next rollout.
	SchemaVersion   int           `bson:"schema_version,omitempty"`
	RolloutStatus   RolloutStatus `bson:"rollout_status,omitempty"`
	RolloutError    string        `bson:"rollout_error,omitempty"`    // last failure detail
	RolloutAttempts int           `bson:"rollout_attempts,omitempty"` // failed-migrate counter
	RolloutAt       time.Time     `bson:"rollout_at,omitempty"`       // last rollout touch

	// Roles are the tenant's owner-authored custom roles for invited members
	// (console RBAC, spec-console-rbac D1). Embedded rather than a separate
	// collection — see TenantRole's doc comment for why.
	Roles []TenantRole `bson:"roles,omitempty"`

	// Entitlement is what the tenant owns. It is also the switch between the
	// two licensing systems: nil means the tenant is still on License/Bill.
	// The json tag keeps the name and only hides it while nil, so responses
	// for those tenants do not change.
	Entitlement *Entitlement `bson:"entitlement,omitempty" json:",omitempty"`

	// NamePlaceholder is set when a PC was activated before the merchant named
	// anything. Registering the company replaces the name and clears it.
	NamePlaceholder bool `bson:"name_placeholder,omitempty" json:"-"`

	// OnePerAccount is set on tenants registered since an account may own only
	// one. A unique index on it settles two registrations at the same moment.
	// Older tenants do not have it: their accounts may own several.
	OnePerAccount bool `bson:"one_per_account,omitempty" json:"-"`

	// CloudData follows the central database after cloud ended. Nil = nothing
	// happened to it yet.
	CloudData *CloudData `bson:"cloud_data,omitempty" json:"-"`
}

// CloudData is what was done about the central database of a tenant whose cloud
// ended: the warnings, and its deletion. The dates themselves are derived, see
// billing.RetentionOf.
type CloudData struct {
	// StoppedAt is when sync stopped, for the warnings below. If the tenant
	// renewed since, that date is another one and they no longer count.
	StoppedAt time.Time     `bson:"stopped_at"`
	Week      *CloudWarning `bson:"week,omitempty"` // 7 days left
	Day       *CloudWarning `bson:"day,omitempty"`  // 1 day left

	// DeletingAt is written just before the database is deleted, and DeletedAt
	// after it. Only the first means that the last try failed or was cut off, so
	// nobody knows whether the data is still there.
	DeletingAt *time.Time `bson:"deleting_at,omitempty"`
	DeletedAt  *time.Time `bson:"deleted_at,omitempty"`
	// DeletedStop is the StoppedAt the deletion belongs to.
	DeletedStop *time.Time `bson:"deleted_stop,omitempty"`
}

// CloudWarning is one email. Claimed is written before it is sent, so two
// servers never both send it; if the server stops in between, SentAt stays nil
// and it is not sent again.
type CloudWarning struct {
	ClaimedAt time.Time  `bson:"claimed_at"`
	SentAt    *time.Time `bson:"sent_at,omitempty"`
}

// Entitlement is everything a tenant has paid for (tasks/spec-license-redesign.md).
// The rules that read it live in package entitlement.
type Entitlement struct {
	Modules        []string           `bson:"modules"` // Catalog codes, without ariblink (sold as slots)
	UpdatesUntil   time.Time          `bson:"updates_until"`
	TrialEndsAt    *time.Time         `bson:"trial_ends_at,omitempty"`   // nil = paid
	GrantedVersion string             `bson:"granted_version,omitempty"` // free fix for this tenant; empty = none
	Cloud          *CloudSubscription `bson:"cloud,omitempty"`           // nil = never had cloud
	PendingBranch  *PendingBranch     `bson:"pending_branch,omitempty"`  // nil = nothing left to claim

	// MigratedAt is when the tenant came from the old license system. Nil for
	// tenants that started on this one.
	MigratedAt *time.Time `bson:"migrated_at,omitempty" json:"-"`

	// AppliedLines are the invoice lines that already changed this entitlement.
	// Each is written in the same update as its effect, which is what makes
	// applying an invoice twice harmless.
	AppliedLines []string `bson:"applied_lines,omitempty" json:"-"`
}

// CloudInterval is how often a cloud subscription renews.
type CloudInterval string

const (
	CloudMonthly CloudInterval = "monthly"
	CloudYearly  CloudInterval = "yearly"
	// CloudTrial marks the free cloud a merchant can turn on during the trial.
	// It stays free, and ends on the same date, if they pay the base package
	// first. Buying cloud replaces it with a paid interval.
	CloudTrial CloudInterval = "trial"
)

// CloudSubscription is the tenant's sync subscription.
type CloudSubscription struct {
	Interval  CloudInterval `bson:"interval"`
	PaidUntil time.Time     `bson:"paid_until"`
}

// PendingBranch holds the slots of a paid first branch that has no Branch row
// yet. The first PC to register its local branch takes them.
type PendingBranch struct {
	PCSlots       int `bson:"pc_slots"`
	AribLinkSlots int `bson:"ariblink_slots"`

	// Claim is the branch that is taking these slots. It is stored first, so a
	// claim that stops halfway can be finished by whoever comes next.
	Claim *Branch `bson:"claim,omitempty" json:"-"`

	// SlotRev works as Branch.SlotRev, until the branch exists.
	SlotRev int64 `bson:"slot_rev,omitempty" json:"-"`
}

// MemberRole is a TenantMember's permission level within a tenant.
type MemberRole string

const (
	RoleOwner  MemberRole = "owner"  // the tenant's original creator; can't be revoked (T13)
	RoleMember MemberRole = "member" // invited (T14); scope of what a member can do is still just "console access"
)

// TenantMember grants an Account access to a Tenant, replacing a direct
// Tenant.AccountID comparison as the authorization source for every
// /tenants/{id}/** route (T13, roadmap Phase D). One row per (tenant,
// account) — see the unique index in store.EnsureIndexes. Every tenant has
// exactly one RoleOwner row, created alongside the Tenant itself
// (tenant.Service.Register) or, for tenants that predate this model,
// backfilled once from Tenant.AccountID (tenant.Service.BackfillOwnerMembers).
//
// RoleID, BranchIDs, InvitedAt and AcceptedAt support console RBAC (spec
// tasks/spec-console-rbac.md, D1/D4/D6). They are empty for the owner row,
// which stays the hard-coded RoleOwner constant — always every permission,
// unscoped, never assigned a TenantRole.
type TenantMember struct {
	ID        string     `bson:"_id"` // mem_...
	TenantID  string     `bson:"tenant_id"`
	AccountID string     `bson:"account_id"`
	Role      MemberRole `bson:"role"`
	RoleID    string     `bson:"role_id,omitempty"`    // Tenant.Roles[i].ID this member is assigned; empty for owner
	BranchIDs []string   `bson:"branch_ids,omitempty"` // allowlist; empty = every branch (D4)
	InvitedBy string     `bson:"invited_by,omitempty"` // account id of the inviting owner; empty for the owner row itself
	CreatedAt time.Time  `bson:"created_at"`
	InvitedAt time.Time  `bson:"invited_at,omitempty"`
	// AcceptedAt is nil until the member's first authenticated request on
	// this tenant (D6) — "pending" is derived from AcceptedAt == nil rather
	// than tracked as a separate status field.
	AcceptedAt *time.Time `bson:"accepted_at,omitempty"`
}

// TenantRole is an owner-authored, per-tenant permission set (spec
// tasks/spec-console-rbac.md, D1/D3), embedded on Tenant.Roles rather than
// stored in its own collection: a tenant has a handful of roles, they are
// never queried independently of their tenant, and both authorization
// choke points (tenant.owned, hq.resolveGateway) already load the tenant
// document on every request, so embedding costs nothing beyond what is
// already fetched. Name uniqueness is an application check, not a unique
// index, since the array has no index of its own.
type TenantRole struct {
	ID          string    `bson:"id"`          // rol_...
	Name        string    `bson:"name"`        // owner-authored, unique per tenant (app-checked)
	Permissions []string  `bson:"permissions"` // codes from the perm package's catalog (spec D3); >= 1
	CreatedAt   time.Time `bson:"created_at"`
	UpdatedAt   time.Time `bson:"updated_at"`
}

// BillStatus is the lifecycle of a recorded subscription payment.
type BillStatus string

const (
	BillPaid BillStatus = "paid"
	BillVoid BillStatus = "void"
)

// Bill is one recorded subscription payment covering a period on a tenant.
// Created already-paid — the owner records money actually received (manual
// today; Source/ExternalRef are a forward seam for a future payment-gateway
// webhook, mirroring License's same seam). Never deleted; mistakes are voided
// (Status flips to BillVoid, VoidReason recorded) so the audit trail is
// append-only. Subscription state is derived from paid bills at read time
// (see package billing) — Bill itself carries no state field.
type Bill struct {
	ID          string     `bson:"_id"` // bil_...
	TenantID    string     `bson:"tenant_id"`
	Amount      int64      `bson:"amount"`   // minor units (e.g. piasters)
	Currency    string     `bson:"currency"` // ISO code, e.g. "EGP"
	StartsAt    time.Time  `bson:"starts_at"`
	EndsAt      time.Time  `bson:"ends_at"`
	Status      BillStatus `bson:"status"`
	VoidReason  string     `bson:"void_reason,omitempty"`
	Notes       string     `bson:"notes,omitempty"`
	CreatedBy   string     `bson:"created_by"`             // admin email
	Source      string     `bson:"source"`                 // "manual_admin" today; gateway ids later
	ExternalRef string     `bson:"external_ref,omitempty"` // gateway txn id, future
	CreatedAt   time.Time  `bson:"created_at"`
	UpdatedAt   time.Time  `bson:"updated_at"`
}

// Price list codes. Each one is a line an invoice can carry.
const (
	ItemBasePackage      = "base_package"
	ItemExtraBranch      = "extra_branch"
	ItemExtraPC          = "extra_pc"
	ItemExtraAribLink    = "extra_ariblink"
	ItemUpdatesYear      = "updates_year"
	ItemCloudBranchMonth = "cloud_branch_month"
	ItemCloudBranchYear  = "cloud_branch_year"

	// ItemOldBill is a Bill of the old system shown as an invoice line. It is not
	// in the price list, and its effect is already in the entitlement.
	ItemOldBill = "old_bill"
)

// CatalogItem is one line of the price list (not to be confused with Catalog,
// the module list).
type CatalogItem struct {
	Code      string    `bson:"_id"`
	Amount    *int64    `bson:"amount"`   // minor units (e.g. piasters); nil = no price yet, cannot be ordered
	Currency  string    `bson:"currency"` // ISO code, e.g. "EGP"
	UpdatedAt time.Time `bson:"updated_at"`
}

// InvoiceStatus is where an invoice is in its life. Paid and cancelled are
// both final.
type InvoiceStatus string

const (
	InvoicePending   InvoiceStatus = "pending"
	InvoicePaid      InvoiceStatus = "paid"
	InvoiceCancelled InvoiceStatus = "cancelled"
)

// Who made an invoice (Invoice.Source).
const (
	InvoiceByAdmin   = "manual_admin"
	InvoiceByConsole = "console"  // ordered by the merchant
	InvoiceFromBill  = "old_bill" // copied from a Bill by the migration; ExternalRef is its id
)

// Invoice is a priced order. Paying it grows the tenant's entitlement
// (entitlement.ApplyInvoice). A paid invoice without AppliedAt is one whose
// effect is not complete yet and can be applied again safely.
type Invoice struct {
	ID          string        `bson:"_id"`    // inv_...
	Number      int64         `bson:"number"` // running number shown to people
	TenantID    string        `bson:"tenant_id"`
	Lines       []InvoiceLine `bson:"lines"`
	Total       int64         `bson:"total"`    // minor units (e.g. piasters)
	Currency    string        `bson:"currency"` // ISO code, e.g. "EGP"
	Status      InvoiceStatus `bson:"status"`
	Notes       string        `bson:"notes,omitempty"`
	CreatedBy   string        `bson:"created_by"`             // email of the admin, or of the merchant who ordered
	Source      string        `bson:"source"`                 // InvoiceByAdmin or InvoiceByConsole; "gateway" later
	ExternalRef string        `bson:"external_ref,omitempty"` // gateway txn id, future
	// PaidAt is written before anything is applied, and every date the invoice
	// grants is counted from it, so applying late or twice gives the same dates.
	PaidAt    *time.Time `bson:"paid_at,omitempty"`
	AppliedAt *time.Time `bson:"applied_at,omitempty"` // written last, once every line took effect
	// OrderKey says what was ordered, so the same order is recognised while its
	// invoice is still open (billing.PlaceOrder).
	OrderKey  string    `bson:"order_key,omitempty" json:"-"`
	CreatedAt time.Time `bson:"created_at"`
	UpdatedAt time.Time `bson:"updated_at"`
}

// InvoiceLine is one priced item. UnitAmount is copied from the price list
// when the invoice is issued and never follows it afterwards.
type InvoiceLine struct {
	Code       string `bson:"code"`
	Qty        int    `bson:"qty"` // for cloud lines: months or years
	UnitAmount int64  `bson:"unit_amount"`
	// BranchID is the branch the line is for. On an extra_branch line it is the
	// id the new branch will get. Empty on tenant-wide lines, and on the cloud
	// line of a first branch that is not registered yet.
	BranchID   string `bson:"branch_id,omitempty"`
	BranchName string `bson:"branch_name,omitempty"` // as it was when issued
	// PeriodStart/PeriodEnd are set on the cloud line of a branch added
	// mid-period: it pays for the days left and does not extend the
	// subscription. Every other cloud line extends it by Qty. An ItemOldBill
	// line has the period of its bill.
	PeriodStart *time.Time `bson:"period_start,omitempty"`
	PeriodEnd   *time.Time `bson:"period_end,omitempty"`
}

// Company is cloud-authoritative company info, pulled by the app at
// activation/login and cached locally; never DMS-synced.
type Company struct {
	ID        string    `bson:"_id"` // GUID (matches the tenant DB row)
	TenantID  string    `bson:"tenant_id"`
	Name      string    `bson:"name"`
	Phone     string    `bson:"phone,omitempty"`
	Address   string    `bson:"address,omitempty"`
	TaxNumber string    `bson:"tax_number,omitempty"`
	CreatedAt time.Time `bson:"created_at"`
	UpdatedAt time.Time `bson:"updated_at"`
}

// Branch is a licensed branch of a company. Seats is the per-branch PC
// limit; adding/deactivating a branch is a licensing event.
type Branch struct {
	ID        string       `bson:"_id"` // GUID (matches the tenant DB row)
	TenantID  string       `bson:"tenant_id"`
	CompanyID string       `bson:"company_id"`
	Name      string       `bson:"name"`
	Phone1    string       `bson:"phone1,omitempty"`  // required on the POS branch; printed on receipts
	Phone2    string       `bson:"phone2,omitempty"`  // optional
	Phone3    string       `bson:"phone3,omitempty"`  // optional
	Address   string       `bson:"address,omitempty"` // required on the POS branch; printed on receipts
	Seats     int          `bson:"seats"`
	Status    BranchStatus `bson:"status"`
	CreatedAt time.Time    `bson:"created_at"`
	UpdatedAt time.Time    `bson:"updated_at"`

	// LastSyncAt is the control plane's copy of the branch's last completed
	// sync round, stamped by the gateway's sync-completed callback. The tenant
	// central DB's SyncActivity table is the source of truth; this copy lets
	// branch-health reads skip a gateway round-trip. Nil = never synced.
	LastSyncAt *time.Time `bson:"last_sync_at,omitempty"`

	// AribLinkSlots is how many AribLink terminals the branch may pair. 0 =
	// never set, which counts as the default (entitlement.AribLinkSlots).
	AribLinkSlots int `bson:"ariblink_slots,omitempty" json:",omitempty"`

	// AppliedLines are the invoice lines and slot moves that already added slots
	// here (see Entitlement.AppliedLines).
	AppliedLines []string `bson:"applied_lines,omitempty" json:"-"`

	// SlotRev goes up each time a PC takes a slot. An admin lowers the slot count
	// only if it did not change since the PCs were counted.
	SlotRev int64 `bson:"slot_rev,omitempty" json:"-"`

	// SlotMove is a slot that left this branch and has not reached its new one
	// yet. It is stored in the same update that takes the slot away.
	SlotMove *SlotMove `bson:"slot_move,omitempty" json:"-"`

	// FromPending marks the branch that took the tenant's PendingBranch. PCs
	// that were waiting for it keep the slots they already hold.
	FromPending bool `bson:"from_pending,omitempty" json:"-"`

	// ActiveDevices is the live count of seats currently in use. It is computed
	// in GetBundle and never persisted (bson:"-"); it serializes as JSON
	// "ActiveDevices", matching the no-json-tags PascalCase convention the
	// console mirrors.
	ActiveDevices int `bson:"-"`
}

// SlotMove is one paid slot on its way from one branch to another. It carries
// all that is needed to finish the move, also by someone else.
type SlotMove struct {
	ID       string `bson:"id"`
	Kind     string `bson:"kind"` // entitlement.SlotKind
	ToBranch string `bson:"to_branch"`
	OldFrom  int    `bson:"old_from"` // slots the source had before
	Actor    string `bson:"actor"`
	Reason   string `bson:"reason"`
}

// ReleasedBy records who freed a branch seat.
type ReleasedBy string

const (
	ReleasedByApp   ReleasedBy = "app"
	ReleasedByAdmin ReleasedBy = "admin"
	// ReleasedByMove means the PC took a slot in another branch instead. It
	// does not count toward the release limit.
	ReleasedByMove ReleasedBy = "move"
)

// BranchDevice binds one PC to a branch seat (the multi-tenant counterpart of
// Device, which binds a machine to a standalone license). BranchID is empty
// while the PC waits for the tenant's PendingBranch to be claimed.
type BranchDevice struct {
	ID          string       `bson:"_id"` // bdv_...
	TenantID    string       `bson:"tenant_id"`
	BranchID    string       `bson:"branch_id"`
	MachineID   string       `bson:"machine_id"`
	MachineName string       `bson:"machine_name,omitempty"`
	OS          string       `bson:"os,omitempty"`
	Status      DeviceStatus `bson:"status"` // active | released
	BoundAt     time.Time    `bson:"bound_at"`
	LastSeenAt  time.Time    `bson:"last_seen_at"`
	ReleasedAt  *time.Time   `bson:"released_at,omitempty"`
	ReleasedBy  ReleasedBy   `bson:"released_by,omitempty" json:",omitempty"`

	// SlotKey names the numbered slot this PC holds (entitlement.Slots). A
	// unique index gives each one to a single active PC. Empty on tenants
	// without an entitlement.
	SlotKey string `bson:"slot_key,omitempty" json:"-"`

	// FromLicense marks a binding that the migration made from an active Device.
	// If the tenant goes back to the old system the Device is what counts again,
	// and this is only a copy.
	FromLicense bool `bson:"from_license,omitempty" json:"-"`
}
