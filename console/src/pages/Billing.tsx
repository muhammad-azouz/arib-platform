import { useSearchParams } from 'react-router-dom'
import { useMe, useTenants, useSubscription } from '@/lib/hooks'
import { TopBar } from '@/components/TopBar'
import { SubscriptionCard } from '@/components/SubscriptionCard'
import { RouteLoader } from '@/components/RouteLoader'
import { EmptyState, ErrorState, LoadingState } from '@/components/States'
import { TenantIcon } from '@/components/icon'
import { BillsTable } from '@/components/BillsTable'
import { EntitlementBilling } from '@/components/EntitlementBilling'
import { PaymentHelp } from '@/components/PaymentHelp'
import { Card } from '@/components/ui/card'

/**
 * Account-level standalone page (reached from the Home tile), like /account
 * and /help. `?tenant=` says which tenant it is about; the console's own links
 * set it. Without it, it is the tenant this account owns: the list also has
 * those it was invited to, oldest first. An account with several can switch.
 */
export function Billing() {
  const [params, setParams] = useSearchParams()
  const tenantsQuery = useTenants()
  const meQuery = useMe()
  const tenants = tenantsQuery.data ?? []
  const asked = tenants.find((t) => t.ID === params.get('tenant'))
  const mustKnowOwner = tenants.length > 1 && !asked
  const tenant =
    asked ?? tenants.find((t) => t.AccountID === meQuery.data?.account.ID) ?? tenants[0]
  const loading = tenantsQuery.isLoading || (mustKnowOwner && meQuery.isLoading)
  const entitled = !!tenant?.Entitlement
  const subQuery = useSubscription(loading || entitled ? undefined : tenant?.ID)

  if (loading) return <RouteLoader label="جارٍ التحميل…" />

  return (
    <div className="min-h-screen">
      <TopBar subtitle="الفوترة" />
      <main className="mx-auto w-full max-w-3xl px-5 py-10 sm:py-14">
        <div className="animate-rise">
          <h1 className="font-display text-2xl font-extrabold tracking-tight">
            الفوترة والاشتراك
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            حالة اشتراك المزامنة وسجل الفواتير المسجّلة على نشاطك.
          </p>
          {tenants.length > 1 && (
            <select
              aria-label="النشاط التجاري"
              className="mt-4 flex h-9 w-full max-w-xs rounded-md border border-input bg-background/40 px-3 py-1 text-sm shadow-sm transition-colors focus-visible:outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/30"
              value={tenant?.ID}
              onChange={(e) => setParams({ tenant: e.target.value }, { replace: true })}
            >
              {tenants.map((t) => (
                <option key={t.ID} value={t.ID}>
                  {t.Name}
                </option>
              ))}
            </select>
          )}

          {tenantsQuery.isError ? (
            <ErrorState
              className="mt-8"
              message={
                tenantsQuery.error instanceof Error
                  ? tenantsQuery.error.message
                  : undefined
              }
              onRetry={() => void tenantsQuery.refetch()}
            />
          ) : !tenant ? (
            <EmptyState
              className="mt-8"
              icon={TenantIcon}
              title="لا يوجد نشاط تجاري بعد"
              description="أنشئ نشاطك التجاري أولًا لعرض حالة الفوترة."
            />
          ) : entitled ? (
            <EntitlementBilling key={tenant.ID} tenantId={tenant.ID} />
          ) : (
            <>
              <section className="mt-8">
                {subQuery.isLoading ? (
                  <LoadingState rows={1} />
                ) : subQuery.data ? (
                  <SubscriptionCard summary={subQuery.data.summary} />
                ) : (
                  <ErrorState message="تعذّر تحميل حالة الاشتراك." />
                )}
              </section>

              <section className="mt-8">
                <h2 className="mb-3 font-display text-base font-bold">
                  سجل الفواتير
                </h2>
                <Card className="overflow-hidden p-0">
                  {!subQuery.data || (subQuery.data.bills ?? []).length === 0 ? (
                    <p className="py-10 text-center text-sm text-muted-foreground">
                      لا توجد فواتير مسجّلة بعد.
                    </p>
                  ) : (
                    <BillsTable bills={subQuery.data.bills ?? []} />
                  )}
                </Card>
              </section>

              <section className="mt-8">
                <h2 className="mb-3 font-display text-base font-bold">
                  طريقة الدفع
                </h2>
                <PaymentHelp />
              </section>
            </>
          )}
        </div>
      </main>
    </div>
  )
}
