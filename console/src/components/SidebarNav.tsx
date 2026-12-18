import { NavLink } from 'react-router-dom'
import { cn } from '@/lib/utils'
import { Brand } from '@/components/Brand'
import { TenantIcon, type IconComponent } from '@/components/icon'

export interface NavItem {
  to: string
  label: string
  icon: IconComponent
  end?: boolean
  // The D3 `view` code gating this section's nav entry. Absent means always
  // visible (spec D3: نظرة عامة/تنزيل التطبيق/الإعدادات need no code, and
  // النشاط التجاري has no `view` code at all — company.manage gates only
  // the edit form (T115), never the page, so a member without it still
  // reaches the read-only company profile).
  code?: string
}

interface SidebarNavProps {
  // Already permission-filtered by the caller (AppShell owns the D3 rule), so
  // this component renders every item it is given.
  items: NavItem[]
  // Called on any link click. The mobile drawer passes its close handler;
  // the desktop sidebar passes nothing.
  onNavigate?: () => void
}

/** Sidebar body shared by the desktop `<aside>` and the mobile drawer. */
export function SidebarNav({ items, onNavigate }: SidebarNavProps) {
  return (
    <>
      <Brand className="px-2 py-3 w-25 h-10" />

      <nav className="mt-6 flex flex-col gap-1">
        {items.map(({ to, label, icon: IconCmp, end }) => (
          <NavLink
            key={to}
            to={to}
            end={end}
            onClick={onNavigate}
            className={({ isActive }) =>
              cn(
                'group flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm font-medium transition-colors',
                isActive
                  ? 'bg-primary/10 text-primary'
                  : 'text-muted-foreground hover:bg-accent hover:text-foreground',
              )
            }
          >
            {({ isActive }) => (
              <>
                <IconCmp className="size-5" />
                {label}
                {isActive && <span className="ms-auto h-4 w-1 rounded-full bg-primary" />}
              </>
            )}
          </NavLink>
        ))}
      </nav>

      <NavLink
        to="/tenants"
        onClick={onNavigate}
        className="mt-auto flex items-center gap-2 rounded-lg px-3 py-2.5 text-sm text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
      >
        <TenantIcon className="size-5" />
        كل الأنشطة
      </NavLink>
    </>
  )
}
