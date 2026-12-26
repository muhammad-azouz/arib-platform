import { useState } from 'react'
import { addDays, format } from 'date-fns'
import { adminApi } from '@/lib/api'
import { branchName, useEntitlementChange } from '@/lib/entitlement'
import { fmtDate, isolate } from '@/lib/format'
import { sellableCodes, useModuleCatalog } from '@/lib/modules'
import { ModuleTreePicker } from '@/components/ModuleTreePicker'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { Field } from './Field'
import { ReasonDialog } from './ReasonDialog'
import type {
  BranchDevice,
  BranchSlots,
  EntitlementView,
  SlotKind,
} from '@/lib/types'

interface Props {
  view: EntitlementView
  onClose: () => void
}

const KIND_LABELS: Record<SlotKind, string> = {
  pc: 'PC slots',
  ariblink: 'AribLink terminals',
}

const slotsOf = (b: BranchSlots, kind: SlotKind) =>
  kind === 'pc' ? b.pc_slots : b.ariblink_slots

function KindField({
  value,
  onChange,
}: {
  value: SlotKind
  onChange: (kind: SlotKind) => void
}) {
  return (
    <Field label="Kind">
      <Select
        aria-label="Kind"
        value={value}
        onChange={(e) => onChange(e.target.value as SlotKind)}
      >
        <option value="pc">{KIND_LABELS.pc}</option>
        <option value="ariblink">{KIND_LABELS.ariblink}</option>
      </Select>
    </Field>
  )
}

/** Gives or takes slots without an invoice. */
export function ChangeSlotsDialog({
  view,
  branch,
  onClose,
}: Props & { branch: BranchSlots }) {
  const change = useEntitlementChange(view.tenant_id)
  const [kind, setKind] = useState<SlotKind>('pc')
  const [value, setValue] = useState('')
  const from = slotsOf(branch, kind)
  const to = Number(value)
  const least = kind === 'pc' ? Math.max(1, branch.pcs_in_use) : 1
  const valid = value !== '' && Number.isInteger(to) && to >= least

  return (
    <ReasonDialog
      title="Change slots"
      description={`${branchName(branch)} — without an invoice.`}
      placeholder="e.g. extra PC promised with the package"
      submitLabel="Change slots"
      incomplete={!valid || to === from}
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.setSlots(view.tenant_id, {
            branch_id: branch.id,
            kind,
            from,
            to,
            reason,
          }),
          `${KIND_LABELS[kind]}: ${from} → ${to}`,
        )
      }
    >
      <KindField value={kind} onChange={setKind} />
      <Field
        label={`New number (now ${from})`}
        hint={
          kind === 'pc'
            ? `${branch.pcs_in_use} in use. Release a PC first to go lower.`
            : undefined
        }
        error={value !== '' && !valid ? `At least ${least}` : undefined}
      >
        <Input
          aria-label="New number"
          type="number"
          min={least}
          value={value}
          onChange={(e) => setValue(e.target.value)}
        />
      </Field>
    </ReasonDialog>
  )
}

/** Moves one slot to another branch. */
export function MoveSlotDialog({
  view,
  branch,
  onClose,
}: Props & { branch: BranchSlots }) {
  const change = useEntitlementChange(view.tenant_id)
  const targets = view.branches.filter(
    (b) => !b.pending && b.status === 'active' && b.id !== branch.id,
  )
  const [kind, setKind] = useState<SlotKind>('pc')
  const [toId, setToId] = useState(targets[0]?.id ?? '')
  const to = targets.find((b) => b.id === toId)
  const from = slotsOf(branch, kind)
  const problem =
    from <= 1
      ? 'A branch keeps at least one.'
      : kind === 'pc' && branch.pcs_in_use >= from
        ? 'All of its slots are in use. Release a PC first.'
        : undefined

  return (
    <ReasonDialog
      title="Move a slot"
      description={`Takes one from ${branchName(branch)} and adds it to another branch.`}
      placeholder="e.g. they moved a cashier to the other branch"
      submitLabel="Move slot"
      incomplete={!to || !!problem}
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.moveSlot(view.tenant_id, {
            kind,
            from_branch_id: branch.id,
            to_branch_id: toId,
            from_slots: from,
            reason,
          }),
          `Slot moved to ${to ? branchName(to) : ''}`,
        )
      }
    >
      <KindField value={kind} onChange={setKind} />
      <Field
        label="To branch"
        error={problem}
        hint={
          to &&
          `${branchName(branch)}: ${from} → ${from - 1}. ${branchName(to)}: ${slotsOf(to, kind)} → ${slotsOf(to, kind) + 1}.`
        }
      >
        <Select
          aria-label="To branch"
          value={toId}
          onChange={(e) => setToId(e.target.value)}
        >
          {targets.map((b) => (
            <option key={b.id} value={b.id}>
              {b.name}
            </option>
          ))}
        </Select>
      </Field>
    </ReasonDialog>
  )
}

