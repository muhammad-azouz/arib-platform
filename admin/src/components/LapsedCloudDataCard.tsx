import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { toast } from 'sonner'
import { adminApi } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { fmtDate, type Tone } from '@/lib/format'
import { qk } from '@/lib/query'
import type { LapsedCloudData } from '@/lib/types'
import { ConfirmDialog } from '@/components/ConfirmDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'

function warnings(t: LapsedCloudData): string {
  if (t.uncertain) return 'A warning email may not have arrived'
  if (t.day_sent_at) return `Warned on ${fmtDate(t.week_sent_at)} and ${fmtDate(t.day_sent_at)}`
  if (t.week_sent_at) return `Warned on ${fmtDate(t.week_sent_at)}, once more 1 day before`
  if (new Date(t.kept_until) < new Date()) return 'Not warned yet: check the mail server'
  return 'Not warned yet: 7 days before'
}

function status(t: LapsedCloudData): { label: string; tone: Tone } {
  if (t.unfinished) return { label: 'Deletion failed, try again', tone: 'danger' }
  if (t.deletable) return { label: 'Can be deleted', tone: 'warning' }
  return { label: 'Kept', tone: 'neutral' }
}

/** Clients whose sync stopped. Deleting their central data is always a click. */
export function LapsedCloudDataCard() {
  const qc = useQueryClient()
  const list = useQuery({ queryKey: qk.lapsedCloudData, queryFn: adminApi.lapsedCloudData })
  const [asking, setAsking] = useState<LapsedCloudData | null>(null)
  const remove = useMutation({
    mutationFn: (t: LapsedCloudData) => adminApi.deleteCloudData(t.tenant_id),
    onSuccess: (_, t) => toast.success(`Central data of ${t.name} deleted`),
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.lapsedCloudData })
      void qc.invalidateQueries({ queryKey: qk.audit })
    },
  })

  if (list.isError) {
    return (
      <Card className="mt-6 p-5 text-sm text-danger">
        Clients with lapsed cloud could not be loaded: {errorMessage(list.error)}
      </Card>
    )
  }
  if (!list.data?.length) return null
  return (
    <Card className="mt-6">
      <CardHeader>
        <CardTitle>Cloud ended, central data still kept</CardTitle>
        <CardDescription>
          Kept 30 days after sync stops. The owner gets an email 7 days and 1 day before.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <ul className="divide-y divide-border/70">
          {list.data.map((t) => {
            const s = status(t)
            return (
              <li
                key={t.tenant_id}
                className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 py-3 text-sm"
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <Link to={`/clients/${t.account_id}`} className="font-medium hover:underline">
                      <bdi>{t.name}</bdi>
                    </Link>
                    <Badge tone={s.tone}>{s.label}</Badge>
                    {t.awaiting_payment && <Badge tone="info">Cloud invoice waiting for payment</Badge>}
                  </div>
                  <div className="mt-0.5 text-xs text-muted-foreground">
                    {t.email} · Sync stopped {fmtDate(t.stopped_at)} · Kept until{' '}
                    {fmtDate(t.kept_until)} · {warnings(t)}
                  </div>
                </div>
                {t.deletable && (
                  <Button variant="outline" size="sm" onClick={() => setAsking(t)}>
                    Delete data…
                  </Button>
                )}
              </li>
            )
          })}
        </ul>
      </CardContent>
      <ConfirmDialog
        open={!!asking}
        onOpenChange={(open) => !open && setAsking(null)}
        title="Delete this client’s central data?"
        description={
          asking && (
            <>
              This deletes the central database of <bdi className="font-medium">{asking.name}</bdi> (
              {asking.email}) for good. The data on the client’s own PCs is not touched. If they renew
              later, every branch must run a full resync.
              {asking.awaiting_payment && (
                <span className="mt-2 block font-medium text-danger">
                  This client has an unpaid cloud invoice. Check whether they paid first.
                </span>
              )}
            </>
          )
        }
        confirmLabel="Delete central data"
        destructive
        onConfirm={async () => {
          if (asking) await remove.mutateAsync(asking).catch(() => {})
        }}
      />
    </Card>
  )
}
