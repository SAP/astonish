import { Fragment, useState } from 'react'
import { ChevronDown, ChevronRight, Loader2 } from 'lucide-react'

import type { CodeEnvVersion, CodeEnvVersionStatus, CodeProject } from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { formatTimeAgo } from '@/components/fleet/fleetUtils'
import { cn } from '@/lib/utils'
import { formatBytes } from './projectFormat'

export interface EnvVersionsCardProps {
  project: CodeProject
}

const STATUS_CLASS: Record<CodeEnvVersionStatus, string> = {
  building: 'text-primary',
  proven: 'text-[color:var(--success)]',
  failed: 'text-destructive',
  superseded: 'text-muted-foreground',
}

/** Environment versions table (newest first); rows expand to the proof log. */
export default function EnvVersionsCard({ project }: EnvVersionsCardProps) {
  const [expanded, setExpanded] = useState<number | null>(null)
  const envs: CodeEnvVersion[] = project.envs ?? []

  return (
    <section className="space-y-3 rounded-xl border border-border px-4 py-3" aria-labelledby="env-versions-heading" data-testid="env-versions">
      <h2 id="env-versions-heading" className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Environment versions</h2>
      {envs.length === 0 ? (
        <p className="text-xs text-muted-foreground">No environment yet — open a session, get it working and click Save as environment.</p>
      ) : (
        <Table aria-label="Environment versions">
          <TableHeader>
            <TableRow>
              <TableHead>Version</TableHead>
              <TableHead>Status</TableHead>
              <TableHead>Commit</TableHead>
              <TableHead>Size</TableHead>
              <TableHead>Proven</TableHead>
              <TableHead>Reason</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {envs.map(env => {
              const current = env.version === project.currentEnv
              const open = expanded === env.version
              const detail = env.proofLog || env.testBaseline || ''
              const hasBaseline = !!detail
              return (
                <Fragment key={env.version}>
                  <TableRow
                    data-testid={`env-row-${env.version}`}
                    data-status={env.status}
                    aria-expanded={hasBaseline ? open : undefined}
                    onClick={hasBaseline ? () => setExpanded(open ? null : env.version) : undefined}
                    className={cn(hasBaseline && 'cursor-pointer')}
                  >
                    <TableCell className="font-medium">
                      <span className="inline-flex items-center gap-1.5">
                        {hasBaseline
                          ? (open ? <ChevronDown className="size-3.5 text-muted-foreground" aria-hidden /> : <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />)
                          : <span className="inline-block size-3.5" aria-hidden />}
                        Env v{env.version}
                        {current && <Badge variant="secondary">current</Badge>}
                      </span>
                    </TableCell>
                    <TableCell>
                      <Badge variant="outline" className={STATUS_CLASS[env.status] ?? 'text-muted-foreground'}>
                        {env.status === 'building' && <Loader2 className="animate-spin" aria-hidden />}
                        {env.status}
                      </Badge>
                    </TableCell>
                    <TableCell className="font-mono text-xs text-muted-foreground">{env.commitSha ? env.commitSha.slice(0, 7) : '—'}</TableCell>
                    <TableCell className="tabular-nums text-muted-foreground">{env.sizeBytes > 0 ? formatBytes(env.sizeBytes) : '—'}</TableCell>
                    <TableCell className="text-muted-foreground">{env.provenAt ? formatTimeAgo(env.provenAt) : '—'}</TableCell>
                    <TableCell className="max-w-[16rem] truncate text-muted-foreground" title={env.reason}>{env.reason || '—'}</TableCell>
                  </TableRow>
                  {open && hasBaseline && (
                    <TableRow className="hover:bg-transparent">
                      <TableCell colSpan={6}>
                        <p className="mb-1 text-xs text-muted-foreground">{env.proofLog ? 'Proof in a fresh container' : 'Test baseline'}</p>
                        <pre className="max-h-64 overflow-auto whitespace-pre-wrap rounded-md bg-muted px-3 py-2 font-mono text-xs text-muted-foreground" data-testid={`env-proof-${env.version}`}>
                          {detail}
                        </pre>
                      </TableCell>
                    </TableRow>
                  )}
                </Fragment>
              )
            })}
          </TableBody>
        </Table>
      )}
    </section>
  )
}
