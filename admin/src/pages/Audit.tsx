import { useQuery } from '@tanstack/react-query'
import { adminApi } from '@/lib/api'
import { qk } from '@/lib/query'
import { AuditTable } from '@/components/AuditTable'
import { PageHeader } from '@/components/PageHeader'
import { Card } from '@/components/ui/card'

export function Audit() {
  const audit = useQuery({ queryKey: qk.audit, queryFn: adminApi.audit })

  return (
    <div>
      <PageHeader
        title="Audit log"
        description="Every sensitive admin action, newest first."
      />

      <Card className="overflow-hidden">
        <AuditTable
          entries={audit.data}
          isLoading={audit.isLoading}
          error={audit.error}
        />
      </Card>
    </div>
  )
}
