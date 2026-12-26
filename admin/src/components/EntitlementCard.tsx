import { useState, type ReactNode } from 'react'
import {
  ArrowRightLeft,
  Blocks,
  CalendarClock,
  Gift,
  MoreHorizontal,
  RotateCcw,
  ShieldCheck,
  SlidersHorizontal,
  Unplug,
} from 'lucide-react'
import { errorMessage } from '@/lib/auth'
import { branchName, useEntitlement } from '@/lib/entitlement'
import {
  deviceStatusTone,
  fmtDate,
  isExpired,
  isZeroTime,
  relative,
  subscriptionStateLabel,
  subscriptionStateTone,
} from '@/lib/format'
import { useModuleCatalog } from '@/lib/modules'
import type {
  BranchDevice,
  EntitlementView,
  ModuleDef,
  Tenant,
} from '@/lib/types'
import { CopyId } from '@/components/CopyId'
import {
  ChangeSlotsDialog,
  ExtendTrialDialog,
  MoveSlotDialog,
  ReleasePCDialog,
  ResetTrialDialog,
  TenantModulesDialog,
} from '@/components/dialogs/EntitlementDialogs'
import { GrantVersionDialog } from '@/components/dialogs/GrantVersionDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

type Open =
  | { what: 'modules' | 'extend' | 'reset' | 'grant' }
  // By id: the dialog then shows the branch as it is now, also after a refusal.
  | { what: 'slots' | 'move'; branchId: string }
  | { what: 'release'; device: BranchDevice }

