import { useForm } from 'react-hook-form'
import { zodResolver } from '@hookform/resolvers/zod'
import { z } from 'zod'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { adminApi } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { qk } from '@/lib/query'
import { fmtMoney, itemLabel } from '@/lib/format'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field } from './Field'
import type { CatalogItem } from '@/lib/types'

const schema = z.object({
  amount: z.coerce.number().min(0.01, 'Price must be greater than zero'),
})
type Values = z.input<typeof schema>

interface Props {
  item: CatalogItem
  onClose: () => void
}

export function EditPriceDialog({ item, onClose }: Props) {
  const qc = useQueryClient()
  const {
    register,
    handleSubmit,
    formState: { errors },
  } = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { amount: item.Amount === null ? '' : item.Amount / 100 },
  })

  const mutation = useMutation({
    mutationFn: (v: Values) =>
      adminApi.setPrice(item.Code, Math.round(Number(v.amount) * 100)), // major units -> minor
    onSuccess: (saved) => {
      toast.success(
        `${itemLabel(saved.Code)}: ${fmtMoney(saved.Amount ?? 0, saved.Currency)}`,
      )
      qc.invalidateQueries({ queryKey: qk.catalog })
      qc.invalidateQueries({ queryKey: qk.audit })
      onClose()
    },
    onError: (e) => toast.error(errorMessage(e)),
  })

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{itemLabel(item.Code)}</DialogTitle>
          <DialogDescription>
            Applies to invoices issued from now on.
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={handleSubmit((v) => mutation.mutate(v))}
          className="grid gap-4"
        >
          <Field label={`Price (${item.Currency})`} error={errors.amount?.message}>
            <Input
              type="number"
              step="0.01"
              min={0}
              autoFocus
              {...register('amount')}
            />
          </Field>
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" disabled={mutation.isPending}>
              {mutation.isPending ? 'Saving…' : 'Save price'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
