import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { zodResolver } from '@hookform/resolvers/zod'
import { z } from 'zod'
import { toast } from 'sonner'
import { errorMessage } from '@/lib/auth'
import { useBundle, useInviteMember, useRoles } from '@/lib/hooks'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { LoadingState } from '@/components/States'

const schema = z.object({
  email: z.string().min(1, 'البريد الإلكتروني مطلوب').email('بريد إلكتروني غير صالح'),
  roleId: z.string().min(1, 'اختر دورًا'),
})
type Form = z.infer<typeof schema>

const NO_BRANCHES_SELECTED = 'اختر فرعًا واحدًا على الأقل، أو فعّل «كل الفروع»'

/**
 * Invite-by-email dialog (T14, `POST …/members`, owner-only server-side).
 * The invited email gets a bare Account now if it doesn't have one yet
 * (tenant/service_members.go InviteMember) — they reach the console with the
 * existing OTP sign-in flow, unchanged; there is no separate accept step.
 *
 * T125 makes role + branches mandatory here (the same picker as
 * `AssignRoleDialog`), so a new member has real access on their very first
 * sign-in instead of landing with zero permissions until a separate
 * `AssignRoleDialog` pass — the API's role_id/branch_ids stay optional
 * server-side (T124) for other callers, but this dialog never sends them
 * empty.
 */
export function InviteMemberDialog({
  tenantId,
  open,
  onOpenChange,
}: {
  tenantId: string
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const invite = useInviteMember(tenantId)
  const rolesQuery = useRoles(tenantId)
  const { data: bundle } = useBundle(tenantId)

  const [allBranches, setAllBranches] = useState(true)
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [branchError, setBranchError] = useState<string | null>(null)

  const form = useForm<Form>({
    resolver: zodResolver(schema),
    defaultValues: { email: '', roleId: '' },
  })

  const reset = () => {
    form.reset({ email: '', roleId: '' })
    setAllBranches(true)
    setSelectedIds(new Set())
    setBranchError(null)
  }

  const toggleBranch = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const submit = form.handleSubmit(async (values) => {
    if (!allBranches && selectedIds.size === 0) {
      setBranchError(NO_BRANCHES_SELECTED)
      return
    }
    setBranchError(null)
    try {
      await invite.mutateAsync({
        email: values.email,
        roleId: values.roleId,
        branchIds: allBranches ? [] : [...selectedIds],
      })
      toast.success('تم إرسال الدعوة')
      reset()
      onOpenChange(false)
    } catch (err) {
      toast.error(errorMessage(err))
    }
  })

  const branches = bundle?.Branches ?? []

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (!o) reset()
        onOpenChange(o)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>دعوة عضو جديد</DialogTitle>
          <DialogDescription>
            يمكن للعضو المدعو الدخول إلى لوحة التحكم لهذا النشاط برمز تحقق يُرسل
            إلى بريده الإلكتروني.
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4" noValidate>
          <div className="space-y-1.5">
            <Label htmlFor="member-email">
              البريد الإلكتروني<span className="text-danger"> *</span>
            </Label>
            <Input
              id="member-email"
              type="email"
              dir="ltr"
              className="text-start"
              autoFocus
              placeholder="name@example.com"
              {...form.register('email')}
            />
            {form.formState.errors.email && (
              <p className="text-xs text-danger">{form.formState.errors.email.message}</p>
            )}
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="invite-role-id">
              الدور<span className="text-danger"> *</span>
            </Label>
            {rolesQuery.isLoading ? (
              <LoadingState rows={1} />
            ) : (
              <select
                id="invite-role-id"
                className="flex h-9 w-full rounded-md border border-input bg-background/40 px-3 py-1 text-sm shadow-sm transition-colors focus-visible:outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/30"
                {...form.register('roleId')}
              >
                <option value="">اختر دورًا</option>
                {(rolesQuery.data ?? []).map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.name}
                  </option>
                ))}
              </select>
            )}
            {form.formState.errors.roleId && (
              <p className="text-xs text-danger">{form.formState.errors.roleId.message}</p>
            )}
          </div>

          <div className="space-y-1.5">
            <Label>الفروع</Label>
            <div className="overflow-hidden rounded-lg border border-border">
              <label className="flex items-center gap-2 border-b border-border bg-card/50 p-2.5 text-sm">
                <input
                  type="checkbox"
                  checked={allBranches}
                  onChange={(e) => {
                    setAllBranches(e.target.checked)
                    if (e.target.checked) setBranchError(null)
                  }}
                />
                كل الفروع
              </label>
              {!allBranches && (
                <div className="max-h-40 overflow-y-auto">
                  {branches.length === 0 ? (
                    <p className="p-2.5 text-xs text-muted-foreground">لا توجد فروع بعد</p>
                  ) : (
                    branches.map((b) => (
                      <label
                        key={b.ID}
                        className="flex items-center gap-2 border-b border-border p-2.5 text-sm last:border-0"
                      >
                        <input
                          type="checkbox"
                          checked={selectedIds.has(b.ID)}
                          onChange={() => toggleBranch(b.ID)}
                        />
                        {b.Name}
                      </label>
                    ))
                  )}
                </div>
              )}
            </div>
            {branchError && <p className="text-xs text-danger">{branchError}</p>}
          </div>

          <DialogFooter>
            <Button type="submit" disabled={form.formState.isSubmitting}>
              إرسال الدعوة
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
