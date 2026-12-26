import { Link } from 'react-router-dom'
import { auditDetails, auditReason } from '@/lib/audit'
import { errorMessage } from '@/lib/auth'
import { actionLabel, fmtDateTime } from '@/lib/format'
import { useModuleCatalog } from '@/lib/modules'
import type { AuditLog } from '@/lib/types'
import { CopyId } from '@/components/CopyId'
import { Badge } from '@/components/ui/badge'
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
  entries: AuditLog[] | undefined
  isLoading: boolean
  error: unknown
  /** Off where the page is about one client already. */
  showClient?: boolean
}

export function AuditTable({
  entries,
  isLoading,
  error,
  showClient = true,
}: Props) {
  const { data: modules } = useModuleCatalog()
  const columns = showClient ? 5 : 4

  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Action</TableHead>
          <TableHead>Details</TableHead>
          {showClient && <TableHead>Client</TableHead>}
          <TableHead>Actor</TableHead>
          <TableHead>When</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {isLoading ? (
          Array.from({ length: showClient ? 8 : 3 }).map((_, i) => (
            <TableRow key={i} className="hover:bg-transparent">
              <TableCell colSpan={columns}>
                <Skeleton className="h-6" />
              </TableCell>
            </TableRow>
          ))
        ) : error ? (
          <TableRow className="hover:bg-transparent">
            <TableCell
              colSpan={columns}
              className="py-12 text-center text-sm text-danger"
            >
              {errorMessage(error)}
            </TableCell>
          </TableRow>
        ) : entries && entries.length > 0 ? (
          entries.map((entry) => {
            const details = auditDetails(entry, modules)
            const reason = auditReason(entry)
            return (
              <TableRow key={entry.ID} className="hover:bg-transparent">
                <TableCell className="align-top">
                  <Badge tone="muted" className="whitespace-nowrap">
                    {actionLabel(entry.Action)}
                  </Badge>
                </TableCell>
                <TableCell className="min-w-56 align-top text-sm">
                  {details.map((d) => (
                    <div key={d}>{d}</div>
                  ))}
                  {reason && (
                    <p className="mt-0.5 whitespace-pre-wrap break-words text-xs text-muted-foreground">
                      Reason: <bdi>{reason}</bdi>
                    </p>
                  )}
                  {details.length === 0 && !reason && (
                    <span className="text-muted-foreground">—</span>
                  )}
                </TableCell>
                {showClient && (
                  <TableCell className="align-top text-sm">
                    <Client entry={entry} />
                  </TableCell>
                )}
                <TableCell className="align-top text-sm">
                  {entry.Actor}
                </TableCell>
                <TableCell className="whitespace-nowrap align-top text-sm text-muted-foreground">
                  {fmtDateTime(entry.CreatedAt)}
                </TableCell>
              </TableRow>
            )
          })
        ) : (
          <TableRow className="hover:bg-transparent">
            <TableCell
              colSpan={columns}
              className="py-12 text-center text-sm text-muted-foreground"
            >
              No audit entries yet.
            </TableCell>
          </TableRow>
        )}
      </TableBody>
    </Table>
  )
}

/** The client by name; the raw id if nobody is known by it (any more). */
function Client({ entry }: { entry: AuditLog }) {
  if (entry.ClientID) {
    return (
      <Link to={`/clients/${entry.ClientID}`} className="group block">
        <div className="font-medium group-hover:underline">
          {entry.ClientName || entry.ClientEmail}
        </div>
        {entry.ClientName && (
          <div className="text-xs text-muted-foreground">
            {entry.ClientEmail}
          </div>
        )}
      </Link>
    )
  }
  if (!entry.Target || entry.Action === 'catalog.set_price') {
    return <span className="text-muted-foreground">—</span>
  }
  return <CopyId value={entry.Target} label="Target" truncate />
}
