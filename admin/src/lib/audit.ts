import { fmtDate, fmtMoney, isolate, itemLabel } from './format'
import type { AuditLog, ItemCode, ModuleDef } from './types'

const NONE = 'none'

/**
 * What an audit record says beyond its action, one line per fact. The reason is
 * shown apart. Records differ by action, and old ones may lack a field, so every
 * field is read with care.
 */
export function auditDetails(
  entry: AuditLog,
  modules: ModuleDef[] | undefined,
): string[] {
  const meta = entry.Meta ?? {}
  const text = (key: string) => {
    const v = meta[key]
    return typeof v === 'string' || typeof v === 'number' ? String(v) : ''
  }
  const list = (key: string) => {
    const v = meta[key]
    return Array.isArray(v) ? v.map(String) : []
  }
  const money = (key: string) => {
    const v = meta[key]
    return typeof v === 'number' ? fmtMoney(v, text('currency') || 'EGP') : ''
  }
  const date = (key: string) => (text(key) ? fmtDate(text(key)) : NONE)
  const branch = (key: string) =>
    text(key) ? isolate(entry.Names?.[text(key)] ?? text(key)) : 'First branch'
  const moduleNames = (codes: string[]) =>
    codes
      .map((c) => modules?.find((m) => m.code === c)?.name_en ?? c)
      .join(', ')
  const moduleChange = (before: string[], after: string[]) => {
    const added = after.filter((m) => !before.includes(m))
    const removed = before.filter((m) => !after.includes(m))
    return [
      added.length > 0 && `Added: ${moduleNames(added)}`,
      removed.length > 0 && `Removed: ${moduleNames(removed)}`,
      !added.length && !removed.length && 'Same modules as before',
    ]
  }
  const dateChange = (label: string, key: string) =>
    `old_${key}` in meta &&
    (date(`old_${key}`) === date(`new_${key}`)
      ? `${label}: ${date(`new_${key}`)} (not changed)`
      : `${label}: ${date(`old_${key}`)} → ${date(`new_${key}`)}`)
  const kind = text('kind') === 'ariblink' ? 'AribLink' : 'PC'

  const lines = (): (string | false)[] => {
    switch (entry.Action) {
      case 'entitlement.set_slots':
        return [
          `${branch('branch_id')}: ${kind} slots ${text('old')} → ${text('new')}`,
        ]
      case 'entitlement.move_slot':
        return [
          `${kind} slot from ${branch('from_branch')} (${text('old_from')} → ${text('new_from')}) to ${branch('to_branch')}`,
        ]
      case 'entitlement.set_modules':
        return moduleChange(list('old'), list('new'))
      case 'entitlement.grant_version':
        return [`Version: ${text('old') || NONE} → ${text('new')}`]
      case 'entitlement.release_device':
        return [
          `${isolate(text('machine_name') || text('machine_id'))}, ${branch('branch_id')}`,
        ]
      case 'trial.extend':
      case 'trial.reset':
        return [
          dateChange('Trial ends', 'trial_ends_at'),
          dateChange('Updates until', 'updates_until'),
          dateChange('Free cloud until', 'cloud_until'),
          !!text('machine_id') && `Unblocked PC: ${text('machine_id')}`,
          !!text('old_trial_tenant') &&
            `Its trial was used by: ${isolate(entry.Names?.[text('old_trial_tenant')] ?? text('old_trial_tenant'))}`,
        ]
      case 'invoice.issue':
      case 'invoice.pay':
      case 'invoice.retry':
      case 'invoice.cancel':
        return [`Invoice #${text('number')}: ${money('total')}`]
      case 'catalog.set_price':
        return [
          `${itemLabel(entry.Target as ItemCode)}: ${money('old_amount') || 'no price'} → ${money('new_amount')}`,
        ]
      case 'bill.create':
        return [`${money('amount')}, ${date('starts_at')} – ${date('ends_at')}`]
      case 'assign_licenses':
        return [
          `Licenses: ${text('count')}`,
          list('modules').length > 0 && `Modules: ${moduleNames(list('modules'))}`,
        ]
      case 'set_license_status':
        return [`New status: ${text('status')}`]
      case 'extend_updates':
        return [
          `Updates until: ${text('updates_until') ? date('updates_until') : 'unlimited'}`,
        ]
      case 'update_license_modules':
        return [
          ...moduleChange(list('before'), list('after')),
          text('before_seats') !== text('after_seats') &&
            `Terminals: ${text('before_seats') || 0} → ${text('after_seats') || 0}`,
        ]
      case 'sign_offline':
        return [`PC: ${text('machine_id')}`]
      case 'tenant.migrate':
        return [
          `PCs: ${text('pcs')}, old bills: ${text('bills')}`,
          ...list('warnings').map((w) => `Look at this: ${w}`),
        ]
      case 'drop_tenant_db':
      case 'delete_tenant':
        return [!!text('db_name') && `Database: ${text('db_name')}`]
      default:
        return []
    }
  }
  return lines().filter((l): l is string => !!l)
}

/** Why it was done, if the action asks for a reason. */
export function auditReason(entry: AuditLog): string {
  const reason = entry.Meta?.reason
  return typeof reason === 'string' ? reason : ''
}
