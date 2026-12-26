import { useEffect } from 'react'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError, session } from './api'
import { qk } from './query'
import type {
  AckConflictsInput,
  BulkUpdateCustomersInput,
  BulkUpdateSuppliersInput,
  Bundle,
  BranchStatus,
  CustomerDebtFilter,
  CustomerEditInput,
  InventoryStatusFilter,
  Member,
  NewCustomerInput,
  NewOrderInput,
  NewProductInput,
  NewSupplierInput,
  LicenseOrderLine,
  PriceChangeInput,
  PromotionInput,
  PromotionStatusFilter,
  ReportSort,
  RoleView,
  ShiftStatusFilter,
  PosRoleInput,
  StaffInput,
  SupplierDebtFilter,
  SupplierEditInput,
  Tenant,
} from './types'

/** All tenants owned by the signed-in account. */
export function useTenants() {
  return useQuery({ queryKey: qk.tenants, queryFn: api.listTenants })
}

/** The signed-in account itself — used to tell "am I this tenant's owner". */
export function useMe() {
  return useQuery({ queryKey: qk.me, queryFn: api.me })
}

/**
 * The tenant activation bundle (tenant + company + branches). Shared by the
 * completion gate, the setup wizard, and the overview — TanStack Query dedupes
 * them onto one fetch via the `qk.bundle(id)` key.
 */
export function useBundle(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.bundle(tenantId ?? ''),
    queryFn: () => api.bundle(tenantId as string),
    enabled: !!tenantId,
  })
}

/**
 * Bills + derived subscription state (Phase 10 billing). Powers the billing
 * page, the Overview banner/card, and the alert bell — all via this one
 * shared query key so a bill change (recorded in the admin app) shows up
 * everywhere on the next refetch.
 */
export function useSubscription(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.subscription(tenantId ?? ''),
    queryFn: () => api.subscription(tenantId as string),
    enabled: !!tenantId,
  })
}

// The admin panel changes these (a payment, an extra slot) while the merchant
// has the page open, so they are read again on every visit and window focus.
const alwaysFresh = { staleTime: 0, refetchOnWindowFocus: true } as const

/** Trial, updates, cloud and slots. Only for tenants with an Entitlement. */
export function useEntitlement(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.entitlement(tenantId ?? ''),
    queryFn: () => api.entitlement(tenantId as string),
    enabled: !!tenantId,
    ...alwaysFresh,
  })
}

/** The PCs that hold a slot, in the branches the member may see. */
export function useEntitlementDevices(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.entitlementDevices(tenantId ?? ''),
    queryFn: () => api.entitlementDevices(tenantId as string),
    enabled: !!tenantId,
    ...alwaysFresh,
  })
}

/** Every invoice of the tenant, newest first. */
export function useInvoices(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.invoices(tenantId ?? ''),
    queryFn: () => api.invoices(tenantId as string),
    enabled: !!tenantId,
    ...alwaysFresh,
  })
}

/** What the tenant can order now, with prices. */
export function useOrderable(tenantId: string) {
  return useQuery({
    queryKey: qk.orderable(tenantId),
    queryFn: () => api.orderable(tenantId),
    staleTime: 0,
  })
}

/** The server's price for an order; null = nothing to price yet. Never cached. */
export function useOrderQuote(tenantId: string, line: LicenseOrderLine | null) {
  return useQuery({
    queryKey: [...qk.license(tenantId), 'quote', line] as const,
    queryFn: () => api.previewOrder(tenantId, line ? [line] : []),
    enabled: !!line,
    staleTime: 0,
    gcTime: 0,
    retry: false,
  })
}

export function usePlaceOrder(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ lines, expectedTotal }: { lines: LicenseOrderLine[]; expectedTotal: number }) =>
      api.placeOrder(tenantId, lines, expectedTotal),
    // Also after a refusal: it usually means that something here is out of date.
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.invoices(tenantId) })
      void qc.invalidateQueries({ queryKey: qk.orderable(tenantId) })
    },
  })
}

/** Turns on the free cloud of the trial, or retries setting it up. */
export function useStartTrialCloud(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => api.startTrialCloud(tenantId),
    // Also after a failure: cloud may be on with only its database missing.
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.license(tenantId) })
      void qc.invalidateQueries({ queryKey: qk.subscription(tenantId) })
      void qc.invalidateQueries({ queryKey: qk.bundle(tenantId) })
    },
  })
}

/**
 * Tenant members (T14): who besides the owner can reach this tenant's
 * console. Any member may list; InviteMember/RevokeMember are owner-only
 * server-side — the UI hides those actions for a non-owner via useMe, but
 * the 403 is the real gate.
 */
export function useMembers(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.members(tenantId ?? ''),
    queryFn: () => api.listMembers(tenantId as string),
    enabled: !!tenantId,
  })
}

