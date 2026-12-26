import { fmtDate, fmtMoneyMinor } from '@/lib/format'
import { itemLabel, lineAmount } from '@/lib/license'
import type { OrderQuote } from '@/lib/types'

/** The priced lines of an order or invoice, with the total. */
export function InvoiceLines({ quote }: { quote: OrderQuote }) {
  return (
    <dl className="space-y-2 text-sm">
      {quote.lines.map((l, i) => {
        const amount = lineAmount(l)
        return (
          <div key={i} className="flex items-start justify-between gap-3">
            <dt className="min-w-0">
              <div>{itemLabel(l.code)}</div>
              {(l.branch_name || amount || l.period_end) && (
                <div className="flex flex-wrap gap-x-1 text-xs text-muted-foreground">
                  {/* bdi: a Latin branch name must not reorder what is around it */}
                  {l.branch_name && <bdi className="break-words">{l.branch_name}</bdi>}
                  {l.period_end ? (
                    <span>
                      {l.code === 'old_bill'
                        ? `من ${fmtDate(l.period_start ?? l.period_end)} إلى ${fmtDate(l.period_end)}`
                        : `· الأيام المتبقية حتى ${fmtDate(l.period_end)}`}
                    </span>
                  ) : (
                    amount && <span>{l.branch_name ? `· ${amount}` : amount}</span>
                  )}
                </div>
              )}
            </dt>
            <dd className="shrink-0 tabular-nums">
              {fmtMoneyMinor(l.qty * l.unit_amount, quote.currency)}
            </dd>
          </div>
        )
      })}
      <div className="flex justify-between gap-3 border-t border-border pt-2 font-bold">
        <dt>الإجمالي</dt>
        <dd className="tabular-nums">{fmtMoneyMinor(quote.total, quote.currency)}</dd>
      </div>
    </dl>
  )
}
