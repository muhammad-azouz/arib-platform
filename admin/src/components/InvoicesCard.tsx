import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Plus, Receipt } from 'lucide-react'
import { toast } from 'sonner'
import { adminApi } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { describeLine, paymentEffects, useEntitlement } from '@/lib/entitlement'
import { qk } from '@/lib/query'
import { fmtDate, fmtMoney, isExpired } from '@/lib/format'
import type { Invoice, SettleResult, Tenant } from '@/lib/types'
import { ConfirmDialog } from '@/components/ConfirmDialog'
import { NewInvoiceDialog } from '@/components/dialogs/NewInvoiceDialog'
import { ReasonDialog } from '@/components/dialogs/ReasonDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

interface Props {
  tenant: Tenant
  accountId: string
}

/** Paid, but the tenant does not have everything it paid for yet. */
function unfinished(inv: Invoice, tenant: Tenant): string | null {
  if (inv.Status !== 'paid') return null
  if (!inv.AppliedAt) return 'Not applied yet'
  if (
    !tenant.DBName &&
    !isExpired(tenant.Entitlement?.Cloud?.PaidUntil) &&
    inv.Lines.some((l) => l.Code.startsWith('cloud_'))
  ) {
    return 'No sync database yet'
  }
  return null
}

/** Invoices of a tenant on the new license system. */
export function InvoicesCard({ tenant, accountId }: Props) {
  const qc = useQueryClient()
  const [adding, setAdding] = useState(false)
  const [paying, setPaying] = useState<Invoice | null>(null)
  const [cancelling, setCancelling] = useState<Invoice | null>(null)

  const query = useQuery({
    queryKey: qk.invoices(tenant.ID),
    queryFn: () => adminApi.listInvoices(tenant.ID),
  })
  const entitlement = useEntitlement(tenant.ID)
  const invoices = query.data ?? []

  const refresh = () => {
    qc.invalidateQueries({ queryKey: qk.invoices(tenant.ID) })
    qc.invalidateQueries({ queryKey: qk.entitlement(tenant.ID) })
    qc.invalidateQueries({ queryKey: qk.client(accountId) })
    qc.invalidateQueries({ queryKey: qk.audit })
  }

  // The payment is on record whatever these two say; Retry finishes the rest.
  function report(r: SettleResult, done: string) {
    if (r.apply_err) {
      toast.error(
        `Payment recorded, but the tenant did not get it yet (${r.apply_err}). Use Retry.`,
      )
    } else if (r.provision_err) {
      toast.warning(
        `${done}, but the sync database could not be created (${r.provision_err}). Use Retry.`,
      )
    } else {
      toast.success(r.provisioned ? `${done} — sync provisioned` : done)
    }
  }

  const pay = useMutation({
    mutationFn: (inv: Invoice) => adminApi.payInvoice(inv.ID),
    onSuccess: (r) => report(r, `Invoice #${r.invoice.Number} paid`),
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: refresh,
  })
  const retry = useMutation({
    mutationFn: (inv: Invoice) => adminApi.applyInvoice(inv.ID),
    onSuccess: (r) => report(r, `Invoice #${r.invoice.Number} applied`),
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: refresh,
  })

  return (
    <Card className="mb-6 overflow-hidden">
      <CardHeader className="flex-row items-center justify-between">
        <CardTitle className="flex items-center gap-2">
          <Receipt className="size-4 text-muted-foreground" />
          Invoices
          <span className="text-sm font-normal text-muted-foreground">
            — {tenant.Name}
          </span>
        </CardTitle>
        <Button
          size="sm"
          disabled={!entitlement.data}
          onClick={() => setAdding(true)}
        >
          <Plus className="size-4" />
          New invoice
        </Button>
      </CardHeader>
      <CardContent className="p-0">
        {query.isLoading ? (
          <div className="p-4">
            <Skeleton className="h-10 w-full" />
          </div>
        ) : query.isError ? (
          <p className="py-10 text-center text-sm text-danger">
            {errorMessage(query.error)}
          </p>
        ) : invoices.length === 0 ? (
          <p className="py-10 text-center text-sm text-muted-foreground">
            No invoices yet.
          </p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead>No.</TableHead>
                <TableHead>Items</TableHead>
                <TableHead>Total</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Issued</TableHead>
                <TableHead className="w-40" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {invoices.map((inv) => {
                const problem = unfinished(inv, tenant)
                return (
                  <TableRow key={inv.ID} className="hover:bg-transparent">
                    <TableCell className="font-medium tabular-nums">
                      #{inv.Number}
                    </TableCell>
                    <TableCell className="text-sm text-muted-foreground">
                      {inv.Lines.map((l, i) => (
                        <div key={i}>{describeLine(l)}</div>
                      ))}
                      {inv.Notes && (
                        <p className="mt-1 text-xs italic">{inv.Notes}</p>
                      )}
                    </TableCell>
                    <TableCell className="font-medium tabular-nums">
                      {fmtMoney(inv.Total, inv.Currency)}
                    </TableCell>
                    <TableCell>
                      <Badge
                        tone={
                          inv.Status === 'paid'
                            ? 'success'
                            : inv.Status === 'pending'
                              ? 'warning'
                              : 'muted'
                        }
                      >
                        {inv.Status}
                      </Badge>
                      {inv.PaidAt && (
                        <p className="mt-1 text-xs text-muted-foreground">
                          {fmtDate(inv.PaidAt)}
                        </p>
                      )}
                      {problem && (
                        <p className="mt-1 text-xs font-medium text-danger">
                          {problem}
                        </p>
                      )}
                    </TableCell>
                    <TableCell className="text-sm text-muted-foreground">
                      {fmtDate(inv.CreatedAt)}
                      <div className="text-xs">{inv.CreatedBy}</div>
                    </TableCell>
                    <TableCell className="text-right">
                      {inv.Status === 'pending' && (
                        <div className="flex justify-end gap-2">
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={!entitlement.data}
                            onClick={() => setPaying(inv)}
                          >
                            Mark paid
                          </Button>
                          <Button
                            variant="ghost"
                            size="sm"
                            className="text-danger hover:bg-danger/10 hover:text-danger"
                            onClick={() => setCancelling(inv)}
                          >
                            Cancel
                          </Button>
                        </div>
                      )}
                      {problem && (
                        <Button
                          variant="outline"
                          size="sm"
                          disabled={retry.isPending}
                          onClick={() => retry.mutate(inv)}
                        >
                          {retry.isPending ? 'Retrying…' : 'Retry'}
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        )}
      </CardContent>

      {adding && entitlement.data && (
        <NewInvoiceDialog
          tenant={tenant}
          view={entitlement.data}
          onClose={() => setAdding(false)}
        />
      )}
      {paying && entitlement.data && (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setPaying(null)}
          title={`Mark invoice #${paying.Number} paid?`}
          description={
            <>
              {fmtMoney(paying.Total, paying.Currency)} received. This cannot be
              undone, and changes at once:
              <span className="mt-2 grid gap-1 text-foreground">
                {paymentEffects(paying, entitlement.data).map((t) => (
                  <span key={t}>• {t}</span>
                ))}
              </span>
            </>
          }
          confirmLabel="Mark paid"
          onConfirm={async () => {
            await pay.mutateAsync(paying)
          }}
        />
      )}
      {cancelling && (
        <ReasonDialog
          title={`Cancel invoice #${cancelling.Number}?`}
          description="It stays on record as cancelled and can no longer be paid."
          submitLabel="Cancel invoice"
          destructive
          onClose={() => setCancelling(null)}
          onSubmit={async (reason) => {
            try {
              await adminApi.cancelInvoice(cancelling.ID, reason)
              toast.success(`Invoice #${cancelling.Number} cancelled`)
              return true
            } catch (e) {
              toast.error(errorMessage(e))
              return false
            } finally {
              refresh()
            }
          }}
        />
      )}
    </Card>
  )
}