/**
 * Invite a member by email (`POST …/members`). Owner-only. As of T125,
 * role and branches are sent up front (the API's own role_id/branch_ids
 * stay optional server-side — T124 — but the dialog always makes both
 * required so a new member has real access from their first sign-in).
 */
export function useInviteMember(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({
      email,
      roleId,
      branchIds,
    }: {
      email: string
      roleId: string
      branchIds: string[]
    }) => api.inviteMember(tenantId, email, roleId, branchIds),
    onSuccess: (member) => {
      qc.setQueryData<Member[]>(qk.members(tenantId), (prev) =>
        prev ? [...prev, member] : prev,
      )
      void qc.invalidateQueries({ queryKey: qk.members(tenantId) })
    },
  })
}

/** Revoke a member — effective immediately (`DELETE …/members/{id}`). Owner-only. */
export function useRevokeMember(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (memberId: string) => api.revokeMember(tenantId, memberId),
    onSuccess: (_status, memberId) => {
      qc.setQueryData<Member[]>(qk.members(tenantId), (prev) =>
        prev?.filter((m) => m.id !== memberId),
      )
      void qc.invalidateQueries({ queryKey: qk.members(tenantId) })
    },
  })
}

/**
 * Reassign a member's role (+ branch allowlist, unchanged here — T123 owns
 * the picker) via `PATCH …/members/{id}`. Owner-only. Patches the one row in
 * the `qk.members` cache directly rather than invalidating, so the table
 * updates without a full refetch (T113's first acceptance criterion) — the
 * change still only takes effect for the member themselves on their next
 * request (D7), nothing to do client-side for that.
 */
export function useAssignMemberRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({
      memberId,
      roleId,
      branchIds,
    }: {
      memberId: string
      roleId: string
      branchIds: string[]
    }) => api.assignMemberRole(tenantId, memberId, roleId, branchIds),
    onSuccess: (member) => {
      qc.setQueryData<Member[]>(qk.members(tenantId), (prev) =>
        prev?.map((m) => (m.id === member.id ? member : m)),
      )
    },
  })
}

/** Custom roles for this tenant, with assigned-member counts (T112). */
export function useRoles(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.roles(tenantId ?? ''),
    queryFn: () => api.listRoles(tenantId as string),
    enabled: !!tenantId,
  })
}

/** The full permission-code catalog for the role editor's grid (T112). */
export function usePermissions(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.permissions(tenantId ?? ''),
    queryFn: () => api.permissions(tenantId as string),
    enabled: !!tenantId,
  })
}

/** Create a role — owner-only server-side (`POST …/roles`). */
export function useCreateRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ name, permissions }: { name: string; permissions: string[] }) =>
      api.createRole(tenantId, name, permissions),
    onSuccess: (role) => {
      qc.setQueryData<RoleView[]>(qk.roles(tenantId), (prev) =>
        prev ? [...prev, role] : prev,
      )
      void qc.invalidateQueries({ queryKey: qk.roles(tenantId) })
    },
  })
}

/** Rename/re-permission a role — owner-only server-side (`PUT …/roles/{id}`). */
export function useUpdateRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({
      roleId,
      name,
      permissions,
    }: {
      roleId: string
      name: string
      permissions: string[]
    }) => api.updateRole(tenantId, roleId, name, permissions),
    onSuccess: (role) => {
      qc.setQueryData<RoleView[]>(qk.roles(tenantId), (prev) =>
        prev?.map((r) => (r.id === role.id ? role : r)),
      )
      void qc.invalidateQueries({ queryKey: qk.roles(tenantId) })
      // A member holding this role picks up the new permission set on their
      // next request — the bundle (and therefore useScope/useCan) is keyed
      // per-tenant, not per-role, so it has no reason to know this changed.
      void qc.invalidateQueries({ queryKey: qk.bundle(tenantId) })
    },
  })
}

/**
 * Delete a role — owner-only server-side, refused (409, `RoleAssignedError`)
 * while any member still holds it (D8: reassign first, no cascade).
 */
export function useDeleteRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (roleId: string) => api.deleteRole(tenantId, roleId),
    onSuccess: (_status, roleId) => {
      qc.setQueryData<RoleView[]>(qk.roles(tenantId), (prev) =>
        prev?.filter((r) => r.id !== roleId),
      )
      void qc.invalidateQueries({ queryKey: qk.roles(tenantId) })
    },
  })
}

/**
 * Per-branch sync freshness (HQ read chain: API → gateway → central DB).
 * Refetches on a short interval so "synced X ago" stays honest between the
 * branch's ~5-minute sync rounds; the SSE hook invalidates it the moment a
 * round lands (slice 1).
 */
export function useBranchActivity(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.branchActivity(tenantId ?? ''),
    queryFn: () => api.branchActivity(tenantId as string),
    enabled: !!tenantId,
    refetchInterval: 60_000,
  })
}

