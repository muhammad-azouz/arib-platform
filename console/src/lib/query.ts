import { QueryClient } from '@tanstack/react-query'
import { ApiError } from './api'

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 30_000,
      // A 403/404 is a permission or existence answer, not a fluke — retrying
      // it just costs a second round trip for the same denial (T111). Every
      // other failure (network blip, 5xx) still gets the one retry.
      retry: (failureCount, error) => {
        if (error instanceof ApiError && (error.status === 403 || error.status === 404)) return false
        return failureCount < 1
      },
      refetchOnWindowFocus: false,
    },
  },
})

export const qk = {
  me: ['me'] as const,
  tenants: ['tenants'] as const,
  bundle: (id: string) => ['bundle', id] as const,
  subscription: (id: string) => ['subscription', id] as const,
  // Shared 'license' prefix: an order or a payment can change all of these.
  license: (id: string) => ['license', id] as const,
  entitlement: (id: string) => ['license', id, 'entitlement'] as const,
  entitlementDevices: (id: string) => ['license', id, 'devices'] as const,
  invoices: (id: string) => ['license', id, 'invoices'] as const,
  orderable: (id: string) => ['license', id, 'orderable'] as const,
  members: (id: string) => ['members', id] as const,
  roles: (id: string) => ['roles', id] as const,
  permissions: (id: string) => ['permissions', id] as const,
  branchActivity: (id: string) => ['branch-activity', id] as const,
  hqBranches: (id: string) => ['hq-branches', id] as const,
  catalogGroups: (id: string) => ['catalog-groups', id] as const,
  catalogProducts: (
    id: string,
    params: { search?: string; groupId?: string; page?: number; pageSize?: number },
  ) => ['catalog-products', id, params] as const,
  catalogProduct: (id: string, productId: string) => ['catalog-product', id, productId] as const,
  // Shared 'hq-inventory' prefix so one SSE invalidation (see useTenantEvents)
  // covers every inventory view at once.
  inventoryBranches: (id: string) => ['hq-inventory', id, 'branches'] as const,
  inventoryProducts: (
    id: string,
    params: {
      search?: string
      groupId?: string
      branchId?: string
      status?: string
      page?: number
      pageSize?: number
    },
  ) => ['hq-inventory', id, 'products', params] as const,
  inventoryAttention: (
    id: string,
    params: { branchId?: string; page?: number; pageSize?: number },
  ) => ['hq-inventory', id, 'attention', params] as const,
  productMovements: (
    id: string,
    productId: string,
    params: { branchId?: string; from?: string; to?: string; page?: number; pageSize?: number },
  ) => ['hq-inventory', id, 'movements', productId, params] as const,
  // 'hq-conflicts' prefix so useTenantEvents can invalidate every page/filter
  // variant in one call, same pattern as 'hq-inventory'.
  conflicts: (
    id: string,
    params: { page?: number; pageSize?: number; all?: boolean; branchId?: string; type?: string },
  ) => ['hq-conflicts', id, params] as const,
  // Shared 'hq-reports' prefix — one SSE invalidation flips every report view
  // (a sync round is exactly when new bills can land in a period).
  reportSales: (
    id: string,
    params: { from?: string; to?: string; branchId?: string },
  ) => ['hq-reports', id, 'sales', params] as const,
  reportProducts: (
    id: string,
    params: {
      from?: string
      to?: string
      branchId?: string
      groupId?: string
      sort?: string
      page?: number
      pageSize?: number
    },
  ) => ['hq-reports', id, 'products', params] as const,
  reportBranches: (
    id: string,
    params: { from?: string; to?: string },
  ) => ['hq-reports', id, 'branches', params] as const,
  reportStaff: (
    id: string,
    params: { from?: string; to?: string; branchId?: string },
  ) => ['hq-reports', id, 'staff', params] as const,
  reportShifts: (
    id: string,
    params: {
      from?: string
      to?: string
      branchId?: string
      status?: string
      userId?: string
      page?: number
      pageSize?: number
    },
  ) => ['hq-reports', id, 'shifts', params] as const,
  reportShiftDetail: (id: string, shiftId: string) =>
    ['hq-reports', id, 'shift', shiftId] as const,
  reportShiftTransactions: (id: string, shiftId: string) =>
    ['hq-reports', id, 'shift', shiftId, 'transactions'] as const,
  reportShiftInvoice: (id: string, shiftId: string, invoiceId: string) =>
    ['hq-reports', id, 'shift', shiftId, 'invoice', invoiceId] as const,
  // Shared 'hq-customers' prefix — one SSE invalidation flips list/detail/
  // purchases/ledger/insights together, same pattern as 'hq-inventory'.
  customerGroups: (id: string) => ['hq-customers', id, 'groups'] as const,
  customers: (
    id: string,
    params: {
      search?: string
      branchId?: string
      groupId?: string
      active?: boolean
      debt?: string
      page?: number
      pageSize?: number
    },
  ) => ['hq-customers', id, 'list', params] as const,
  customer: (id: string, customerId: string) => ['hq-customers', id, 'detail', customerId] as const,
  customerPurchases: (
    id: string,
    customerId: string,
    params: { page?: number; pageSize?: number },
  ) => ['hq-customers', id, 'purchases', customerId, params] as const,
  customerLedger: (
    id: string,
    customerId: string,
    params: { page?: number; pageSize?: number },
  ) => ['hq-customers', id, 'ledger', customerId, params] as const,
  customerInsights: (
    id: string,
    params: { branchId?: string; from?: string; to?: string },
  ) => ['hq-customers', id, 'insights', params] as const,
  // Shared 'hq-suppliers' prefix, mirroring 'hq-customers' above. No
  // supplierGroups key — customerGroups above is reused for suppliers too,
  // groups aren't type-scoped in the schema.
  suppliers: (
    id: string,
    params: {
      search?: string
      branchId?: string
      groupId?: string
      active?: boolean
      debt?: string
      page?: number
      pageSize?: number
    },
  ) => ['hq-suppliers', id, 'list', params] as const,
  supplier: (id: string, supplierId: string) => ['hq-suppliers', id, 'detail', supplierId] as const,
  supplierPurchases: (
    id: string,
    supplierId: string,
    params: { page?: number; pageSize?: number },
  ) => ['hq-suppliers', id, 'purchases', supplierId, params] as const,
  supplierLedger: (
    id: string,
    supplierId: string,
    params: { page?: number; pageSize?: number },
  ) => ['hq-suppliers', id, 'ledger', supplierId, params] as const,
  supplierInsights: (
    id: string,
    params: { branchId?: string; from?: string; to?: string },
  ) => ['hq-suppliers', id, 'insights', params] as const,
  // 'hq-orders' prefix — one SSE invalidation flips the list and detail
  // (below) together, same pattern as 'hq-customers'/'hq-suppliers'.
  orders: (
    id: string,
    params: { status?: number; branchId?: string; search?: string; page?: number; pageSize?: number },
  ) => ['hq-orders', id, 'list', params] as const,
  // T22: same 'hq-orders' prefix as the list above — an SSE invalidation of
  // one flips the other too.
  orderDetail: (id: string, orderId: string) => ['hq-orders', id, 'detail', orderId] as const,
  // T21: not prefixed with 'hq-orders' — availability is a live per-branch
  // read for the cart being built, not something an order-list SSE
  // invalidation should ever touch.
  orderAvailability: (id: string, branchId: string, productIds: string[]) =>
    ['order-availability', id, branchId, productIds] as const,
  // T3b: same reasoning as orderAvailability above — a live per-branch/
  // customer preview for the order being built, not part of 'hq-orders'.
  deliveryFee: (id: string, branchId: string, partnerId: string) =>
    ['delivery-fee', id, branchId, partnerId] as const,
  // Shared 'hq-promotions' prefix across list and detail, same as
  // 'hq-orders' above: one invalidation after a write flips both, so an
  // edit made from the detail page updates the list behind it.
  promotions: (
    id: string,
    params: {
      status?: string
      level?: string
      branchId?: string
      page?: number
      pageSize?: number
    },
  ) => ['hq-promotions', id, 'list', params] as const,
  promotion: (id: string, promotionId: string) =>
    ['hq-promotions', id, 'detail', promotionId] as const,
  // Same 'hq-promotions' prefix, so a write's invalidation (a pause, an
  // edited rate) also refreshes a currently-open performance panel.
  promotionPerformance: (
    id: string,
    promotionId: string,
    params: { from?: string; to?: string; branchId?: string },
  ) => ['hq-promotions', id, 'performance', promotionId, params] as const,
  // Branch staff (AribOne POS users). One 'hq-staff' prefix over the list and
  // the POS-role list, so a staff write's single invalidation refreshes both
  // (a role's staff_count changes when someone is assigned to it).
  staff: (id: string, params: { branchId?: string }) => ['hq-staff', id, 'list', params] as const,
  posRoles: (id: string) => ['hq-staff', id, 'pos-roles'] as const,
}
