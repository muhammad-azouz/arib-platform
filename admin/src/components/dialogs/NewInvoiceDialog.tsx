import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { adminApi } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { describeLine } from '@/lib/entitlement'
import { qk } from '@/lib/query'
import { fmtMoney, itemLabel } from '@/lib/format'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field } from './Field'
import type {
  CatalogItem,
  EntitlementView,
  ItemCode,
  OrderLine,
  Tenant,
} from '@/lib/types'

interface Row {
  key: number
  code: ItemCode
  qty: string
  branchId: string
  branchName: string
}

interface Props {
  tenant: Tenant
  view: EntitlementView
  onClose: () => void
}

const forBranch = (code: ItemCode) =>
  code === 'extra_pc' || code === 'extra_ariblink'
const soldOnce = (code: ItemCode) =>
  code === 'base_package' || code === 'extra_branch'

/** The rows as an order, or null while one of them is incomplete. */
function toOrder(rows: Row[]): OrderLine[] | null {
  const out: OrderLine[] = []
  for (const r of rows) {
    const line: OrderLine = {
      code: r.code,
      qty: soldOnce(r.code) ? 1 : Number(r.qty),
    }
    if (!Number.isInteger(line.qty) || line.qty < 1) return null
    if (forBranch(r.code)) {
      if (!r.branchId) return null
      line.branch_id = r.branchId
    }
    if (r.code === 'extra_branch') {
      if (!r.branchName.trim()) return null
      line.branch_name = r.branchName.trim()
    }
    out.push(line)
  }
  return out.length ? out : null
}

function useDebounced<T>(value: T, ms: number): T {
  const [late, setLate] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setLate(value), ms)
    return () => clearTimeout(t)
  }, [value, ms])
  return late
}

/**
 * Issues a pending invoice. The server prices it: the lines and the total shown
 * are its answer, and issuing is refused if they changed since.
 */
