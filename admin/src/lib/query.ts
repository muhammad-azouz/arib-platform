import { QueryClient } from '@tanstack/react-query'

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 30_000,
      retry: 1,
      refetchOnWindowFocus: false,
    },
  },
})

export const qk = {
  stats: ['stats'] as const,
  audit: ['audit'] as const, // refreshing it refreshes clientAudit too
  clientAudit: (accountId: string) => ['audit', accountId] as const,
  modules: ['modules'] as const,
  schemaReport: ['schema-report'] as const,
  clients: (q: string) => ['clients', q] as const,
  client: (id: string) => ['client', id] as const,
  bills: (tenantId: string) => ['bills', tenantId] as const,
  lapsedCloudData: ['lapsed-cloud-data'] as const,
  catalog: ['catalog'] as const,
  releases: ['releases'] as const,
  entitlement: (tenantId: string) => ['entitlement', tenantId] as const,
  invoices: (tenantId: string) => ['invoices', tenantId] as const,
  invoicePreview: (tenantId: string, lines: unknown) =>
    ['invoice-preview', tenantId, lines] as const,
}
