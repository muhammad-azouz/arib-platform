import type {
  Account,
  AuditLog,
  CatalogItem,
  ClientView,
  CreateBillResult,
  EntitlementView,
  Invoice,
  InvoicePreview,
  ItemCode,
  LapsedCloudData,
  License,
  LicenseStatus,
  ModuleDef,
  OrderLine,
  Release,
  SchemaReport,
  Session,
  SettleResult,
  SlotKind,
  Stats,
  Tenant,
  TenantBills,
  TenantDBDropResult,
  TenantDeletionResult,
} from './types'

const BASE = import.meta.env.VITE_API_BASE_URL ?? ''
const REFRESH_KEY = 'arib_admin_refresh'

let accessToken: string | null = null
let onLogout: (() => void) | null = null

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
    this.name = 'ApiError'
  }
}

export const session = {
  setAccess(token: string | null) {
    accessToken = token
  },
  getAccess() {
    return accessToken
  },
  getRefresh() {
    return localStorage.getItem(REFRESH_KEY)
  },
  setRefresh(token: string | null) {
    if (token) localStorage.setItem(REFRESH_KEY, token)
    else localStorage.removeItem(REFRESH_KEY)
  },
  store(s: Pick<Session, 'access_token' | 'refresh_token'>) {
    accessToken = s.access_token
    localStorage.setItem(REFRESH_KEY, s.refresh_token)
  },
  clear() {
    accessToken = null
    localStorage.removeItem(REFRESH_KEY)
  },
  setLogoutHandler(fn: () => void) {
    onLogout = fn
  },
  /** Mint a fresh access token from the stored refresh token (cold start). */
  refresh() {
    return tryRefresh()
  },
}

async function parseError(res: Response): Promise<string> {
  try {
    const body = await res.json()
    if (body && typeof body.error === 'string') return body.error
  } catch {
    /* not json */
  }
  return res.statusText || `request failed (${res.status})`
}

async function rawFetch(path: string, init: RequestInit): Promise<Response> {
  const headers = new Headers(init.headers)
  if (!headers.has('Content-Type') && init.body) {
    headers.set('Content-Type', 'application/json')
  }
  if (accessToken) headers.set('Authorization', `Bearer ${accessToken}`)
  return fetch(`${BASE}${path}`, { ...init, headers })
}

/** Attempt to mint a new access token from the stored refresh token. */
async function tryRefresh(): Promise<boolean> {
  const refresh = session.getRefresh()
  if (!refresh) return false
  const res = await fetch(`${BASE}/v1/auth/refresh`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ refresh_token: refresh }),
  })
  if (!res.ok) return false
  const data = (await res.json()) as Session
  session.setAccess(data.access_token)
  session.setRefresh(data.refresh_token)
  return true
}