export function NewInvoiceDialog({ tenant, view, onClose }: Props) {
  const qc = useQueryClient()
  const branches = view.branches.filter(
    (b) => !b.pending && b.status === 'active',
  )
  const newRow = (key: number, code: ItemCode): Row => ({
    key,
    code,
    qty: '1',
    branchId: branches[0]?.id ?? '',
    branchName: '',
  })
  const [rows, setRows] = useState<Row[]>([
    newRow(0, view.trial === 'none' ? 'extra_pc' : 'base_package'),
  ])
  const [notes, setNotes] = useState('')

  const catalog = useQuery({ queryKey: qk.catalog, queryFn: adminApi.catalog })

  // Compared as text, so typing in a name does not ask for a price each time.
  const wanted = JSON.stringify(toOrder(rows))
  const asked = useDebounced(wanted, 300)
  const order = JSON.parse(asked) as OrderLine[] | null
  const preview = useQuery({
    queryKey: qk.invoicePreview(tenant.ID, order),
    queryFn: () => adminApi.previewInvoice(tenant.ID, order ?? []),
    enabled: !!order,
    staleTime: 0,
    gcTime: 0,
    retry: false,
  })
  const settled = wanted === asked && !preview.isFetching
  const quote = settled && order && !preview.isError ? preview.data : undefined

  const issue = useMutation({
    mutationFn: () => {
      if (!order || !quote) throw new Error('The total is not known yet')
      return adminApi.issueInvoice(tenant.ID, {
        lines: order,
        notes: notes.trim(),
        expected_total: quote.total,
      })
    },
    onSuccess: (inv) => {
      toast.success(
        `Invoice #${inv.Number} issued: ${fmtMoney(inv.Total, inv.Currency)}`,
      )
      qc.invalidateQueries({ queryKey: qk.invoices(tenant.ID) })
      qc.invalidateQueries({ queryKey: qk.audit })
      onClose()
    },
    onError: (e) => {
      toast.error(errorMessage(e))
      qc.invalidateQueries({ queryKey: qk.catalog })
      preview.refetch()
    },
  })

  const update = (key: number, change: Partial<Row>) =>
    setRows((all) => all.map((r) => (r.key === key ? { ...r, ...change } : r)))

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] max-w-2xl overflow-y-auto">
        <DialogHeader>
          <DialogTitle>New invoice</DialogTitle>
          <DialogDescription>
            For{' '}
            <span className="font-mono text-foreground/80">{tenant.Name}</span>.
            Nothing changes for the tenant until it is marked paid.
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            issue.mutate()
          }}
          className="grid gap-4"
        >
          <div className="grid gap-3">
            {rows.map((r) => (
              <div key={r.key} className="flex items-end gap-2">
                <div className="min-w-0 flex-1">
                  <Field label="Item">
                    <Select
                      aria-label="Item"
                      value={r.code}
                      onChange={(e) =>
                        update(r.key, { code: e.target.value as ItemCode })
                      }
                    >
                      {catalog.data ? (
                        catalog.data.map((item) => (
                          <ItemOption
                            key={item.Code}
                            item={item}
                            paid={view.trial === 'none'}
                          />
                        ))
                      ) : (
                        <option value={r.code}>{itemLabel(r.code)}</option>
                      )}
                    </Select>
                  </Field>
                </div>
                {forBranch(r.code) && (
                  <div className="w-44">
                    <Field label="Branch">
                      <Select
                        aria-label="Branch"
                        value={r.branchId}
                        onChange={(e) =>
                          update(r.key, { branchId: e.target.value })
                        }
                      >
                        {branches.length === 0 && (
                          <option value="">No branch registered yet</option>
                        )}
                        {branches.map((b) => (
                          <option key={b.id} value={b.id}>
                            {b.name}
                          </option>
                        ))}
                      </Select>
                    </Field>
                  </div>
                )}
                {r.code === 'extra_branch' && (
                  <div className="w-44">
                    <Field label="New branch name">
                      <Input
                        aria-label="New branch name"
                        value={r.branchName}
                        onChange={(e) =>
                          update(r.key, { branchName: e.target.value })
                        }
                      />
                    </Field>
                  </div>
                )}
                {!soldOnce(r.code) && (
                  <div className="w-20">
                    <Field label={quantityLabel(r.code)}>
                      <Input
                        aria-label={quantityLabel(r.code)}
                        type="number"
                        min={1}
                        max={100}
                        value={r.qty}
                        onChange={(e) => update(r.key, { qty: e.target.value })}
                      />
                    </Field>
                  </div>
                )}
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  title="Remove item"
                  disabled={rows.length === 1}
                  onClick={() =>
                    setRows((all) => all.filter((x) => x.key !== r.key))
                  }
                >
                  <Trash2 className="size-4" />
                </Button>
              </div>
            ))}
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="justify-self-start"
              onClick={() =>
                setRows((all) => [
                  ...all,
                  newRow(Math.max(...all.map((x) => x.key)) + 1, 'extra_pc'),
                ])
              }
            >
              <Plus className="size-4" />
              Add item
            </Button>
          </div>

          <div className="rounded-md border border-border bg-card/50 p-3 text-sm">
            {!toOrder(rows) ? (
              <p className="text-muted-foreground">
                Complete every item to see the total.
              </p>
            ) : settled && preview.isError ? (
              <p className="text-danger">{errorMessage(preview.error)}</p>
            ) : !quote ? (
              <p className="text-muted-foreground">Calculating…</p>
            ) : (
              <div className="grid gap-1.5">
                {quote.lines.map((l, i) => (
                  <div key={i} className="flex justify-between gap-4">
                    <span className="text-muted-foreground">
                      {describeLine(l)}
                    </span>
                    <span className="tabular-nums">
                      {fmtMoney(l.UnitAmount * l.Qty, quote.currency)}
                    </span>
                  </div>
                ))}
                <div className="mt-1 flex justify-between gap-4 border-t border-border pt-2 font-semibold">
                  <span>Total</span>
                  <span className="tabular-nums" data-testid="invoice-total">
                    {fmtMoney(quote.total, quote.currency)}
                  </span>
                </div>
              </div>
            )}
          </div>

          <Field label="Notes">
            <Textarea
              aria-label="Notes"
              value={notes}
              onChange={(e) => setNotes(e.target.value)}
            />
          </Field>
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" disabled={!quote || issue.isPending}>
              {issue.isPending ? 'Issuing…' : 'Issue invoice'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function quantityLabel(code: ItemCode): string {
  if (code === 'cloud_branch_month') return 'Months'
  if (code === 'cloud_branch_year' || code === 'updates_year') return 'Years'
  return 'Quantity'
}

function ItemOption({ item, paid }: { item: CatalogItem; paid: boolean }) {
  const why =
    item.Amount === null
      ? ' (no price yet)'
      : item.Code === 'base_package' && paid
        ? ' (already paid)'
        : ''
  return (
    <option value={item.Code} disabled={!!why}>
      {itemLabel(item.Code)}
      {why}
    </option>
  )
}
