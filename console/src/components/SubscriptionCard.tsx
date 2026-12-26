import type { ReactNode } from 'react'
import {
  fmtDate,
  isZeroTime,
  subscriptionStateLabel,
  subscriptionStateTone,
  toArabicDigits,
  type Tone,
} from '@/lib/format'
import { WalletIcon } from '@/components/icon'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import type { SubscriptionSummary } from '@/lib/types'

function stateMessage(summary: SubscriptionSummary): string {
  switch (summary.state) {
    case 'active':
      return `اشتراك المزامنة نشط حتى ${fmtDate(summary.ends_at)}.`
    case 'expiring':
      return `ينتهي اشتراك المزامنة خلال ${toArabicDigits(summary.days_left)} يوم، بتاريخ ${fmtDate(summary.ends_at)}. جدّد الاشتراك لتجنّب توقف المزامنة.`
    case 'grace':
      return `انتهت فترة الاشتراك، والمزامنة تعمل حاليًا ضمن فترة سماح حتى ${fmtDate(summary.grace_until)}. جدّد الاشتراك الآن لتفادي توقف المزامنة.`
    case 'expired':
      return `توقفت المزامنة — انتهى الاشتراك ولم يُجدَّد خلال فترة السماح. سجّل فاتورة جديدة لاستئناف المزامنة.`
    default:
      return 'فعّل اشتراك المزامنة لربط أجهزة الفروع ومزامنة بياناتها.'
  }
}

/**
 * State of the sync subscription. The wording is about a paid subscription;
 * `title`, `badge` and `message` replace it where that does not fit (free cloud).
 */
export function SubscriptionCard({
  summary,
  title = 'حالة الاشتراك',
  badge,
  message,
  children,
}: {
  summary: SubscriptionSummary
  title?: string
  badge?: { label: string; tone: Tone }
  message?: string
  children?: ReactNode
}) {
  const quiet = message !== undefined
  return (
    <Card
      className={
        !quiet && (summary.state === 'grace' || summary.state === 'expired')
          ? 'flex items-start gap-3 border-danger/30 bg-danger/5 p-4'
          : !quiet && summary.state === 'expiring'
            ? 'flex items-start gap-3 border-warning/30 bg-warning/5 p-4'
            : 'flex items-start gap-3 p-4'
      }
    >
      <div className="grid size-10 shrink-0 place-items-center rounded-xl bg-accent text-primary">
        <WalletIcon className="size-5" />
      </div>
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className="font-display text-sm font-bold">{title}</span>
          <Badge tone={badge?.tone ?? subscriptionStateTone(summary.state)}>
            {badge?.label ?? subscriptionStateLabel(summary.state)}
          </Badge>
        </div>
        <p className="mt-1 text-sm text-foreground/80">{message ?? stateMessage(summary)}</p>
        {!quiet && !isZeroTime(summary.ends_at) && summary.state === 'expired' && (
          <p className="mt-0.5 text-xs text-muted-foreground">
            {`انتهى في ${fmtDate(summary.ends_at)}`}
          </p>
        )}
        {children}
      </div>
    </Card>
  )
}
