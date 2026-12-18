# Implementation Plan: Console — mobile navigation drawer

Tasks: `tasks/todo.md` §Phase 15 (T154–T156) · 2026-12-18

## Overview

Below `md` (768px), the console's header shows every nav item as an
unlabelled icon (`console/src/components/AppShell.tsx:161`). That is up to 13
icons in a row: it overflows a phone, and the icons are hard to tell apart.
Replace it with one menu button that opens the existing sidebar as a drawer
sliding in from the inline-start edge (the right, in RTL). The mobile header
then shows the current page's name.

Console-only. No API changes, no new dependency, and desktop looks exactly as
it does today.

## Architecture decisions (grounded in the code)

- **One nav list, rendered in two places.** The sidebar body (brand, the
  permission-filtered `nav` list with active styling, and the `كل الأنشطة`
  footer link) moves into `SidebarNav`. The desktop `<aside>` and the
  drawer both render it. The `nav` array and its `can(scope, …)` filter stay
  in `AppShell` and are passed in as a prop. That keeps the spec D3 rule
  (an item renders iff its `view` permission resolves true) in a single place.

- **Radix Dialog primitive directly, not `ui/dialog.tsx`'s `DialogContent`.**
  That wrapper is a centered modal (`left-1/2 top-1/2`, zoom animation,
  close button at `right-4`), which is the wrong shape for a drawer. Using
  `@radix-ui/react-dialog` directly still gives focus trapping, Esc and
  tap-outside to close, scroll lock and focus return to the trigger, all from
  a dependency we already have. The overlay reuses the same `bg-black/70
  backdrop-blur-sm` tokens so it looks like the app's other dialogs.

- **Close on navigation through `onNavigate`, not a `pathname` effect.**
  `SidebarNav` takes an optional `onNavigate` and calls it from each link's
  `onClick`. A `useEffect(() => setOpen(false), [pathname])` would trip
  `eslint-plugin-react-hooks` v7's set-state-in-effect rule. A side effect:
  tapping the page you're already on also closes the drawer, which is the
  behavior we want.

- **Close when the viewport crosses `md`.** If the drawer is open when a
  tablet rotates or a window widens, `md:hidden` alone would hide it but
  leave Radix's scroll lock on `<body>`. A `matchMedia('(min-width: 768px)')`
  `change` listener sets `open=false`. That setState happens in an event
  callback, so it is lint-clean.

- **Hamburger icon.** `MenuIcon` is already `MenuDots` and is used as the
  row-actions "⋮" in `Settings.tsx`/`Branches.tsx`, so it can't be reused.
  Add `NavMenuIcon = HamburgerMenu` (present in `@solar-icons/react`) to
  `components/icon.tsx`.

- **Motion.** Use `tw-animate-css` (already imported in `index.css`):
  `slide-in-from-start` / `slide-out-to-start` on the panel (logical, so it
  enters from the right in RTL) and fade on the overlay. Wrap it in
  `motion-safe:` the way the drill animations in `index.css` respect
  reduced motion.

## Mobile header, after

```
┌─────────────────────────────────┐
│ ☰  المخزون          🔍 ◉ 🔔 👤  │
```
Menu button, then `current.label` (truncated, so the deep-link-only
`التنبيهات والتعارضات` route still gets a name), then the existing right-hand
cluster unchanged. Breadcrumbs stay `md`+ only.

## Tasks

| Task | What | Size |
|------|------|------|
| T154 | Extract `SidebarNav`. Pure refactor, desktop pixel-identical | S |
| T155 | `MobileNav` drawer + header swap. Delete the icon strip | S |
| T156 | Edge cases: breakpoint auto-close, reduced motion, safe-area padding, focus/a11y labels | S |

T154 → T155 → T156, strictly in order. T154 ships alone if needed. T155 is
the user-visible change, and T156 is hardening.

## Verification model

- Gates: `pnpm exec tsc --noEmit`, `pnpm build`, `pnpm lint` (0 errors).
- Manual, `pnpm dev` + DevTools device mode at 360px, 390px and 768px:
  drawer opens and closes (button, overlay tap, Esc, link tap); Tab stays
  inside the drawer while it is open; focus returns to ☰ after closing; the
  page behind doesn't scroll; rotating or resizing past 768px with the drawer
  open leaves no stuck scroll lock; a scoped member (fewer permissions) sees
  the same reduced list in the drawer as on desktop.
- Desktop ≥768px: compare screenshots before and after T154. They must match.

## Risks and mitigations

- **Header crowding at 320px.** ☰ + title + 4 controls is about 40 + 4×36px,
  which leaves about 100px for the title. Mitigation: `min-w-0 truncate` on
  the title. If that's still too tight, the CommandPalette trigger can move
  into the drawer header (open question 2).
- **`slide-in-from-start` naming.** Confirm the logical utility exists in the
  installed `tw-animate-css` version. If it doesn't, fall back to
  `slide-in-from-right` scoped by `rtl:`.

## Out of scope / open questions

1. **Bottom tab bar + "المزيد".** Deferred. It needs a product decision on
   which 4 pages are primary, plus a fallback when a member lacks one of those
   `view` permissions. If it's built later, its "المزيد" tab opens this same
   drawer, so nothing here is thrown away.
2. Should the search trigger (CommandPalette) move into the drawer on phones?
   It stays in the header unless crowding proves a problem in T156.