/**
 * Branch views for the Branches dashboard: control-plane branch + health tier
 * + freshness-enveloped day snapshot. Same cadence rationale as
 * `useBranchActivity`; cached data is shown while refetching (no blanking).
 */
export function useHqBranches(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.hqBranches(tenantId ?? ''),
    queryFn: () => api.hqBranches(tenantId as string),
    enabled: !!tenantId,
    refetchInterval: 60_000,
  })
}

/** Every product group for the Catalog page's tree sidebar. */
export function useCatalogGroups(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.catalogGroups(tenantId ?? ''),
    queryFn: () => api.catalogGroups(tenantId as string),
    enabled: !!tenantId,
  })
}

export interface CatalogProductsParams {
  search?: string
  groupId?: string
  page?: number
  pageSize?: number
}

/**
 * One page of the searchable/filterable product list. `keepPreviousData`
 * keeps the last page's rows on screen while a new page/search/group loads,
 * so paging and typing a search term never blank the table.
 */
export function useCatalogProducts(
  tenantId: string | undefined,
  params: CatalogProductsParams,
) {
  return useQuery({
    queryKey: qk.catalogProducts(tenantId ?? '', params),
    queryFn: () => api.catalogProducts(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** One product's full detail: units/prices/barcodes + per-branch availability. */
export function useCatalogProduct(tenantId: string | undefined, productId: string | undefined) {
  return useQuery({
    queryKey: qk.catalogProduct(tenantId ?? '', productId ?? ''),
    queryFn: () => api.catalogProduct(tenantId as string, productId as string),
    enabled: !!tenantId && !!productId,
  })
}

/**
 * Change one or more units' prices (`PUT …/prices`, the first HQ write). On
 * success the product detail is refetched so the units table shows the new
 * numbers; the propagation panel's "has this branch synced it yet" check
 * reuses `useHqBranches`' already-live `last_sync_at` (T14's SSE), so no
 * extra invalidation is needed for chips to flip.
 */
export function useChangeProductPrices(tenantId: string, productId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (changes: PriceChangeInput[]) => api.changeProductPrices(tenantId, productId, changes),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: qk.catalogProduct(tenantId, productId) })
    },
  })
}

/**
 * Create a product (`POST …/catalog/products`, the second HQ write). On
 * success, invalidates every `catalog-products` query for this tenant
 * (TanStack Query's array-key prefix match covers every search/group/page
 * variation) so the new row appears the moment the Catalog page is revisited,
 * and `catalog-groups` too since the group's product_count changed.
 */
export function useCreateProduct(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: NewProductInput) => api.createProduct(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['catalog-products', tenantId] })
      void qc.invalidateQueries({ queryKey: qk.catalogGroups(tenantId) })
    },
  })
}

/** One page of the "by product" inventory view. */
export interface InventoryProductsParams {
  search?: string
  groupId?: string
  branchId?: string
  status?: InventoryStatusFilter
  page?: number
  pageSize?: number
}

/** Per-branch stock summary for the "by branch" inventory view. */
export function useInventoryBranches(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.inventoryBranches(tenantId ?? ''),
    queryFn: () => api.inventoryBranches(tenantId as string),
    enabled: !!tenantId,
  })
}