/** What a tenant on the new license system owns, and every change to it. */
export function EntitlementCard({ tenant }: { tenant: Tenant }) {
  const query = useEntitlement(tenant.ID)
  const { data: catalog } = useModuleCatalog()
  const [open, setOpen] = useState<Open | null>(null)
  const close = () => setOpen(null)
  const view = query.data

  return (
    <Card className="mb-6 overflow-hidden">
      <CardHeader className="flex-row items-center justify-between">
        <CardTitle className="flex items-center gap-2">
          <ShieldCheck className="size-4 text-muted-foreground" />
          License
          <span className="text-sm font-normal text-muted-foreground">
            — {tenant.Name}
          </span>
          {view && <TrialBadge view={view} />}
        </CardTitle>
        {view && (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline" size="sm">
                <SlidersHorizontal className="size-4" />
                Change
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => setOpen({ what: 'modules' })}>
                <Blocks className="size-4" />
                Modules…
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setOpen({ what: 'grant' })}>
                <Gift className="size-4" />
                Grant a version…
              </DropdownMenuItem>
              {view.trial !== 'none' && (
                <>
                  <DropdownMenuItem onSelect={() => setOpen({ what: 'extend' })}>
                    <CalendarClock className="size-4" />
                    Extend trial…
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => setOpen({ what: 'reset' })}>
                    <RotateCcw className="size-4" />
                    Reset trial…
                  </DropdownMenuItem>
                </>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
      </CardHeader>
      <CardContent className="p-0">
        {query.isError ? (
          <p className="py-10 text-center text-sm text-danger">
            {errorMessage(query.error)}
          </p>
        ) : !view ? (
          <div className="p-4">
            <Skeleton className="h-24 w-full" />
          </div>
        ) : (
          <>
            <Summary view={view} catalog={catalog} />
            <Branches view={view} onOpen={setOpen} />
            <PCs view={view} onOpen={setOpen} />
          </>
        )}
      </CardContent>

      {view && open && (
        <Dialogs view={view} open={open} onClose={close} />
      )}
    </Card>
  )
}

function Dialogs({
  view,
  open,
  onClose,
}: {
  view: EntitlementView
  open: Open
  onClose: () => void
}) {
  const props = { view, onClose }
  switch (open.what) {
    case 'modules':
      return <TenantModulesDialog {...props} />
    case 'grant':
      return <GrantVersionDialog {...props} />
    case 'extend':
      return <ExtendTrialDialog {...props} />
    case 'reset':
      return <ResetTrialDialog {...props} />
    case 'release':
      return <ReleasePCDialog {...props} device={open.device} />
    default: {
      const branch = view.branches.find((b) => b.id === open.branchId)
      if (!branch) return null
      return open.what === 'slots' ? (
        <ChangeSlotsDialog {...props} branch={branch} />
      ) : (
        <MoveSlotDialog {...props} branch={branch} />
      )
    }
  }
}

function TrialBadge({ view }: { view: EntitlementView }) {
  switch (view.trial) {
    case 'active':
      return <Badge tone="warning">Trial</Badge>
    case 'ended':
      return <Badge tone="danger">Trial ended</Badge>
    default:
      return <Badge tone="success">Paid</Badge>
  }
}

function Summary({
  view,
  catalog,
}: {
  view: EntitlementView
  catalog: ModuleDef[] | undefined
}) {
  const e = view.entitlement
  const onCloud = view.updates_included_until !== e.UpdatesUntil
  const cloudEnds =
    view.cloud.state === 'grace' ? view.cloud.grace_until : view.cloud.ends_at
  const modules = (e.Modules ?? []).map(
    (code) => catalog?.find((m) => m.code === code)?.name_en ?? code,
  )
  return (
    <div className="grid gap-px border-b border-border bg-border sm:grid-cols-4">
      <Cell label="Trial ends">
        {e.TrialEndsAt ? fmtDate(e.TrialEndsAt) : 'No trial — paid'}
      </Cell>
      <Cell label="Updates until" note={onCloud ? 'Included with cloud' : undefined}>
        <span
          className={
            isExpired(view.updates_included_until) ? 'text-danger' : undefined
          }
        >
          {fmtDate(view.updates_included_until)}
        </span>
      </Cell>
      <Cell label="Granted version">{e.GrantedVersion || '—'}</Cell>
      <Cell
        label="Cloud"
        note={
          e.Cloud && !isZeroTime(cloudEnds)
            ? `${e.Cloud.Interval === 'trial' ? 'Free with the trial, until' : 'Until'} ${fmtDate(cloudEnds)}`
            : undefined
        }
      >
        <Badge tone={subscriptionStateTone(view.cloud.state)}>
          {e.Cloud ? subscriptionStateLabel(view.cloud.state) : 'No cloud'}
        </Badge>
      </Cell>
      <Cell label="Modules" className="sm:col-span-4">
        <span className="text-muted-foreground">{modules.join(', ') || '—'}</span>
      </Cell>
    </div>
  )
}

function Cell({
  label,
  note,
  className = '',
  children,
}: {
  label: string
  note?: string
  className?: string
  children: ReactNode
}) {
  return (
    <div className={`bg-card px-4 py-3 ${className}`}>
      <div className="text-[10px] uppercase tracking-wide text-muted-foreground">
        {label}
      </div>
      <div className="mt-1 text-sm">{children}</div>
      {note && <div className="mt-1 text-xs text-muted-foreground">{note}</div>}
    </div>
  )
}

function Branches({
  view,
  onOpen,
}: {
  view: EntitlementView
  onOpen: (o: Open) => void
}) {
  const canMove = (id: string) =>
    view.branches.some((b) => !b.pending && b.status === 'active' && b.id !== id)
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Branch</TableHead>
          <TableHead>PCs in use</TableHead>
          <TableHead>AribLink</TableHead>
          <TableHead className="w-8" />
        </TableRow>
      </TableHeader>
      <TableBody>
        {view.branches.length === 0 && (
          <TableRow className="hover:bg-transparent">
            <TableCell
              colSpan={4}
              className="py-6 text-center text-sm text-muted-foreground"
            >
              No branches yet.
            </TableCell>
          </TableRow>
        )}
        {view.branches.map((b) => (
          <TableRow key={b.id || 'pending'} className="hover:bg-transparent">
            <TableCell className="font-medium">
              {branchName(b)}
              {b.status !== 'active' && (
                <Badge tone="muted" className="ml-2 capitalize">
                  {b.status}
                </Badge>
              )}
            </TableCell>
            <TableCell className="tabular-nums">
              {b.pcs_in_use} of {b.pc_slots}
            </TableCell>
            <TableCell className="tabular-nums">{b.ariblink_slots}</TableCell>
            <TableCell>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-8"
                    title="Slots"
                  >
                    <MoreHorizontal className="size-4" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem
                    onSelect={() => onOpen({ what: 'slots', branchId: b.id })}
                  >
                    <SlidersHorizontal className="size-4" />
                    Change slots…
                  </DropdownMenuItem>
                  {!b.pending && canMove(b.id) && (
                    <DropdownMenuItem
                      onSelect={() => onOpen({ what: 'move', branchId: b.id })}
                    >
                      <ArrowRightLeft className="size-4" />
                      Move a slot…
                    </DropdownMenuItem>
                  )}
                </DropdownMenuContent>
              </DropdownMenu>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

const RELEASED_BY: Record<string, string> = {
  app: 'from the app',
  admin: 'by an admin',
  move: 'moved to another slot',
}

function PCs({
  view,
  onOpen,
}: {
  view: EntitlementView
  onOpen: (o: Open) => void
}) {
  if (view.devices.length === 0) {
    return (
      <p className="border-t border-border py-6 text-center text-sm text-muted-foreground">
        No PCs activated yet.
      </p>
    )
  }
  return (
    <div className="border-t border-border">
      <Table>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead>PC</TableHead>
            <TableHead>Machine ID</TableHead>
            <TableHead>Branch</TableHead>
            <TableHead>Status</TableHead>
            <TableHead>Last seen</TableHead>
            <TableHead className="w-8" />
          </TableRow>
        </TableHeader>
        <TableBody>
          {view.devices.map((d) => {
            const branch = view.branches.find((b) => b.id === d.BranchID)
            return (
              <TableRow key={d.ID} className="hover:bg-transparent">
                <TableCell>
                  <div className="font-medium">{d.MachineName || '—'}</div>
                  <div className="text-xs uppercase text-muted-foreground">
                    {d.OS || 'unknown'}
                  </div>
                </TableCell>
                <TableCell>
                  <CopyId value={d.MachineID} label="Machine ID" truncate />
                </TableCell>
                <TableCell className="text-sm text-muted-foreground">
                  {branch ? branchName(branch) : 'No branch yet'}
                </TableCell>
                <TableCell>
                  <Badge tone={deviceStatusTone(d.Status)} className="capitalize">
                    {d.Status}
                  </Badge>
                  {d.ReleasedAt && (
                    <p className="mt-1 text-xs text-muted-foreground">
                      {fmtDate(d.ReleasedAt)}
                      {d.ReleasedBy && `, ${RELEASED_BY[d.ReleasedBy]}`}
                    </p>
                  )}
                </TableCell>
                <TableCell className="text-sm text-muted-foreground">
                  {relative(d.LastSeenAt)}
                </TableCell>
                <TableCell>
                  {d.Status === 'active' && (
                    <Button
                      variant="ghost"
                      size="icon"
                      className="size-8 text-danger hover:bg-danger/10 hover:text-danger"
                      title="Release PC"
                      onClick={() => onOpen({ what: 'release', device: d })}
                    >
                      <Unplug className="size-4" />
                    </Button>
                  )}
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}
