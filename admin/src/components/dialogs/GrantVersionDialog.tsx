import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { adminApi } from '@/lib/api'
import { errorMessage } from '@/lib/auth'
import { useEntitlementChange } from '@/lib/entitlement'
import { fmtDate } from '@/lib/format'
import { qk } from '@/lib/query'
import { Select } from '@/components/ui/select'
import { Field } from './Field'
import { ReasonDialog } from './ReasonDialog'
import type { EntitlementView } from '@/lib/types'

interface Props {
  view: EntitlementView
  onClose: () => void
}

/** Lets every PC of the tenant run one version its updates do not cover. */
export function GrantVersionDialog({ view, onClose }: Props) {
  const change = useEntitlementChange(view.tenant_id)
  const [version, setVersion] = useState('')
  const releases = useQuery({
    queryKey: qk.releases,
    queryFn: adminApi.releases,
  })
  const granted = view.entitlement.GrantedVersion

  return (
    <ReasonDialog
      title="Grant a version"
      description="All PCs of this tenant may run this version and older ones, for free. The updates date does not move, and a grant cannot be lowered later."
      placeholder="e.g. fixes the printing bug they reported"
      submitLabel="Grant version"
      incomplete={!version}
      onClose={onClose}
      onSubmit={(reason) =>
        change(
          adminApi.grantVersion(view.tenant_id, version, reason),
          `Version ${version} granted`,
        )
      }
    >
      <Field
        label="Version"
        hint={granted ? `Granted now: ${granted}` : 'From the changelog'}
        error={
          releases.isError
            ? errorMessage(releases.error)
            : releases.data?.length === 0
              ? 'The changelog has no versions yet.'
              : undefined
        }
      >
        <Select
          aria-label="Version"
          value={version}
          onChange={(e) => setVersion(e.target.value)}
        >
          <option value="">Choose a version…</option>
          {releases.data?.map((r) => (
            <option
              key={r.version}
              value={r.version}
              disabled={r.version === granted}
            >
              {r.version} — {fmtDate(r.publishedAtUtc)}
              {r.critical ? ' (critical)' : ''}
              {r.version === granted ? ' (granted)' : ''}
            </option>
          ))}
        </Select>
      </Field>
    </ReasonDialog>
  )
}