/** One page of the "by product" inventory view, filterable by branch/status. */
export function useInventoryProducts(
  tenantId: string | undefined,
  params: InventoryProductsParams,
) {
  return useQuery({
    queryKey: qk.inventoryProducts(tenantId ?? '', params),
    queryFn: () => api.inventoryProducts(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** One page of the needs-attention view (low/out/negative stock, severity-ordered). */
export function useInventoryAttention(
  tenantId: string | undefined,
  params: { branchId?: string; page?: number; pageSize?: number },
) {
  return useQuery({
    queryKey: qk.inventoryAttention(tenantId ?? '', params),
    queryFn: () => api.inventoryAttention(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/**
 * One product's movement history. `enabled` additionally gates on the
 * caller's own flag so the ProductDetail page's collapsible section issues
 * zero requests until opened.
 */
export function useProductMovements(
  tenantId: string | undefined,
  productId: string | undefined,
  params: { branchId?: string; from?: string; to?: string; page?: number; pageSize?: number },
  enabled: boolean,
) {
  return useQuery({
    queryKey: qk.productMovements(tenantId ?? '', productId ?? '', params),
    queryFn: () => api.productMovements(tenantId as string, productId as string, params),
    enabled: !!tenantId && !!productId && enabled,
    placeholderData: keepPreviousData,
  })
}

/** One page of the sync-conflict review log (T39), or just the unacked count for the bell (T38). */
export interface ConflictsParams {
  page?: number
  pageSize?: number
  all?: boolean
  branchId?: string
  type?: string
}

export function useConflicts(tenantId: string | undefined, params: ConflictsParams) {
  return useQuery({
    queryKey: qk.conflicts(tenantId ?? '', params),
    queryFn: () => api.conflicts(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** Acknowledge conflicts by id and/or up-to-id; clears them from every mounted view (bell + review page). */
export function useAckConflicts(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: AckConflictsInput) => api.ackConflicts(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-conflicts', tenantId] })
    },
  })
}

/**
 * Live console updates: subscribes to the tenant's SSE stream and, on
 * branch-synced, invalidates the branch-derived query keys so every mounted
 * page refetches — a desktop "Sync Now" flips the cards with no page refresh.
 * Mounted once in AppShell. Reconnection is manual (not EventSource's
 * built-in) because the access token in the URL rotates: on any error we
 * close, refresh the session, and reconnect with the fresh token.
 */
export function useTenantEvents(tenantId: string | undefined) {
  const qc = useQueryClient()
  useEffect(() => {
    if (!tenantId) return
    let es: EventSource | null = null
    let retry: number | undefined
    let stopped = false

    const connect = async (refreshFirst: boolean) => {
      if (refreshFirst) await session.refresh()
      if (stopped) return
      es = new EventSource(api.eventsUrl(tenantId))
      es.addEventListener('branch-synced', () => {
        void qc.invalidateQueries({ queryKey: qk.branchActivity(tenantId) })
        void qc.invalidateQueries({ queryKey: qk.hqBranches(tenantId) })
        // Shared 'hq-inventory' prefix covers by-branch/by-product/attention/
        // movements in one call — a POS sale or branch adjustment flips stock
        // numbers and attention rows live, same mechanism as the branch cards.
        void qc.invalidateQueries({ queryKey: ['hq-inventory', tenantId] })
        // Conflicts only change on sync rounds (ServerWins resolves them at
        // upload time), so a branch-synced event is exactly when new rows
        // can appear.
        void qc.invalidateQueries({ queryKey: ['hq-conflicts', tenantId] })
        // Report figures come from Bills the round just uploaded — same
        // moment, same mechanism.
        void qc.invalidateQueries({ queryKey: ['hq-reports', tenantId] })
        // Customer balances/purchase stats/insights all derive from the same
        // Bills/CustomerTransactions rows a sync round just uploaded.
        void qc.invalidateQueries({ queryKey: ['hq-customers', tenantId] })
        // Suppliers share the same Bills/CustomerTransactions rows, just
        // Type == Supplier — same invalidation trigger as customers above.
        void qc.invalidateQueries({ queryKey: ['hq-suppliers', tenantId] })
        // Orders are TPH Invoice rows (D6) — a branch sync round is exactly
        // when a branch's own status changes (accept/prepare/deliver) reach
        // the console (criterion 3).
        void qc.invalidateQueries({ queryKey: ['hq-orders', tenantId] })
      })
      es.onerror = () => {
        es?.close()
        window.clearTimeout(retry)
        retry = window.setTimeout(() => void connect(true), 5_000)
      }
    }
    void connect(false)

    return () => {
      stopped = true
      window.clearTimeout(retry)
      es?.close()
    }
  }, [tenantId, qc])
}

// --- Reports (slice 6): question-organized period aggregates. All four keep
// previous data so a period/filter change never blanks the view (Catalog's
// pattern); the shared 'hq-reports' key prefix is SSE-invalidated. ---

export interface ReportPeriodParams {
  from?: string
  to?: string
}

/** Period sales report: totals, tender split and gap-filled day series. */
export function useReportSales(
  tenantId: string | undefined,
  params: ReportPeriodParams & { branchId?: string },
) {
  return useQuery({
    queryKey: qk.reportSales(tenantId ?? '', params),
    queryFn: () => api.reportSales(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** One page of the period products report (top sellers by revenue/qty/profit). */
export function useReportProducts(
  tenantId: string | undefined,
  params: ReportPeriodParams & {
    branchId?: string
    groupId?: string
    sort?: ReportSort
    page?: number
    pageSize?: number
  },
) {
  return useQuery({
    queryKey: qk.reportProducts(tenantId ?? '', params),
    queryFn: () => api.reportProducts(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** Period branches comparison (registry-complete, health-decorated). */
export function useReportBranches(tenantId: string | undefined, params: ReportPeriodParams) {
  return useQuery({
    queryKey: qk.reportBranches(tenantId ?? '', params),
    queryFn: () => api.reportBranches(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** Period per-cashier report. */
export function useReportStaff(
  tenantId: string | undefined,
  params: ReportPeriodParams & { branchId?: string },
) {
  return useQuery({
    queryKey: qk.reportStaff(tenantId ?? '', params),
    queryFn: () => api.reportStaff(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** Period shift list + over/short summary (paged, newest first). */
export function useReportShifts(
  tenantId: string | undefined,
  params: ReportPeriodParams & {
    branchId?: string
    status?: ShiftStatusFilter
    userId?: string
    page?: number
    pageSize?: number
  },
) {
  return useQuery({
    queryKey: qk.reportShifts(tenantId ?? '', params),
    queryFn: () => api.reportShifts(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** One shift's online Z report; idle until a shift is picked. */
export function useReportShiftDetail(tenantId: string | undefined, shiftId: string | undefined) {
  return useQuery({
    queryKey: qk.reportShiftDetail(tenantId ?? '', shiftId ?? ''),
    queryFn: () => api.reportShiftDetail(tenantId as string, shiftId as string),
    enabled: !!tenantId && !!shiftId,
  })
}

/** Every bill and voucher of one shift; idle until the transactions tab opens. */
export function useReportShiftTransactions(tenantId: string | undefined, shiftId: string | undefined) {
  return useQuery({
    queryKey: qk.reportShiftTransactions(tenantId ?? '', shiftId ?? ''),
    queryFn: () => api.reportShiftTransactions(tenantId as string, shiftId as string),
    enabled: !!tenantId && !!shiftId,
  })
}

/** One bill's lines and payment split; idle until its row is expanded. */
export function useReportShiftInvoice(
  tenantId: string | undefined,
  shiftId: string | undefined,
  invoiceId: string | undefined,
) {
  return useQuery({
    queryKey: qk.reportShiftInvoice(tenantId ?? '', shiftId ?? '', invoiceId ?? ''),
    queryFn: () =>
      api.reportShiftInvoice(tenantId as string, shiftId as string, invoiceId as string),
    enabled: !!tenantId && !!shiftId && !!invoiceId,
  })
}

/** Create a tenant and prime the list cache so the resolver sees it instantly. */
export function useCreateTenant() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (name: string) => api.createTenant(name),
    onSuccess: (t) => {
      qc.setQueryData<Tenant[]>(qk.tenants, (prev) => (prev ? [...prev, t] : [t]))
      void qc.invalidateQueries({ queryKey: qk.tenants })
    },
  })
}

export interface CompanyInput {
  id?: string
  name: string
  phone?: string
  address?: string
  tax_number?: string
}

/**
 * Create-or-update the tenant's single company (`PUT …/company`). On success we
 * patch the cached bundle so the setup wizard advances to the branch step
 * instantly, then revalidate.
 */
export function useSetCompany(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: CompanyInput) => api.setCompany(tenantId, input),
    onSuccess: (company) => {
      qc.setQueryData<Bundle>(qk.bundle(tenantId), (prev) =>
        prev ? { ...prev, Company: company } : prev,
      )
      void qc.invalidateQueries({ queryKey: qk.bundle(tenantId) })
    },
  })
}

export interface BranchInput {
  id?: string
  company_id?: string
  name: string
  phone1?: string // required by the form; printed on receipts
  phone2?: string
  phone3?: string
  address?: string // required by the form; printed on receipts
  seats?: number // admin-controlled; omitted by the merchant console (defaults to 1)
}

/**
 * Create a branch (`POST …/branches`). Appending to the cached bundle is what
 * clears the completion gate: the setup wizard's gate re-reads the bundle, sees
 * a branch, and routes the user out to the tenant dashboard.
 */
export function useAddBranch(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: BranchInput) => api.addBranch(tenantId, input),
    onSuccess: (branch) => {
      qc.setQueryData<Bundle>(qk.bundle(tenantId), (prev) =>
        prev ? { ...prev, Branches: [...(prev.Branches ?? []), branch] } : prev,
      )
      void qc.invalidateQueries({ queryKey: qk.bundle(tenantId) })
    },
    onError: (err) => {
      // The desktop registered the first branch meanwhile. Reading it again lets
      // the setup wizard move on.
      if (err instanceof ApiError && err.code === 'branch_limit') {
        void qc.invalidateQueries({ queryKey: qk.bundle(tenantId) })
      }
    },
  })
}

/** Rename and/or activate-deactivate a branch (`PATCH …/branches/{branchId}`). */
export function useUpdateBranch(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({
      branchId,
      ...input
    }: {
      branchId: string
      name?: string
      phone1?: string
      phone2?: string
      phone3?: string
      address?: string
      status?: BranchStatus
    }) => api.updateBranch(tenantId, branchId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: qk.bundle(tenantId) })
    },
  })
}

// --- Customers (slice 7): read-mostly, branch-specific. Paged/list-shaped
// hooks keep previous data (Catalog's pattern) so filter/page changes never
// blank the view; the shared 'hq-customers' key prefix is SSE-invalidated. ---

/** Every customer group for the Customers page's filter row / create form. */
export function useCustomerGroups(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.customerGroups(tenantId ?? ''),
    queryFn: () => api.customerGroups(tenantId as string),
    enabled: !!tenantId,
  })
}

export interface CustomersParams {
  search?: string
  branchId?: string
  groupId?: string
  active?: boolean
  debt?: CustomerDebtFilter
  page?: number
  pageSize?: number
}

/** One page of the searchable/filterable customer list. */
export function useCustomers(tenantId: string | undefined, params: CustomersParams) {
  return useQuery({
    queryKey: qk.customers(tenantId ?? '', params),
    queryFn: () => api.customers(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** One customer's full detail: basic info + recomputed balance + stats. */
export function useCustomer(tenantId: string | undefined, customerId: string | undefined) {
  return useQuery({
    queryKey: qk.customer(tenantId ?? '', customerId ?? ''),
    queryFn: () => api.customer(tenantId as string, customerId as string),
    enabled: !!tenantId && !!customerId,
  })
}

/** One page of a customer's purchase history. */
export function useCustomerPurchases(
  tenantId: string | undefined,
  customerId: string | undefined,
  params: { page?: number; pageSize?: number },
) {
  return useQuery({
    queryKey: qk.customerPurchases(tenantId ?? '', customerId ?? '', params),
    queryFn: () => api.customerPurchases(tenantId as string, customerId as string, params),
    enabled: !!tenantId && !!customerId,
    placeholderData: keepPreviousData,
  })
}

/** One page of a customer's credit-history ledger (running balance, T52). */
export function useCustomerLedger(
  tenantId: string | undefined,
  customerId: string | undefined,
  params: { page?: number; pageSize?: number },
) {
  return useQuery({
    queryKey: qk.customerLedger(tenantId ?? '', customerId ?? '', params),
    queryFn: () => api.customerLedger(tenantId as string, customerId as string, params),
    enabled: !!tenantId && !!customerId,
    placeholderData: keepPreviousData,
  })
}

/** Six-block customer insights (top/new/inactive/credit-warnings/highest/growth). */
export function useCustomerInsights(
  tenantId: string | undefined,
  params: { branchId?: string; from?: string; to?: string },
) {
  return useQuery({
    queryKey: qk.customerInsights(tenantId ?? '', params),
    queryFn: () => api.customerInsights(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/**
 * Create a customer (HQ's first write into a Tier-B table). On success,
 * invalidates every `hq-customers` list/insights query for this tenant so
 * the new row appears the moment the list is revisited.
 */
export function useCreateCustomer(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: NewCustomerInput) => api.createCustomer(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-customers', tenantId] })
    },
  })
}

/** Partial customer update, including deactivate (`is_active:false`). */
export function useUpdateCustomer(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ customerId, ...input }: CustomerEditInput & { customerId: string }) =>
      api.updateCustomer(tenantId, customerId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-customers', tenantId] })
    },
  })
}

/** Bulk group-assign and/or pricing-tier update over a set of customer ids. */
export function useBulkUpdateCustomers(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: BulkUpdateCustomersInput) => api.bulkUpdateCustomers(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-customers', tenantId] })
    },
  })
}

/** Import customers from a CSV file, reusing the create path row-by-row. */
export function useImportCustomers(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ file, branchId }: { file: File; branchId: string }) =>
      api.importCustomers(tenantId, file, branchId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-customers', tenantId] })
    },
  })
}

// --- Suppliers (slice 8): mirrors the Customers hooks above verbatim, one
// prefix over. useCustomerGroups above is reused for suppliers too — groups
// aren't type-scoped in the schema, no useSupplierGroups hook. ---

export interface SuppliersParams {
  search?: string
  branchId?: string
  groupId?: string
  active?: boolean
  debt?: SupplierDebtFilter
  page?: number
  pageSize?: number
}

/** One page of the searchable/filterable supplier list. */
export function useSuppliers(tenantId: string | undefined, params: SuppliersParams) {
  return useQuery({
    queryKey: qk.suppliers(tenantId ?? '', params),
    queryFn: () => api.suppliers(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/** One supplier's full detail: basic info + recomputed balance + stats. */
export function useSupplier(tenantId: string | undefined, supplierId: string | undefined) {
  return useQuery({
    queryKey: qk.supplier(tenantId ?? '', supplierId ?? ''),
    queryFn: () => api.supplier(tenantId as string, supplierId as string),
    enabled: !!tenantId && !!supplierId,
  })
}

/** One page of a supplier's purchase history. */
export function useSupplierPurchases(
  tenantId: string | undefined,
  supplierId: string | undefined,
  params: { page?: number; pageSize?: number },
) {
  return useQuery({
    queryKey: qk.supplierPurchases(tenantId ?? '', supplierId ?? '', params),
    queryFn: () => api.supplierPurchases(tenantId as string, supplierId as string, params),
    enabled: !!tenantId && !!supplierId,
    placeholderData: keepPreviousData,
  })
}

/** One page of a supplier's credit-history ledger (running balance). */
export function useSupplierLedger(
  tenantId: string | undefined,
  supplierId: string | undefined,
  params: { page?: number; pageSize?: number },
) {
  return useQuery({
    queryKey: qk.supplierLedger(tenantId ?? '', supplierId ?? '', params),
    queryFn: () => api.supplierLedger(tenantId as string, supplierId as string, params),
    enabled: !!tenantId && !!supplierId,
    placeholderData: keepPreviousData,
  })
}

/** Six-block supplier insights (top/new/inactive/credit-warnings/highest/growth). */
export function useSupplierInsights(
  tenantId: string | undefined,
  params: { branchId?: string; from?: string; to?: string },
) {
  return useQuery({
    queryKey: qk.supplierInsights(tenantId ?? '', params),
    queryFn: () => api.supplierInsights(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/**
 * Create a supplier (writes the same Customer table as useCreateCustomer,
 * Type == Supplier). On success, invalidates every `hq-suppliers` list/
 * insights query for this tenant so the new row appears the moment the list
 * is revisited.
 */
export function useCreateSupplier(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: NewSupplierInput) => api.createSupplier(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-suppliers', tenantId] })
    },
  })
}

/** Partial supplier update, including deactivate (`is_active:false`). */
export function useUpdateSupplier(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ supplierId, ...input }: SupplierEditInput & { supplierId: string }) =>
      api.updateSupplier(tenantId, supplierId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-suppliers', tenantId] })
    },
  })
}

/** Bulk group-assign and/or pricing-tier update over a set of supplier ids. */
export function useBulkUpdateSuppliers(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: BulkUpdateSuppliersInput) => api.bulkUpdateSuppliers(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-suppliers', tenantId] })
    },
  })
}

/** Import suppliers from a CSV file, reusing the create path row-by-row. */
export function useImportSuppliers(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ file, branchId }: { file: File; branchId: string }) =>
      api.importSuppliers(tenantId, file, branchId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-suppliers', tenantId] })
    },
  })
}

// --- Orders (T20-T22; hq/service_orders.go via Program.cs's /hq/orders*
// routes). ---

export interface OrdersParams {
  status?: number
  branchId?: string
  search?: string
  page?: number
  pageSize?: number
}

/** One page of the searchable/filterable order list. */
export function useOrders(tenantId: string | undefined, params: OrdersParams) {
  return useQuery({
    queryKey: qk.orders(tenantId ?? '', params),
    queryFn: () => api.orders(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

/**
 * T21: one branch's whole-cart availability read (T17). `enabled` requires
 * both a chosen branch and at least one product-kind line — an empty cart
 * or an unpicked branch issues zero requests rather than a call with no
 * `product_id`s.
 */
export function useOrderAvailability(
  tenantId: string | undefined,
  branchId: string | undefined,
  productIds: string[],
) {
  return useQuery({
    queryKey: qk.orderAvailability(tenantId ?? '', branchId ?? '', productIds),
    queryFn: () => api.orderAvailability(tenantId as string, branchId as string, productIds),
    enabled: !!tenantId && !!branchId && productIds.length > 0,
    placeholderData: keepPreviousData,
  })
}

/**
 * T3b (plan OQ1): preview the delivery fee a save would resolve to for one
 * branch/customer pair. `enabled` requires both plus delivery mode — a
 * pickup order or an unpicked branch/customer issues zero requests.
 */
export function useDeliveryFee(
  tenantId: string | undefined,
  branchId: string | undefined,
  partnerId: string | undefined,
  enabled: boolean,
) {
  return useQuery({
    queryKey: qk.deliveryFee(tenantId ?? '', branchId ?? '', partnerId ?? ''),
    queryFn: () => api.deliveryFee(tenantId as string, branchId as string, partnerId as string),
    enabled: enabled && !!tenantId && !!branchId && !!partnerId,
  })
}

/**
 * Create an order (T16, D9's only write path). On success, invalidates
 * every `hq-orders` list query for this tenant so the board/list picks up
 * the new row the moment it's next visited — same pattern as
 * useCreateCustomer/useCreateProduct.
 */
export function useCreateOrder(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: NewOrderInput) => api.createOrder(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-orders', tenantId] })
    },
  })
}

/** T22: one order's full detail, including its D7 transfer chain. */
export function useOrderDetail(tenantId: string | undefined, orderId: string | undefined) {
  return useQuery({
    queryKey: qk.orderDetail(tenantId ?? '', orderId ?? ''),
    queryFn: () => api.orderDetail(tenantId as string, orderId as string),
    enabled: !!tenantId && !!orderId,
  })
}

/**
 * T22: cancel a still-New order (D4). Invalidates the whole `hq-orders`
 * prefix (list + detail) on success, same as useCreateOrder.
 */
export function useCancelOrder(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ orderId, reason }: { orderId: string; reason?: string }) =>
      api.cancelOrder(tenantId, orderId, reason),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-orders', tenantId] })
    },
  })
}

