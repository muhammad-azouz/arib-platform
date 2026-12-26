import { useState, type ReactNode } from 'react'
import { Navigate, useParams } from 'react-router-dom'
import { useBundle, useEntitlement, useEntitlementDevices } from '@/lib/hooks'
import { PERM, useCanUnscoped } from '@/lib/perm'
import { fmtDate, isExpired, relative, toArabicDigits } from '@/lib/format'
import { branchLabel, daysLabel } from '@/lib/license'
import { cn } from '@/lib/utils'
import type { EntitlementBranch, EntitlementDevice, EntitlementView } from '@/lib/types'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState, LoadingState } from '@/components/States'
import { CloudCard } from '@/components/CloudCard'
import { OrderDialog, type OrderStart } from '@/components/OrderDialog'
import {
  AddIcon,
  BranchIcon,
  DesktopIcon,
  InfoIcon,
  LicenseIcon,
  RefreshIcon,
  type IconComponent,
} from '@/components/icon'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'

/**
 * What the tenant owns: trial or base package, updates, sync, and the PCs of
 * each branch. A PC is released in the app on that PC, so there is no button
 * for it here.
 */
export function License() {
  const { tenantId } = useParams<'tenantId'>()
  const { data: bundle } = useBundle(tenantId)
  const entitled = !!bundle?.Tenant.Entitlement
  const viewQuery = useEntitlement(entitled ? tenantId : undefined)
  const devicesQuery = useEntitlementDevices(entitled ? tenantId : undefined)
  const canOrder = useCanUnscoped(tenantId, PERM.CompanyManage)
  const [order, setOrder] = useState<OrderStart | null>(null)

  if (!bundle) return <LoadingState />
  if (!entitled) return <Navigate to={`/tenants/${tenantId}`} replace />

  const view = viewQuery.data
  return (
    <>
      <PageHeader
        title="الترخيص"
        description="ما يشمله ترخيصك من فروع وأجهزة وتحديثات ومزامنة."
        actions={
          canOrder && view ? (
            <Button onClick={() => setOrder({})}>
              <AddIcon className="size-4" />
              طلب جديد
            </Button>
          ) : undefined
        }
      />
      {!view ? (
        viewQuery.isError ? (
          <ErrorState
            message={viewQuery.error.message}
            onRetry={() => void viewQuery.refetch()}
          />
        ) : (
          <LoadingState />
        )
      ) : (
        <div className="space-y-4 pb-2">
          <div className="grid gap-4 sm:grid-cols-2">
            <PackageCard trial={view.trial} />
            <UpdatesCard
              until={view.updates_included_until}
              trialEnded={view.trial.state === 'ended'}
            />
          </div>
          <CloudCard view={view} canStart={canOrder} />

          <h2 className="pt-3 font-display text-base font-bold">الفروع والأجهزة</h2>
          {devicesQuery.isError && (
            <ErrorState
              message={devicesQuery.error.message}
              onRetry={() => void devicesQuery.refetch()}
            />
          )}
          <div className="grid items-start gap-4 sm:grid-cols-2">
            {view.branches.map((b) => (
              <BranchCard
                key={b.id}
                branch={b}
                devices={devicesQuery.data?.filter((d) => d.branch_id === b.id)}
                onOrderPC={
                  canOrder && !b.pending && b.status === 'active'
                    ? () => setOrder({ code: 'extra_pc', branchId: b.id })
                    : undefined
                }
              />
            ))}
          </div>
          <p className="flex items-start gap-2 text-xs text-muted-foreground">
            <InfoIcon className="mt-0.5 size-4 shrink-0" />
            لإلغاء تفعيل جهاز، افتح البرنامج على الجهاز نفسه. إذا تعطّل الجهاز أو فُقد،
            تواصل مع فريق الدعم.
          </p>
        </div>
      )}
      {order && tenantId && (
        <OrderDialog tenantId={tenantId} start={order} onClose={() => setOrder(null)} />
      )}
    </>
  )
}

function Fact({
  icon: IconCmp,
  title,
  badge,
  className,
  children,
}: {
  icon: IconComponent
  title: string
  badge: ReactNode
  className?: string
  children: ReactNode
}) {
  return (
    <Card className={cn('flex items-start gap-3 p-4', className)}>
      <div className="grid size-10 shrink-0 place-items-center rounded-xl bg-accent text-primary">
        <IconCmp className="size-5" />
      </div>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-display text-sm font-bold">{title}</span>
          {badge}
        </div>
        <p className="mt-1 text-sm text-foreground/80">{children}</p>
      </div>
    </Card>
  )
}

