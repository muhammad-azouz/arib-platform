import { useEffect, useState } from 'react'
import * as DialogPrimitive from '@radix-ui/react-dialog'
import { Button } from '@/components/ui/button'
import { SidebarNav, type NavItem } from '@/components/SidebarNav'
import { CloseIcon, NavMenuIcon } from '@/components/icon'

/**
 * Below `md`: a ☰ button that opens the sidebar as a drawer from the
 * inline-start edge (the right, in RTL).
 *
 * Built on the Radix Dialog primitive directly, not `ui/dialog`'s
 * `DialogContent`, which is a centered modal. Radix still handles the focus
 * trap, Esc and tap-outside to close, body scroll lock, and returning focus
 * to ☰.
 */
export function MobileNav({ items }: { items: NavItem[] }) {
  const [open, setOpen] = useState(false)

  // The trigger is md:hidden, but an open drawer would otherwise survive a
  // rotate/resize past md, along with Radix's scroll lock on <body>. Close it
  // when the viewport crosses into desktop. setOpen runs in the media-query
  // callback, not in the effect body.
  useEffect(() => {
    if (!open) return
    const mq = window.matchMedia('(min-width: 768px)')
    const onChange = (e: MediaQueryListEvent) => {
      if (e.matches) setOpen(false)
    }
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [open])

  return (
    <DialogPrimitive.Root open={open} onOpenChange={setOpen}>
      <DialogPrimitive.Trigger asChild>
        <Button variant="ghost" size="icon" className="shrink-0 md:hidden" aria-label="القائمة">
          <NavMenuIcon className="size-5" />
        </Button>
      </DialogPrimitive.Trigger>

      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-black/70 backdrop-blur-sm data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0" />
        <DialogPrimitive.Content
          // No description: the nav links are self-explanatory. Passing
          // undefined tells Radix that's deliberate, so it doesn't warn.
          aria-describedby={undefined}
          // Slide only under motion-safe. With reduced motion the panel just fades,
          // the same fallback index.css uses for the catalog drill animations.
          className="fixed inset-y-0 start-0 z-50 flex w-72 max-w-[85vw] flex-col overflow-y-auto border-e border-border bg-card p-4 shadow-2xl outline-none data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=open]:fade-in-0 data-[state=closed]:fade-out-0 data-[state=open]:duration-200 data-[state=closed]:duration-150 motion-safe:data-[state=open]:slide-in-from-start motion-safe:data-[state=closed]:slide-out-to-start"
        >
          <DialogPrimitive.Title className="sr-only">القائمة</DialogPrimitive.Title>
          <DialogPrimitive.Close asChild>
            <Button
              variant="ghost"
              size="icon"
              className="absolute end-3 top-3"
              aria-label="إغلاق القائمة"
            >
              <CloseIcon className="size-5" />
            </Button>
          </DialogPrimitive.Close>

          <SidebarNav items={items} onNavigate={() => setOpen(false)} />
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  )
}
