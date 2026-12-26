import { toast } from 'sonner'
import { errorMessage } from '@/lib/auth'
import { useStartTrialCloud } from '@/lib/hooks'
import { fmtDate, type Tone } from '@/lib/format'
import { Button } from '@/components/ui/button'
import { SubscriptionCard } from '@/components/SubscriptionCard'
import type { EntitlementView } from '@/lib/types'

type Wording = { badge?: { label: string; tone: Tone }; message?: string }

/** Free or missing cloud needs its own words; paid cloud keeps the usual ones. */
function wording({ cloud }: EntitlementView): Wording {
  if (cloud.state === 'none') {
    return {
      message: cloud.free_available
        ? 'المزامنة تجمع بيانات فروعك وتعرضها هنا. جرّبها مجانًا حتى نهاية الفترة التجريبية، دون أي رسوم بعدها.'
        : 'لا يوجد اشتراك مزامنة. البرنامج لا يحتاج إليها ليعمل على أجهزتك.',
    }
  }
  if (!cloud.free) return {}
  if (cloud.state === 'expired') {
    return {
      badge: { label: 'منتهية', tone: 'neutral' },
      message: `انتهت المزامنة المجانية في ${fmtDate(cloud.ends_at)}.`,
    }
  }
  return {
    badge: { label: 'مجانية', tone: 'success' },
    message: `المزامنة مجانية حتى ${fmtDate(cloud.ends_at)}، وتتوقف بعدها دون أي رسوم.`,
  }
}

/** Sync of a tenant with an Entitlement, and the button for the trial's free one. */
export function CloudCard({ view, canStart }: { view: EntitlementView; canStart: boolean }) {
  const start = useStartTrialCloud(view.tenant_id)
  const { cloud } = view
  const running = cloud.state !== 'none' && cloud.state !== 'expired'

  const onStart = () =>
    start.mutate(undefined, {
      onSuccess: () => toast.success('تم تفعيل المزامنة المجانية'),
      onError: (err) => toast.error(errorMessage(err)),
    })

  return (
    <SubscriptionCard summary={cloud} title="المزامنة" {...wording(view)}>
      {running && !cloud.ready && (
        <p className="mt-1 text-sm text-warning">تجهيز المزامنة لم يكتمل بعد.</p>
      )}
      {cloud.free_available && canStart && (
        <Button size="sm" className="mt-3" onClick={onStart} disabled={start.isPending}>
          {running ? 'إكمال التجهيز' : 'جرّب المزامنة مجانًا'}
        </Button>
      )}
    </SubscriptionCard>
  )
}
