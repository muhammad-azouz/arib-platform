import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'
import { OrderPendingError } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { useEntitlement, useOrderQuote, useOrderable, usePlaceOrder } from '@/lib/hooks'
import { fmtMoneyMinor, toArabicDigits } from '@/lib/format'
import { itemLabel } from '@/lib/license'
import type { Invoice, ItemCode, LicenseOrderLine } from '@/lib/types'
import { InvoiceLines } from '@/components/InvoiceLines'
import { PaymentHelp } from '@/components/PaymentHelp'
import { LoadingState } from '@/components/States'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

const selectClass =
  'flex h-9 w-full rounded-md border border-input bg-background/40 px-3 py-1 text-sm shadow-sm transition-colors focus-visible:outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/30'

// Items ordered in a quantity, and what is counted. The others are one at a time.
const QTY_LABELS: Partial<Record<ItemCode, string>> = {
  extra_pc: 'عدد الأجهزة',
  extra_ariblink: 'عدد الأجهزة',
  updates_year: 'عدد السنوات',
  cloud_branch_month: 'عدد الأشهر',
  cloud_branch_year: 'عدد السنوات',
}
const MAX_QTY = 100 // as on the server

function useDebounced<T>(value: T, ms: number): T {
  const [late, setLate] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setLate(value), ms)
    return () => clearTimeout(t)
  }, [value, ms])
  return late
}

/** What to start with. An item that cannot be ordered now is explained instead. */
export interface OrderStart {
  code?: ItemCode
  branchId?: string
}

/**
 * Orders one item. The server prices it: the lines and total shown are its
 * answer, and the order is refused if they changed since. Nothing is active
 * until the invoice is paid. Mount it only while it is open, so each order
 * starts clean.
 */
export function OrderDialog({
  tenantId,
  start = {},
  onClose,
}: {
  tenantId: string
  start?: OrderStart
  onClose: () => void
}) {
  // The invoice this order led to; repeated = it was there before.
  const [placed, setPlaced] = useState<{ invoice: Invoice; repeated: boolean } | null>(null)

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] overflow-y-auto">
        {placed ? (
          <Placed {...placed} onClose={onClose} />
        ) : (
          <OrderForm tenantId={tenantId} start={start} onPlaced={setPlaced} />
        )}
      </DialogContent>
    </Dialog>
  )
}