/**
 * T22: close the order at its current branch and reissue it at toBranchId
 * under the same Ref (D7). Same invalidation as useCancelOrder.
 */
export function useTransferOrder(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ orderId, toBranchId }: { orderId: string; toBranchId: string }) =>
      api.transferOrder(tenantId, orderId, toBranchId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-orders', tenantId] })
    },
  })
}

// --- Promotions (T137) ------------------------------------------------------
//
// List and detail share the 'hq-promotions' prefix, so every mutation below
// invalidates that ONE key and both views refresh together — an edit made from
// the detail page updates the list behind it, and a create from the list makes
// the new row appear without a manual refetch. Invalidating the narrower
// detail key alone would leave a stale row visible in the list.

export function usePromotions(
  tenantId: string | undefined,
  params: {
    status?: PromotionStatusFilter
    level?: 'item' | 'bill'
    branchId?: string
    page?: number
    pageSize?: number
  },
) {
  return useQuery({
    queryKey: qk.promotions(tenantId ?? '', params),
    queryFn: () => api.promotions(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

export function usePromotion(tenantId: string | undefined, promotionId: string | undefined) {
  return useQuery({
    queryKey: qk.promotion(tenantId ?? '', promotionId ?? ''),
    queryFn: () => api.promotion(tenantId as string, promotionId as string),
    enabled: !!tenantId && !!promotionId,
  })
}

/** T153. `keepPreviousData` so a period change never blanks the panel, same
 * as the report views (Reports.tsx). */
export function usePromotionPerformance(
  tenantId: string | undefined,
  promotionId: string | undefined,
  params: { from?: string; to?: string; branchId?: string },
) {
  return useQuery({
    queryKey: qk.promotionPerformance(tenantId ?? '', promotionId ?? '', params),
    queryFn: () => api.promotionPerformance(tenantId as string, promotionId as string, params),
    enabled: !!tenantId && !!promotionId,
    placeholderData: keepPreviousData,
  })
}

export function useCreatePromotion(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: PromotionInput) => api.createPromotion(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-promotions', tenantId] })
    },
  })
}

export function useUpdatePromotion(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ promotionId, input }: { promotionId: string; input: PromotionInput }) =>
      api.updatePromotion(tenantId, promotionId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-promotions', tenantId] })
    },
  })
}