export function TenantModulesDialog({ view, onClose }: Props) {
  const change = useEntitlementChange(view.tenant_id)
  const { data } = useModuleCatalog()
  // AribLink terminals are slots of a branch here, not a module.
  const catalog = data?.filter((m) => m.code !== 'ariblink')
  const [edited, setEdited] = useState<string[] | null>(null)
  const owned = view.entitlement.Modules ?? []
  const modules =
    edited ??
    (catalog ? sellableCodes(catalog).filter((m) => owned.includes(m)) : [])

  return (
    <ReasonDialog
      title="Edit modules"
      description="For every PC of this tenant, from its next check-in. Removing a module locks its screens; no data is deleted."
      submitLabel="Save"
      incomplete={!catalog || edited === null}
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.setModules(view.tenant_id, modules, reason),
          'Modules updated',
        )
      }
    >
      <Field label="Modules">
        <ModuleTreePicker
          catalog={catalog}
          value={modules}
          onChange={setEdited}
          seats={0}
          onSeatsChange={() => {}}
        />
      </Field>
    </ReasonDialog>
  )
}

export function ExtendTrialDialog({ view, onClose }: Props) {
  const change = useEntitlementChange(view.tenant_id)
  const now = new Date()
  const ends = new Date(view.entitlement.TrialEndsAt ?? now)
  const [date, setDate] = useState(
    format(addDays(ends > now ? ends : now, 7), 'yyyy-MM-dd'),
  )
  const until = new Date(`${date}T23:59:59`) // the whole last day
  const valid = until > now && until > ends

  return (
    <ReasonDialog
      title="Extend the trial"
      description={
        view.entitlement.Cloud?.Interval === 'trial'
          ? 'The free cloud lasts as long as the trial.'
          : undefined
      }
      placeholder="e.g. still entering their products"
      submitLabel="Extend trial"
      incomplete={!valid}
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.extendTrial(view.tenant_id, until.toISOString(), reason),
          `Trial extended to ${fmtDate(until.toISOString())}`,
        )
      }
    >
      <Field
        label="Last day"
        hint={`Now: ${fmtDate(view.entitlement.TrialEndsAt)}`}
        error={date && !valid ? 'Must be later than it ends now' : undefined}
      >
        <Input
          aria-label="Last day"
          type="date"
          value={date}
          onChange={(e) => setDate(e.target.value)}
        />
      </Field>
    </ReasonDialog>
  )
}

export function ResetTrialDialog({ view, onClose }: Props) {
  const change = useEntitlementChange(view.tenant_id)
  const [machineId, setMachineId] = useState('')

  return (
    <ReasonDialog
      title="Start the trial again?"
      description="A full trial from today, for this tenant and the PCs it has. Free cloud lasts as long. A trial that already ends later is not cut short."
      submitLabel="Reset trial"
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.resetTrial(view.tenant_id, machineId.trim(), reason),
          'Trial started again',
        )
      }
    >
      <Field
        label="Machine ID (optional)"
        hint="A PC that is refused here because it already used a trial with another account"
      >
        <Input
          aria-label="Machine ID"
          value={machineId}
          onChange={(e) => setMachineId(e.target.value)}
          className="font-mono"
        />
      </Field>
    </ReasonDialog>
  )
}

export function ReleasePCDialog({
  view,
  device,
  onClose,
}: Props & { device: BranchDevice }) {
  const change = useEntitlementChange(view.tenant_id)
  const name = device.MachineName || device.MachineID
  return (
    <ReasonDialog
      title="Release this PC?"
      description={
        <>
          Frees the slot of{' '}
          <span className="font-mono text-foreground/80">{name}</span> for
          another PC. Ignores the limit of 3 releases in 30 days.
        </>
      }
      placeholder="e.g. the PC broke and was replaced"
      submitLabel="Release"
      destructive
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.releaseBranchDevice(view.tenant_id, device.ID, reason),
          `${isolate(name)} released`,
        )
      }
    />
  )
}