function OrderForm({
  tenantId,
  start,
  onPlaced,
}: {
  tenantId: string
  start: OrderStart
  onPlaced: (p: { invoice: Invoice; repeated: boolean }) => void
}) {
  const itemsQuery = useOrderable(tenantId)
  const viewQuery = useEntitlement(tenantId)
  const place = usePlaceOrder(tenantId)
  const [chosen, setChosen] = useState<ItemCode | undefined>(start.code)
  const [branchId, setBranchId] = useState(start.branchId)
  const [branchName, setBranchName] = useState('')
  const [qtyText, setQtyText] = useState('1')

  const items = itemsQuery.data ?? []
  const branches = (viewQuery.data?.branches ?? []).filter(
    (b) => !b.pending && b.status === 'active',
  )
  const code = chosen ?? items[0]?.code
  const item = items.find((i) => i.code === code)
  const forBranch = code === 'extra_pc' || code === 'extra_ariblink'
  const branch = branchId ?? branches[0]?.id
  const qtyLabel = code && QTY_LABELS[code]
  const qty = qtyLabel ? Number(qtyText) : 1
  const qtyValid = Number.isInteger(qty) && qty >= 1 && qty <= MAX_QTY
  const name = branchName.trim()

  let line: LicenseOrderLine | null = null
  if (item && qtyValid && !(forBranch && !branch) && !(code === 'extra_branch' && name.length < 2)) {
    line = { code: item.code, qty }
    if (forBranch) line.branch_id = branch
    if (code === 'extra_branch') line.branch_name = name
  }

  // Compared as text, so typing does not ask for a price at every key.
  const wanted = JSON.stringify(line)
  const asked = useDebounced(wanted, 300)
  const order = JSON.parse(asked) as LicenseOrderLine | null
  const quoteQuery = useOrderQuote(tenantId, order)
  const settled = wanted === asked && !quoteQuery.isFetching
  const quote = order && settled && !quoteQuery.isError ? quoteQuery.data : undefined

  // isPending is a render late: a double click would send the order twice, and
  // the answer to the second one says that it was ordered before.
  const sending = useRef(false)
  const submit = () => {
    if (!order || !quote || sending.current) return
    sending.current = true
    place.mutate(
      { lines: [order], expectedTotal: quote.total },
      {
        onSuccess: (invoice) => onPlaced({ invoice, repeated: false }),
        onError: (err) => {
          sending.current = false
          if (err instanceof OrderPendingError) {
            onPlaced({ invoice: err.invoice, repeated: true })
            return
          }
          toast.error(errorMessage(err))
          void quoteQuery.refetch()
        },
      },
    )
  }

  return (
    <>
      <DialogHeader className="pt-3 text-start">
        <DialogTitle>طلب جديد</DialogTitle>
        <DialogDescription>
          نصدر لك فاتورة بالطلب، ويُفعَّل بعد سدادها.
        </DialogDescription>
      </DialogHeader>
      {itemsQuery.isLoading || viewQuery.isLoading ? (
        <LoadingState rows={2} />
      ) : itemsQuery.isError || viewQuery.isError ? (
        <p className="text-sm text-danger">
          {errorMessage(itemsQuery.error ?? viewQuery.error)}
        </p>
      ) : (
        <form
          className="space-y-4"
          noValidate
          onSubmit={(e) => {
            e.preventDefault()
            submit()
          }}
        >
          <div className="space-y-1.5">
            <Label htmlFor="order-item">ماذا تريد أن تطلب؟</Label>
            <select
              id="order-item"
              className={selectClass}
              value={item?.code ?? ''}
              onChange={(e) => {
                setChosen(e.target.value as ItemCode)
                setQtyText('1')
              }}
            >
              {!item && <option value="">اختر</option>}
              {items.map((i) => (
                <option key={i.code} value={i.code}>
                  {`${itemLabel(i.code)} — ${fmtMoneyMinor(i.amount, i.currency)}`}
                </option>
              ))}
            </select>
            {code && !item && (
              <p className="text-xs text-warning">
                {`«${itemLabel(code)}» غير متاح للطلب من هنا حاليًا — تواصل مع فريق الدعم.`}
              </p>
            )}
          </div>

          {item && forBranch && (
            <div className="space-y-1.5">
              <Label htmlFor="order-branch">الفرع</Label>
              <select
                id="order-branch"
                className={selectClass}
                value={branch}
                onChange={(e) => setBranchId(e.target.value)}
              >
                {branches.map((b) => (
                  <option key={b.id} value={b.id}>
                    {b.name}
                  </option>
                ))}
              </select>
            </div>
          )}

          {item?.code === 'extra_branch' && (
            <div className="space-y-1.5">
              <Label htmlFor="order-branch-name">اسم الفرع الجديد</Label>
              <Input
                id="order-branch-name"
                autoFocus
                maxLength={120}
                value={branchName}
                onChange={(e) => setBranchName(e.target.value)}
              />
              <p className="text-xs text-muted-foreground">
                يشمل الفرع جهازًا واحدًا، ويظهر في قائمة الفروع بعد السداد.
              </p>
            </div>
          )}

          {item && qtyLabel && (
            <div className="space-y-1.5">
              <Label htmlFor="order-qty">{qtyLabel}</Label>
              <Input
                id="order-qty"
                type="number"
                inputMode="numeric"
                min={1}
                max={MAX_QTY}
                value={qtyText}
                onChange={(e) => setQtyText(e.target.value)}
              />
              {!qtyValid && (
                <p className="text-xs text-danger">
                  {`اكتب عددًا صحيحًا من ${toArabicDigits(1)} إلى ${toArabicDigits(MAX_QTY)}`}
                </p>
              )}
            </div>
          )}

          {line && (
            <div className="rounded-lg border border-border bg-card/50 p-3" aria-live="polite">
              {quote ? (
                <InvoiceLines quote={quote} />
              ) : settled && quoteQuery.isError ? (
                <p className="text-sm text-danger">{errorMessage(quoteQuery.error)}</p>
              ) : (
                <p className="text-sm text-muted-foreground">جارٍ حساب الإجمالي…</p>
              )}
            </div>
          )}

          <DialogFooter>
            <Button type="submit" disabled={!quote || place.isPending}>
              تأكيد الطلب
            </Button>
          </DialogFooter>
        </form>
      )}
    </>
  )
}

function Placed({
  invoice,
  repeated,
  onClose,
}: {
  invoice: Invoice
  repeated: boolean
  onClose: () => void
}) {
  const number = toArabicDigits(invoice.number)
  const paid = invoice.status === 'paid' // and not in effect yet
  return (
    <>
      <DialogHeader className="pt-3 text-start">
        <DialogTitle>
          {repeated ? `هذا الطلب مسجّل في الفاتورة رقم ${number}` : `فاتورة رقم ${number}`}
        </DialogTitle>
        <DialogDescription>
          {paid
            ? 'الفاتورة مدفوعة ويجري تفعيلها الآن. لا حاجة إلى طلب جديد.'
            : repeated
              ? 'لم تُسدَّد هذه الفاتورة بعد، لذلك لم نسجّل طلبًا جديدًا.'
              : 'تم تسجيل طلبك، وهو بانتظار الدفع.'}
        </DialogDescription>
      </DialogHeader>
      <div className="rounded-lg border border-border bg-card/50 p-3">
        <InvoiceLines quote={invoice} />
      </div>
      {!paid && <PaymentHelp invoiceNumber={invoice.number} />}
      <DialogFooter>
        <Button onClick={onClose}>تم</Button>
      </DialogFooter>
    </>
  )
}
