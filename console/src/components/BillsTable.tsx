import { fmtDate, fmtMoneyMinor } from '@/lib/format'
import type { Bill } from '@/lib/types'
import { Badge } from '@/components/ui/badge'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

/** Bills of the old billing system, newest period first. */
export function BillsTable({ bills }: { bills: Bill[] }) {
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>المبلغ</TableHead>
          <TableHead>الفترة</TableHead>
          <TableHead>الحالة</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {bills.map((b) => (
          <TableRow key={b.ID} className="hover:bg-transparent">
            <TableCell className="font-medium tabular-nums">
              {fmtMoneyMinor(b.Amount, b.Currency)}
            </TableCell>
            <TableCell className="text-sm text-muted-foreground">
              {fmtDate(b.StartsAt)} – {fmtDate(b.EndsAt)}
            </TableCell>
            <TableCell>
              <Badge tone={b.Status === 'paid' ? 'success' : 'muted'}>
                {b.Status === 'paid' ? 'مدفوعة' : 'ملغاة'}
              </Badge>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}
