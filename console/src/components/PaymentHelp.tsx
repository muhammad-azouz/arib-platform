import { InfoIcon } from '@/components/icon'
import { Card } from '@/components/ui/card'
import { toArabicDigits } from '@/lib/format'

/**
 * How to pay. The one place for it: there is no payment gateway yet, so payment
 * details come from support. Replace the text here once they can be shown.
 * `invoiceNumber`: the invoice being paid; `invoices`: any of the list.
 */
export function PaymentHelp({
  invoiceNumber,
  invoices,
}: {
  invoiceNumber?: number
  invoices?: boolean
}) {
  return (
    <Card className="flex items-start gap-3 p-4 text-sm text-muted-foreground">
      <InfoIcon className="mt-0.5 size-5 shrink-0 text-info" />
      <p>
        {invoiceNumber !== undefined
          ? `للدفع، تواصل مع فريق الدعم واذكر رقم الفاتورة ${toArabicDigits(invoiceNumber)}، وسنرسل لك تفاصيل الدفع وتأكيد السداد. يُفعَّل طلبك بعد السداد.`
          : invoices
            ? 'لدفع فاتورة، تواصل مع فريق الدعم واذكر رقمها، وسنرسل لك تفاصيل الدفع وتأكيد السداد. يُفعَّل الطلب بعد السداد.'
            : 'لتجديد الاشتراك أو الاستفسار عن الفوترة، تواصل مع فريق الدعم وسنرسل لك تفاصيل الدفع وتأكيد السداد.'}
      </p>
    </Card>
  )
}