function PackageCard({ trial }: { trial: EntitlementView['trial'] }) {
  switch (trial.state) {
    case 'active':
      return (
        <Fact
          icon={LicenseIcon}
          title="الفترة التجريبية"
          badge={<Badge tone="info">{`يتبقى ${daysLabel(trial.days_left)}`}</Badge>}
        >
          {`كل المزايا متاحة حتى ${fmtDate(trial.ends_at)}. بعدها يصبح البرنامج للعرض فقط إلى أن تشتري الباقة الأساسية.`}
        </Fact>
      )
    case 'ended':
      return (
        <Fact
          icon={LicenseIcon}
          title="الفترة التجريبية"
          badge={<Badge tone="danger">انتهت</Badge>}
          className="border-danger/30 bg-danger/5"
        >
          {`انتهت في ${fmtDate(trial.ends_at)}، والبرنامج الآن للعرض فقط. اشترِ الباقة الأساسية للمتابعة.`}
        </Fact>
      )
    default:
      return (
        <Fact
          icon={LicenseIcon}
          title="الباقة الأساسية"
          badge={<Badge tone="success">مدفوعة</Badge>}
        >
          ترخيص البرنامج ملكك دائمًا، ولا ينتهي.
        </Fact>
      )
  }
}

function UpdatesCard({ until, trialEnded }: { until: string; trialEnded: boolean }) {
  const over = isExpired(until)
  return (
    <Fact
      icon={RefreshIcon}
      title="التحديثات"
      badge={<Badge tone={over ? 'neutral' : 'success'}>{over ? 'منتهية' : 'مشمولة'}</Badge>}
    >
      {!over
        ? `تحصل على كل إصدار يصدر حتى ${fmtDate(until)}.`
        : trialEnded
          ? 'انتهت مع الفترة التجريبية. الباقة الأساسية تشمل سنة تحديثات.'
          : `انتهت في ${fmtDate(until)}. برنامجك يعمل كما هو، والإصدارات الأحدث تحتاج إلى سنة تحديثات.`}
    </Fact>
  )
}

// devices is undefined while they load.
function BranchCard({
  branch: b,
  devices,
  onOrderPC,
}: {
  branch: EntitlementBranch
  devices?: EntitlementDevice[]
  onOrderPC?: () => void
}) {
  return (
    <Card className="flex min-w-0 flex-col gap-3 p-4">
      <div className="flex items-center gap-2.5">
        <BranchIcon className="size-5 shrink-0 text-primary" />
        <h3 className="min-w-0 truncate font-display font-bold">
          <bdi>{branchLabel(b)}</bdi>
        </h3>
        {b.status !== 'active' && (
          <Badge tone="neutral" className="shrink-0">
            مُعطّل
          </Badge>
        )}
        {onOrderPC && (
          <Button size="sm" variant="outline" className="ms-auto shrink-0" onClick={onOrderPC}>
            طلب جهاز
          </Button>
        )}
      </div>
      <dl className="grid grid-cols-2 gap-3 text-sm">
        <div>
          <dt className="text-xs text-muted-foreground">الأجهزة المستخدمة</dt>
          {/* Words between the numbers: a slash or an arrow reads backwards here. */}
          <dd className={cn('mt-0.5 font-medium', b.pcs_in_use >= b.pc_slots && 'text-warning')}>
            {`${toArabicDigits(b.pcs_in_use)} من ${toArabicDigits(b.pc_slots)}`}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">أجهزة AribLink المسموحة</dt>
          <dd className="mt-0.5 font-medium">{toArabicDigits(b.ariblink_slots)}</dd>
        </div>
      </dl>
      {devices && (
        <ul className="divide-y divide-border border-t border-border text-sm">
          {devices.map((d) => (
            <li key={d.id} className="flex items-center gap-2.5 py-2.5 last:pb-0">
              <DesktopIcon className="size-4 shrink-0 text-muted-foreground" />
              <div className="min-w-0">
                <div className="truncate font-medium">
                  <bdi>{d.machine_name || 'جهاز بلا اسم'}</bdi>
                </div>
                <div className="text-xs text-muted-foreground">
                  آخر ظهور: {relative(d.last_seen_at)}
                </div>
              </div>
            </li>
          ))}
          {devices.length === 0 && (
            <li className="pt-2.5 text-muted-foreground">لا توجد أجهزة مُفعّلة.</li>
          )}
        </ul>
      )}
    </Card>
  )
}