/** Authenticated request with one transparent refresh-and-retry on 401. */
async function request<T>(
  path: string,
  init: RequestInit = {},
  retry = true,
): Promise<T> {
  const res = await rawFetch(path, init)
  if (res.status === 401 && retry) {
    if (await tryRefresh()) return request<T>(path, init, false)
    session.clear()
    onLogout?.()
    throw new ApiError(401, 'session expired')
  }
  if (!res.ok) throw new ApiError(res.status, await parseError(res))
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

const body = (v: unknown): RequestInit => ({
  method: 'POST',
  body: JSON.stringify(v),
})

// ---- Public auth (no bearer needed) ----

export const authApi = {
  async emailStart(email: string): Promise<void> {
    const res = await fetch(`${BASE}/v1/auth/email/start`, body(email ? { email } : {}))
    if (!res.ok) throw new ApiError(res.status, await parseError(res))
  },
  async emailVerify(
    email: string,
    code: string,
    firstName = '',
    lastName = '',
  ): Promise<Session> {
    const res = await fetch(
      `${BASE}/v1/auth/email/verify`,
      body({ email, code, first_name: firstName, last_name: lastName }),
    )
    if (!res.ok) throw new ApiError(res.status, await parseError(res))
    return (await res.json()) as Session
  },
  async logout(): Promise<void> {
    const refresh = session.getRefresh()
    if (!refresh) return
    await fetch(`${BASE}/v1/auth/logout`, body({ refresh_token: refresh })).catch(
      () => undefined,
    )
  },
}

// ---- Admin (bearer required) ----

export const adminApi = {
  stats: () => request<Stats>('/v1/admin/stats'),

  searchClients: (q: string) =>
    request<{ clients: Account[] | null }>(
      `/v1/admin/clients?q=${encodeURIComponent(q)}`,
    ).then((r) => r.clients ?? []),

  createClient: (input: {
    email: string
    first_name: string
    last_name: string
    notes: string
  }) => request<Account>('/v1/admin/clients', body(input)),

  getClient: (id: string) => request<ClientView>(`/v1/admin/clients/${id}`),

  updateClient: (
    id: string,
    input: { first_name: string; last_name: string; notes: string },
  ) =>
    request<Account>(`/v1/admin/clients/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(input),
    }),

  modules: () =>
    request<{ modules: ModuleDef[] }>('/v1/admin/modules').then(
      (r) => r.modules,
    ),

  assignLicenses: (input: {
    email: string
    modules: string[]
    seats: number // AribLink terminals; 0 = desktop default
    expires_at: string | null // null = perpetual
    count: number
    notes: string
  }) =>
    request<{ licenses: License[] }>('/v1/admin/licenses', body(input)).then(
      (r) => r.licenses,
    ),

  setLicenseStatus: (id: string, status: LicenseStatus) =>
    request<{ status: string }>(
      `/v1/admin/licenses/${id}/status`,
      body({ status }),
    ),

  // Upgrade/downgrade an existing license. The server adds core modules and
  // a submodule's parent itself.
  updateLicenseModules: (id: string, modules: string[], seats: number) =>
    request<License>(
      `/v1/admin/licenses/${id}/modules`,
      body({ modules, seats }),
    ),

  extendUpdates: (id: string, updatesUntil: string | null) =>
    request<License>(
      `/v1/admin/licenses/${id}/extend-updates`,
      body({ updates_until: updatesUntil }),
    ),

  signOffline: (id: string, machineId: string) =>
    request<{ license: string }>(
      `/v1/admin/licenses/${id}/sign-offline`,
      body({ machine_id: machineId }),
    ).then((r) => r.license),

  forceRelease: (deviceId: string) =>
    request<{ status: string }>(`/v1/admin/devices/${deviceId}/release`, body({})),

  provisionSync: (tenantId: string) =>
    request<Tenant>(`/v1/admin/tenants/${tenantId}/provision-sync`, body({})),

  // Drops ONLY the tenant's central sync DB; the tenant, its branches and its
  // seats survive and the gateway rebuilds the DB on the next sync.
  dropTenantDb: (tenantId: string) =>
    request<TenantDBDropResult>(`/v1/admin/tenants/${tenantId}/drop-db`, body({})),

  deleteTenant: (tenantId: string) =>
    request<TenantDeletionResult>(`/v1/admin/tenants/${tenantId}`, {
      method: 'DELETE',
    }),

  createBill: (
    tenantId: string,
    input: {
      amount: number // minor units
      currency: string
      starts_at: string
      ends_at: string
      notes: string
    },
  ) => request<CreateBillResult>(`/v1/admin/tenants/${tenantId}/bills`, body(input)),

  listBills: (tenantId: string) =>
    request<TenantBills>(`/v1/admin/tenants/${tenantId}/bills`),

  voidBill: (billId: string, reason: string) =>
    request<{ status: string }>(
      `/v1/admin/bills/${billId}/void`,
      body({ reason }),
    ),

  audit: () =>
    request<{ audit: AuditLog[] | null }>('/v1/admin/audit').then(
      (r) => r.audit ?? [],
    ),

  clientAudit: (accountId: string) =>
    request<{ audit: AuditLog[] | null }>(
      `/v1/admin/audit?account=${encodeURIComponent(accountId)}`,
    ).then((r) => r.audit ?? []),

  // Fleet schema rollout (E3). schemaReport is read-only; rollout migrates
  // every sync tenant that is behind the gateway's version and can take
  // minutes on a large fleet.
  schemaReport: () => request<SchemaReport>('/v1/admin/schema-report'),

  rollout: () => request<SchemaReport>('/v1/admin/rollout', body({})),

  // ---- Central data of clients whose cloud ended ----

  lapsedCloudData: () =>
    request<{ tenants: LapsedCloudData[] }>('/v2/admin/cloud-data').then(
      (r) => r.tenants,
    ),

  deleteCloudData: (tenantId: string) =>
    request<void>(
      `/v2/admin/tenants/${tenantId}/cloud-data/delete`,
      body({}),
    ),

  // ---- Price list and invoices (license redesign) ----

  catalog: () =>
    request<{ items: CatalogItem[] }>('/v2/admin/catalog').then((r) => r.items),

  setPrice: (code: ItemCode, amount: number) =>
    request<CatalogItem>(`/v2/admin/catalog/${code}`, {
      method: 'PATCH',
      body: JSON.stringify({ amount }), // minor units
    }),

  listInvoices: (tenantId: string) =>
    request<{ invoices: Invoice[] }>(
      `/v2/admin/tenants/${tenantId}/invoices`,
    ).then((r) => r.invoices),

  // The server prices the order; nothing is stored.
  previewInvoice: (tenantId: string, lines: OrderLine[]) =>
    request<InvoicePreview>(
      `/v2/admin/tenants/${tenantId}/invoices/preview`,
      body({ lines }),
    ),

  // Refused if the total is no longer the one that was shown.
  issueInvoice: (
    tenantId: string,
    input: { lines: OrderLine[]; notes: string; expected_total: number },
  ) =>
    request<{ invoice: Invoice }>(
      `/v2/admin/tenants/${tenantId}/invoices`,
      body(input),
    ).then((r) => r.invoice),

  payInvoice: (id: string) =>
    request<SettleResult>(`/v2/admin/invoices/${id}/pay`, body({})),

  // Retries a paid invoice that did not fully take effect.
  applyInvoice: (id: string) =>
    request<SettleResult>(`/v2/admin/invoices/${id}/apply`, body({})),

  cancelInvoice: (id: string, reason: string) =>
    request<{ invoice: Invoice }>(
      `/v2/admin/invoices/${id}/cancel`,
      body({ reason }),
    ),

  // ---- Entitlement (license redesign). Every change needs a reason and
  // answers with the entitlement as it is afterwards. ----

  entitlement: (tenantId: string) =>
    request<EntitlementView>(`/v2/admin/tenants/${tenantId}/entitlement`),

  releases: () =>
    request<{ releases: Release[] }>('/v2/admin/releases').then(
      (r) => r.releases,
    ),

  setSlots: (
    tenantId: string,
    input: {
      branch_id: string
      kind: SlotKind
      from: number // what the admin saw; refused if it changed since
      to: number
      reason: string
    },
  ) => changeEntitlement(tenantId, 'slots', input),

  moveSlot: (
    tenantId: string,
    input: {
      kind: SlotKind
      from_branch_id: string
      to_branch_id: string
      from_slots: number
      reason: string
    },
  ) => changeEntitlement(tenantId, 'slots/move', input),

  setModules: (tenantId: string, modules: string[], reason: string) =>
    changeEntitlement(tenantId, 'modules', { modules, reason }),

  extendTrial: (tenantId: string, trialEndsAt: string, reason: string) =>
    changeEntitlement(tenantId, 'trial/extend', {
      trial_ends_at: trialEndsAt,
      reason,
    }),

  resetTrial: (tenantId: string, machineId: string, reason: string) =>
    changeEntitlement(tenantId, 'trial/reset', { machine_id: machineId, reason }),

  grantVersion: (tenantId: string, version: string, reason: string) =>
    changeEntitlement(tenantId, 'grant', { version, reason }),

  releaseBranchDevice: (tenantId: string, deviceId: string, reason: string) =>
    changeEntitlement(tenantId, `devices/${deviceId}/release`, { reason }),
}

function changeEntitlement(tenantId: string, action: string, input: object) {
  return request<EntitlementView>(
    `/v2/admin/tenants/${tenantId}/${action}`,
    body(input),
  )
}
