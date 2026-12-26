// These mirror the Go API responses.
//
// IMPORTANT: the domain models (Account/License/Device/AuditLog) only carry
// `bson` tags, so encoding/json serializes them with their Go field names
// (PascalCase). Hand-written response wrappers (ClientView, Stats, Tokens)
// DO carry json tags, so those keys are lower/snake_case. Keep this in sync.

export type Provider = 'email' | 'google' | 'facebook'
export type LicenseType = 'trial' | 'paid'
export type LicenseStatus = 'active' | 'suspended' | 'expired'
export type DeviceStatus = 'active' | 'released'
export type TenantStatus = 'active' | 'suspended'

export interface Account {
  ID: string
  Email: string
  FirstName: string
  LastName: string
  Providers: Provider[] | null
  ProviderIDs: Record<string, string> | null
  Notes?: string
  CreatedAt: string
  UpdatedAt: string
}

export type ModuleKind = 'core' | 'module' | 'sub' | 'addon'

// GET /v1/admin/modules — hand-written json tags, so snake_case.
export interface ModuleDef {
  code: string
  parent?: string
  kind: ModuleKind
  valued?: boolean // carries a number (terminal seats) on License.Seats
  name_ar: string
  name_en: string
  order: number
}

export interface License {
  ID: string
  Key: string
  AccountID: string
  Type: LicenseType
  Features: string
  Modules: string[] | null
  Seats?: number // AribLink terminal count; 0/absent = desktop default
  Status: LicenseStatus
  ExpiresAt: string | null // null = perpetual
  UpdatesUntil?: string | null // null = unlimited updates (grandfathered)
  AssignedBy?: string
  Notes?: string
  CreatedAt: string
  UpdatedAt: string
}

export interface Device {
  ID: string
  LicenseID: string
  AccountID: string
  MachineID: string
  MachineName?: string
  OS?: string
  Status: DeviceStatus
  BoundAt: string
  LastSeenAt: string
  LastValidatedAt: string
  ReleasedAt: string | null
  ReleaseCount: number
  LastReleaseAt: string | null
}

export interface AuditLog {
  ID: string
  Actor: string
  Action: string
  Target?: string
  Meta?: Record<string, unknown> | null
  CreatedAt: string
  // Whom it is about; empty for a price, or for something deleted since.
  ClientID: string
  ClientName: string // the company, or the person if there is none
  ClientEmail: string
  Names: Record<string, string> // of the branches and tenants in Meta, by id
}

export interface Tenant {
  ID: string
  AccountID: string
  Name: string
  Status: TenantStatus
  DBName?: string
  // Present once the tenant is on the new license system; then its old
  // licenses, devices and bills are only history.
  Entitlement?: Entitlement
  CreatedAt: string
  UpdatedAt: string
}

// ---- License redesign: entitlement, price list, invoices (/v2) ----

export type CloudInterval = 'monthly' | 'yearly' | 'trial'

export interface Entitlement {
  Modules: string[] | null
  UpdatesUntil: string
  TrialEndsAt: string | null // null = paid
  GrantedVersion: string
  Cloud: { Interval: CloudInterval; PaidUntil: string } | null
}

export type SlotKind = 'pc' | 'ariblink'

// entitlement.BranchView — the first branch has no id until it is registered.
export interface BranchSlots {
  id: string
  name: string
  status: 'active' | 'deactivated'
  pending: boolean
  pc_slots: number
  pcs_in_use: number
  ariblink_slots: number
}

export interface BranchDevice {
  ID: string
  BranchID: string // empty while the first branch is not registered
  MachineID: string
  MachineName: string
  OS: string
  Status: DeviceStatus
  BoundAt: string
  LastSeenAt: string
  ReleasedAt: string | null
  ReleasedBy?: 'app' | 'admin' | 'move'
}

// GET /v2/admin/tenants/{id}/entitlement, and the answer to every change.
export interface EntitlementView {
  tenant_id: string
  entitlement: Entitlement
  trial: 'none' | 'active' | 'ended'
  updates_included_until: string // the later of paid updates and cloud
  cloud: SubscriptionSummary
  branches: BranchSlots[]
  devices: BranchDevice[] // active, and released in the last 30 days
}

export interface Release {
  version: string
  publishedAtUtc: string
  critical: boolean
}

