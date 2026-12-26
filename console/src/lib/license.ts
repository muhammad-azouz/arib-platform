import { toArabicDigits } from './format'
import type { EntitlementBranch, InvoiceLine, ItemCode } from './types'

// Arabic wording of the license page, orders and invoices.

type Noun = { one: string; two: string; few: string; many: string }

const DAY: Noun = { one: 'يوم واحد', two: 'يومان', few: 'أيام', many: 'يومًا' }
const DEVICE: Noun = { one: 'جهاز واحد', two: 'جهازان', few: 'أجهزة', many: 'جهازًا' }
const YEAR: Noun = { one: 'سنة واحدة', two: 'سنتان', few: 'سنوات', many: 'سنة' }
const MONTH: Noun = { one: 'شهر واحد', two: 'شهران', few: 'أشهر', many: 'شهرًا' }

/** "يومان", "٥ أيام", "١٢ يومًا": Arabic changes the noun with the number. */
function count(n: number, noun: Noun): string {
  if (n === 1) return noun.one
  if (n === 2) return noun.two
  return `${toArabicDigits(n)} ${n % 100 >= 3 && n % 100 <= 10 ? noun.few : noun.many}`
}

export const daysLabel = (n: number) => count(n, DAY)
export const devicesLabel = (n: number) => count(n, DEVICE)

const ITEM_LABELS: Record<ItemCode, string> = {
  base_package: 'الباقة الأساسية',
  extra_branch: 'فرع إضافي',
  extra_pc: 'جهاز إضافي',
  extra_ariblink: 'جهاز AribLink إضافي',
  updates_year: 'سنة تحديثات',
  cloud_branch_month: 'مزامنة شهرية للفرع',
  cloud_branch_year: 'مزامنة سنوية للفرع',
  old_bill: 'اشتراك المزامنة (النظام السابق)',
}

export function itemLabel(code: ItemCode): string {
  return ITEM_LABELS[code] ?? code
}

/** How much of the item a line is for; empty for things sold one at a time. */
export function lineAmount(line: InvoiceLine): string {
  switch (line.code) {
    case 'extra_pc':
    case 'extra_ariblink':
      return devicesLabel(line.qty)
    case 'updates_year':
    case 'cloud_branch_year':
      return count(line.qty, YEAR)
    case 'cloud_branch_month':
      return count(line.qty, MONTH)
    default:
      return ''
  }
}

export function branchLabel(b: EntitlementBranch): string {
  return b.pending ? 'الفرع الأول (لم يُسجَّل بعد)' : b.name
}
