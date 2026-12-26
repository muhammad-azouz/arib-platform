import { useState } from 'react'
import {
  useBundle,
  useEntitlement,
  useInvoices,
  useSubscription,
} from '@/lib/hooks'
import { can, canUnscoped, PERM } from '@/lib/perm'
import { fmtDate, toArabicDigits, type Tone } from '@/lib/format'
import type { Invoice } from '@/lib/types'
import { BillsTable } from '@/components/BillsTable'
import { CloudCard } from '@/components/CloudCard'
import { InvoiceLines } from '@/components/InvoiceLines'
import { OrderDialog } from '@/components/OrderDialog'
import { PaymentHelp } from '@/components/PaymentHelp'
import { EmptyState, ErrorState, LoadingState } from '@/components/States'
import { AddIcon, SecurityIcon } from '@/components/icon'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'

/** The billing page of a tenant with an Entitlement: sync, orders and invoices. */
export function EntitlementBilling({ tenantId }: { tenantId: string }) {
  const bundleQuery = useBundle(tenantId)
  const me = bundleQuery.data?.me
  const canView = can(me, PERM.BranchesView)
  // Invoices name every branch, so members limited to some do not see them.
  const canSeeInvoices = canUnscoped(me, PERM.BranchesView)
  const canOrder = canUnscoped(me, PERM.CompanyManage) && canView
  const viewQuery = useEntitlement(canView ? tenantId : undefined)
  const invoicesQuery = useInvoices(canSeeInvoices ? tenantId : undefined)
  // Bills from before the move to the new license system; only the owner has them.
  const oldBills = useSubscription(me?.role === 'owner' ? tenantId : undefined).data?.bills ?? []
  const [ordering, setOrdering] = useState(false)

  if (bundleQuery.isError) {
    return (
      <ErrorState
        className="mt-8"
        message={bundleQuery.error.message}
        onRetry={() => void bundleQuery.refetch()}
      />
    )
  }
  if (!me) return <LoadingState className="mt-8" rows={1} />
  if (!canView) {
    return (
      <EmptyState
        className="mt-8"
        icon={SecurityIcon}
        title="لا تملك صلاحية عرض الفوترة"
        description="تواصل مع صاحب النشاط إذا كنت تحتاج إلى الوصول إليها."
      />
    )
  }

  return (
    <>
      <section className="mt-8">
        {viewQuery.data ? (
          <CloudCard view={viewQuery.data} canStart={canOrder} />
        ) : viewQuery.isError ? (
          <ErrorState message={viewQuery.error.message} onRetry={() => void viewQuery.refetch()} />
        ) : (
          <LoadingState rows={1} />
        )}
      </section>

      {canSeeInvoices ? (
        <>
          <section className="mt-8">
            <div className="mb-3 flex items-center justify-between gap-3">
              <h2 className="font-display text-base font-bold">الفواتير</h2>
              {canOrder && (
                <Button size="sm" onClick={() => setOrdering(true)}>
                  <AddIcon className="size-4" />
                  طلب جديد
                </Button>
              )}
            </div>
            {invoicesQuery.isError ? (
              <ErrorState
                message={invoicesQuery.error.message}
                onRetry={() => void invoicesQuery.refetch()}
              />
            ) : !invoicesQuery.data ? (
              <LoadingState rows={1} />
            ) : invoicesQuery.data.length === 0 ? (
              <Card className="p-0">
                <p className="py-10 text-center text-sm text-muted-foreground">
                  لا توجد فواتير بعد.
                </p>
              </Card>
            ) : (
              <div className="space-y-3">
                {invoicesQuery.data.map((inv) => (
                  <InvoiceCard key={inv.id} invoice={inv} />
                ))}
              </div>
            )}
          </section>
          <section className="mt-8">
            <h2 className="mb-3 font-display text-base font-bold">طريقة الدفع</h2>
            <PaymentHelp invoices />
          </section>
          {oldBills.length > 0 && (
            <section className="mt-8">
              <h2 className="mb-3 font-display text-base font-bold">فواتير سابقة</h2>
              <Card className="overflow-hidden p-0">
                <BillsTable bills={oldBills} />
              </Card>
            </section>
          )}
        </>
      ) : (
        <p className="mt-8 text-sm text-muted-foreground">
          الفواتير تشمل كل الفروع، ولا تظهر لحساب مقيّد بفروع محددة.
        </p>
      )}

      {ordering && <OrderDialog tenantId={tenantId} onClose={() => setOrdering(false)} />}
    </>
  )
}

function invoiceStatus(inv: Invoice): { label: string; tone: Tone } {
  switch (inv.status) {
    case 'pending':
      return { label: 'بانتظار الدفع', tone: 'warning' }
    case 'cancelled':
      return { label: 'ملغاة', tone: 'muted' }
    default:
      return inv.applied
        ? { label: 'مدفوعة', tone: 'success' }
        : { label: 'مدفوعة — جارٍ التفعيل', tone: 'info' }
  }
}

function InvoiceCard({ invoice: inv }: { invoice: Invoice }) {
  const status = invoiceStatus(inv)
  return (
    <Card className="p-4">
      <div className="mb-3 flex flex-wrap items-center gap-x-3 gap-y-1">
        <h3 className="font-display text-sm font-bold">
          {`فاتورة رقم ${toArabicDigits(inv.number)}`}
        </h3>
        <Badge tone={status.tone}>{status.label}</Badge>
        <span className="text-xs text-muted-foreground sm:ms-auto">
          {inv.paid_at
            ? `دُفعت في ${fmtDate(inv.paid_at)}`
            : `صدرت في ${fmtDate(inv.created_at)}`}
        </span>
      </div>
      <InvoiceLines quote={inv} />
    </Card>
  )
}
