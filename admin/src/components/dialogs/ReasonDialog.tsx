import { useState, type ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field } from './Field'

interface Props {
  title: string
  description?: ReactNode
  /** Fields above the reason. */
  children?: ReactNode
  placeholder?: string
  submitLabel: string
  destructive?: boolean
  /** The fields above are not complete yet. */
  incomplete?: boolean
  onClose: () => void
  /** Resolves to true when the change was made; the dialog then closes. */
  onSubmit: (reason: string) => Promise<boolean>
}

/**
 * A change that needs a reason for the audit log. Mount it only while open, so
 * it starts empty each time.
 */
export function ReasonDialog({
  title,
  description,
  children,
  placeholder,
  submitLabel,
  destructive,
  incomplete,
  onClose,
  onSubmit,
}: Props) {
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setBusy(true)
    try {
      if (await onSubmit(reason.trim())) onClose()
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description && <DialogDescription>{description}</DialogDescription>}
        </DialogHeader>
        <form onSubmit={submit} className="grid gap-4">
          {children}
          <Field label="Reason" hint="Kept in the audit log">
            <Textarea
              aria-label="Reason"
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              placeholder={placeholder}
            />
          </Field>
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>
              Cancel
            </Button>
            <Button
              type="submit"
              variant={destructive ? 'destructive' : 'default'}
              disabled={busy || incomplete || !reason.trim()}
            >
              {busy ? 'Working…' : submitLabel}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