export type ItemCode =
  | 'base_package'
  | 'extra_branch'
  | 'extra_pc'
  | 'extra_ariblink'
  | 'updates_year'
  | 'cloud_branch_month'
  | 'cloud_branch_year'
  | 'old_bill' // a bill of the old system, shown as an invoice

export interface CatalogItem {
  Code: ItemCode
  Amount: number | null // minor units; null = no price yet, cannot be invoiced
  Currency: string
  UpdatedAt: string
}

export interface InvoiceLine {
  Code: ItemCode
  Qty: number // cloud: months or years
  UnitAmount: number // minor units
  BranchID: string
  BranchName: string
  PeriodStart: string | null
  PeriodEnd: string | null // set = the days left of a running cloud period, or an old bill's end
}

export interface Invoice {
  ID: string
  Number: number
  TenantID: string
  Lines: InvoiceLine[]
  Total: number // minor units
  Currency: string
  Status: 'pending' | 'paid' | 'cancelled'
  Notes: string
  CreatedBy: string
  PaidAt: string | null
  AppliedAt: string | null // null on a paid invoice = did not take effect yet
  CreatedAt: string
}

export interface OrderLine {
  code: ItemCode
  qty: number
  branch_id?: string
  branch_name?: string
}

export interface InvoicePreview {
  lines: InvoiceLine[]
  total: number
  currency: string
}

export interface SettleResult {
  invoice: Invoice
  apply_err: string
  provisioned: boolean
  provision_err: string
}

export type BillStatus = 'paid' | 'void'
export type SubscriptionState = 'none' | 'active' | 'expiring' | 'grace' | 'expired'

export interface Bill {
  ID: string
  TenantID: string
  Amount: number // minor units (e.g. piasters)
  Currency: string
  StartsAt: string
  EndsAt: string
  Status: BillStatus
  VoidReason?: string
  Notes?: string
  CreatedBy: string
  Source: string
  CreatedAt: string
  UpdatedAt: string
}

// Summary carries json tags -> snake_case keys (api/internal/billing.Summary).
export interface SubscriptionSummary {
  state: SubscriptionState
  ends_at: string
  grace_until: string
  days_left: number
}

// CreateBillResult carries json tags -> snake_case keys.
export interface CreateBillResult {
  bill: Bill
  provisioned: boolean
  provision_err: string
  summary: SubscriptionSummary
}

export interface TenantBills {
  bills: Bill[] | null
  summary: SubscriptionSummary
}

// ClientView carries json tags -> lowercase keys.
export interface ClientView {
  account: Account
  licenses: License[]
  devices: Device[]
  tenants: Tenant[]
}

// Stats carries json tags -> snake_case keys.
export interface Stats {
  clients: number
  licenses_active: number
  licenses_suspended: number
  licenses_trial: number
  licenses_paid: number
  devices_active: number
  licenses_expiring_30d: number
}

// TenantDeletionResult carries json tags -> snake_case keys.
export interface TenantDeletionResult {
  tenant_id: string
  branches_deleted: number
  devices_deleted: number
  company_deleted: boolean
  db_dropped: boolean
}

// tenant.DBDropResult — central DB dropped, tenant registry left intact.
export interface TenantDBDropResult {
  tenant_id: string
  db_name: string
  dropped: boolean
}

// rollout.TenantState — one tenant's line in a schema report / rollout run.
export interface TenantSchemaState {
  tenant_id: string
  db_name: string
  schema_version: number
  rollout_status: string // model.RolloutStatus: idle | migrating | failed
  rollout_error?: string
}

// rollout.Report — the fleet's mixed-version view (E3).
export interface SchemaReport {
  target_version: number
  tenants: TenantSchemaState[] | null
  by_version: Record<string, number> | null
  failed: string[] | null
  unreachable_shards?: string[] | null
}

export interface Session {
  access_token: string
  refresh_token: string
  expires_in: number
  account_id: string
  email: string
}

/** A client whose sync stopped and whose central data is still there. */
export interface LapsedCloudData {
  tenant_id: string
  account_id: string
  name: string
  email: string
  stopped_at: string
  kept_until: string
  week_sent_at: string | null // the warning 7 days before
  day_sent_at: string | null // and 1 day before
  uncertain: boolean // a warning was started, nobody knows if it arrived
  unfinished: boolean // a deletion was started and did not end well
  awaiting_payment: boolean
  deletable: boolean
}
