import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Pencil } from 'lucide-react'
import { adminApi } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { qk } from '@/lib/query'
import { fmtDateTime, fmtMoney, itemLabel } from '@/lib/format'
import { PageHeader } from '@/components/PageHeader'
import { EditPriceDialog } from '@/components/dialogs/EditPriceDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import type { CatalogItem } from '@/lib/types'

export function Prices() {
  const [editing, setEditing] = useState<CatalogItem | null>(null)
  const catalog = useQuery({ queryKey: qk.catalog, queryFn: adminApi.catalog })

  return (
    <div>
      <PageHeader
        title="Prices"
        description="What new invoices charge. Invoices already issued keep their prices."
      />

      <Card className="overflow-hidden">
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>Item</TableHead>
              <TableHead>Price</TableHead>
              <TableHead>Last changed</TableHead>
              <TableHead className="w-24" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {catalog.isLoading ? (
              Array.from({ length: 7 }).map((_, i) => (
                <TableRow key={i} className="hover:bg-transparent">
                  <TableCell colSpan={4}>
                    <Skeleton className="h-6" />
                  </TableCell>
                </TableRow>
              ))
            ) : catalog.isError ? (
              <TableRow className="hover:bg-transparent">
                <TableCell
                  colSpan={4}
                  className="py-12 text-center text-sm text-danger"
                >
                  {errorMessage(catalog.error)}
                </TableCell>
              </TableRow>
            ) : (
              catalog.data?.map((item) => (
                <TableRow key={item.Code} className="hover:bg-transparent">
                  <TableCell>
                    <div className="font-medium">{itemLabel(item.Code)}</div>
                    <div className="font-mono text-xs text-muted-foreground">
                      {item.Code}
                    </div>
                  </TableCell>
                  <TableCell className="font-medium tabular-nums">
                    {item.Amount === null ? (
                      <Badge tone="warning">No price — cannot be invoiced</Badge>
                    ) : (
                      fmtMoney(item.Amount, item.Currency)
                    )}
                  </TableCell>
                  <TableCell className="whitespace-nowrap text-sm text-muted-foreground">
                    {item.Amount === null ? '—' : fmtDateTime(item.UpdatedAt)}
                  </TableCell>
                  <TableCell className="text-right">
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => setEditing(item)}
                    >
                      <Pencil className="size-4" />
                      {item.Amount === null ? 'Set price' : 'Edit'}
                    </Button>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </Card>

      {editing && (
        <EditPriceDialog
          key={editing.Code}
          item={editing}
          onClose={() => setEditing(null)}
        />
      )}
    </div>
  )
}