/** Soft delete (D9) — the console calls it إيقاف, not permanent removal. */
export function useDeletePromotion(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (promotionId: string) => api.deletePromotion(tenantId, promotionId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-promotions', tenantId] })
    },
  })
}

// --- Branch staff (AribOne POS users) ---------------------------------------
//
// Everything shares the 'hq-staff' prefix (the list and the POS-role list), so
// each write invalidates once and both refresh together.

export function useStaff(tenantId: string | undefined, params: { branchId?: string }) {
  return useQuery({
    queryKey: qk.staff(tenantId ?? '', params),
    queryFn: () => api.staff(tenantId as string, params),
    enabled: !!tenantId,
    placeholderData: keepPreviousData,
  })
}

export function usePosRoles(tenantId: string | undefined) {
  return useQuery({
    queryKey: qk.posRoles(tenantId ?? ''),
    queryFn: () => api.posRoles(tenantId as string),
    enabled: !!tenantId,
  })
}

export function useCreateStaff(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: StaffInput) => api.createStaff(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-staff', tenantId] })
    },
  })
}

export function useUpdateStaff(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ staffId, input }: { staffId: string; input: StaffInput }) =>
      api.updateStaff(tenantId, staffId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-staff', tenantId] })
    },
  })
}

export function useCreatePosRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: PosRoleInput) => api.createPosRole(tenantId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-staff', tenantId] })
    },
  })
}

export function useUpdatePosRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ roleId, input }: { roleId: string; input: PosRoleInput }) =>
      api.updatePosRole(tenantId, roleId, input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-staff', tenantId] })
    },
  })
}

export function useDeletePosRole(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (roleId: string) => api.deletePosRole(tenantId, roleId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-staff', tenantId] })
    },
  })
}

export function useClearStaffLockout(tenantId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (staffId: string) => api.clearStaffLockout(tenantId, staffId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['hq-staff', tenantId] })
    },
  })
}

/**
 * Setup is complete only once the tenant has its one company AND at least one
 * branch. The completion gate keys off this; the server returns nullable
 * Company + Branches in the bundle, so no extra endpoint is needed.
 */
export function bundleIsComplete(b: Bundle): boolean {
  return b.Company != null && (b.Branches?.length ?? 0) > 0
}
