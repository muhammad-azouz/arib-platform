import { useQuery } from '@tanstack/react-query'
import { ScrollText } from 'lucide-react'
import { adminApi } from '@/lib/api'
import { qk } from '@/lib/query'
import { AuditTable } from '@/components/AuditTable'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'

/** The audit log of one client. */
export function ClientHistoryCard({ accountId }: { accountId: string }) {
  const audit = useQuery({
    queryKey: qk.clientAudit(accountId),
    queryFn: () => adminApi.clientAudit(accountId),
  })

  return (
    <Card className="mb-6 overflow-hidden">
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <ScrollText className="size-4 text-muted-foreground" />
          History
        </CardTitle>
      </CardHeader>
      <CardContent className="p-0">
        <AuditTable
          entries={audit.data}
          isLoading={audit.isLoading}
          error={audit.error}
          showClient={false}
        />
      </CardContent>
    </Card>
  )
}
