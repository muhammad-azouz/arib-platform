import { addMonths } from 'date-fns'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { adminApi } from './api'
import { errorMessage } from './auth'
import { fmtDate, isolate, itemLabel } from './format'
import { qk } from './query'
import type {
  BranchSlots,
  EntitlementView,
  Invoice,
  InvoiceLine,
} from './types'

export function useEntitlement(tenantId: string) {
  return useQuery({
    queryKey: qk.entitlement(tenantId),
    queryFn: () => adminApi.entitlement(tenantId),
  })
}

/**
 * Runs a change and shows its result. The answer is the entitlement as it is
 * now. After a refusal it is read again: the numbers may have changed meanwhile.
 */
export function useEntitlementChange(tenantId: string) {
  const qc = useQueryClient()
  return async (change: Promise<EntitlementView>, done: string) => {
    try {
      qc.setQueryData(qk.entitlement(tenantId), await change)
      toast.success(done)
      return true
    } catch (e) {
      toast.error(errorMessage(e))
      qc.invalidateQueries({ queryKey: qk.entitlement(tenantId) })
      return false
    } finally {
      qc.invalidateQueries({ queryKey: qk.audit })
    }
  }
}

/** The first branch has no name until a PC or the merchant registers it. */
export function branchName(b: Pick<BranchSlots, 'pending' | 'name'>): string {
  return b.pending ? 'First branch (not registered yet)' : isolate(b.name)
}

/** One line of an invoice in words: "2 × Extra PC — Main". */
export function describeLine(l: InvoiceLine): string {
  const isCloud = l.Code.startsWith('cloud_')
  const where = l.BranchName
    ? isolate(l.BranchName)
    : isCloud
      ? 'First branch'
      : ''
  const what =
    l.Code === 'old_bill'
      ? `${itemLabel(l.Code)}, ${fmtDate(l.PeriodStart)} – ${fmtDate(l.PeriodEnd)}`
      : l.PeriodEnd
        ? `Cloud, days left until ${fmtDate(l.PeriodEnd)}`
        : itemLabel(l.Code)
  return `${l.Qty > 1 ? `${l.Qty} × ` : ''}${what}${where ? ` — ${where}` : ''}`
}

/** What marking an invoice paid now will change, for the confirmation. */
export function paymentEffects(inv: Invoice, v: EntitlementView): string[] {
  const now = new Date()
  const out: string[] = []
  const later = (a: Date, iso?: string) =>
    iso && new Date(iso) > a ? new Date(iso) : a

  const updates = inv.Lines.find(
    (l) => l.Code === 'base_package' || l.Code === 'updates_year',
  )
  if (updates) {
    if (updates.Code === 'base_package' && v.trial !== 'none') {
      out.push('The trial ends: this tenant is a paying customer')
    }
    const until = later(
      addMonths(now, 12 * updates.Qty),
      v.entitlement.UpdatesUntil,
    )
    out.push(
      `Updates: ${fmtDate(v.entitlement.UpdatesUntil)} → ${fmtDate(until.toISOString())}`,
    )
  }

  for (const l of inv.Lines.filter((l) => l.Code === 'extra_branch')) {
    out.push(`New branch “${isolate(l.BranchName)}” with 1 PC and 1 AribLink`)
  }

  for (const [code, field, unit] of [
    ['extra_pc', 'pc_slots', 'PCs'],
    ['extra_ariblink', 'ariblink_slots', 'AribLink'],
  ] as const) {
    const added = new Map<string, number>()
    for (const l of inv.Lines.filter((l) => l.Code === code)) {
      added.set(l.BranchID, (added.get(l.BranchID) ?? 0) + l.Qty)
    }
    for (const [id, n] of added) {
      const b = v.branches.find((b) => b.id === id)
      if (b) out.push(`${branchName(b)}: ${b[field]} → ${b[field] + n} ${unit}`)
    }
  }

  // Cloud is billed per branch but is one subscription, so one line tells all.
  const cloud = inv.Lines.find((l) => l.Code.startsWith('cloud_') && !l.PeriodEnd)
  if (cloud) {
    const months = cloud.Code === 'cloud_branch_year' ? 12 : 1
    const old = v.entitlement.Cloud
    const until = addMonths(later(now, old?.PaidUntil), months * cloud.Qty)
    out.push(
      `Cloud: ${old ? fmtDate(old.PaidUntil) : 'none'} → ${fmtDate(until.toISOString())}`,
    )
  }
  return out
}
