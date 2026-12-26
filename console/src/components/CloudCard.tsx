import { useState } from 'react'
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
      {cloud.data_kept_until && (
        <p className="mt-1 text-sm font-medium">
          {`نحتفظ بنسخة بياناتك على خوادمنا حتى ${fmtDate(cloud.data_kept_until)} على الأقل، وبعدها قد نحذفها. بياناتك على أجهزتك لا تتأثر.`}
        </p>
      )}
      {cloud.data_deleted && (
        <p className="mt-1 text-sm font-medium">
          حُذفت نسخة بياناتك من خوادمنا بعد انتهاء مدة حفظها. بياناتك على أجهزتك كما هي، وإذا جدّدت
          الاشتراك فستحتاج إلى إعادة مزامنة كاملة من كل فرع.
        </p>
      )}
      {cloud.resync_since && (
        <ResyncNotice
          key={cloud.resync_since}
          storageKey={`arib.resync-done.${view.tenant_id}`}
          since={cloud.resync_since}
        />
      )}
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

/** Told once per deletion: the browser remembers that the merchant did it. */
function ResyncNotice({ storageKey, since }: { storageKey: string; since: string }) {
  const [done, setDone] = useState(() => localStorage.getItem(storageKey) === since)
  if (done) return null
  return (
    <div className="mt-3 rounded-lg border border-warning/30 bg-warning/5 p-3 text-sm">
      <p className="font-medium">مطلوب إعادة مزامنة كاملة</p>
      <p className="mt-1 text-foreground/80">
        حُذفت نسخة بياناتك من خوادمنا أثناء توقف الاشتراك. من إعدادات المزامنة في البرنامج، شغّل في كل
        فرع «إعادة التهيئة (مزامنة كاملة)» ثم «تمييز الصفوف غير المتتبعة» لتظهر بياناتك السابقة هنا.
      </p>
      <Button
        size="sm"
        variant="outline"
        className="mt-3"
        onClick={() => {
          localStorage.setItem(storageKey, since)
          setDone(true)
        }}
      >
        تمت في كل الفروع
      </Button>
    </div>
  )
}
