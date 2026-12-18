import { useCallback, useEffect, useState } from 'react'
import { Activity, FileText, Play, RotateCw, Square } from 'lucide-react'

import { controlCodeService, fetchCodeServiceLogs, listCodeServices, type CodeService, type CodeServiceAction } from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface ServicesPaneProps {
  sessionId: string
  visible: boolean
}

const POLL_MS = 3000

function uptime(startedAt?: string): string {
  const started = Number(startedAt)
  if (!started) return ''
  const secs = Math.max(0, Math.floor(Date.now() / 1000 - started))
  if (secs < 60) return `${secs}s`
  if (secs < 3600) return `${Math.floor(secs / 60)}m`
  return `${Math.floor(secs / 3600)}h ${Math.floor((secs % 3600) / 60)}m`
}

function StatusDot({ service }: { service: CodeService }) {
  const color = service.status === 'running' ? 'bg-[color:var(--success)]' : service.status === 'exited' ? 'bg-destructive' : 'bg-muted-foreground/60'
  return <span className={cn('inline-block size-2 shrink-0 rounded-full', color)} aria-hidden />
}

function statusText(s: CodeService): string {
  if (s.status === 'exited') return s.exitCode !== undefined ? `exited ${s.exitCode}` : 'exited'
  return s.status
}

function ServiceRow({ sessionId, service, visible, onChanged }: { sessionId: string; service: CodeService; visible: boolean; onChanged: () => void }) {
  const [pending, setPending] = useState<CodeServiceAction | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [logsOpen, setLogsOpen] = useState(false)
  const [log, setLog] = useState('')

  const act = async (action: CodeServiceAction) => {
    setPending(action)
    setError(null)
    try {
      await controlCodeService(sessionId, service.name, action)
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setPending(null)
    }
  }

  useEffect(() => {
    if (!logsOpen || !visible) return
    let cancelled = false
    const load = async () => {
      try {
        const text = await fetchCodeServiceLogs(sessionId, service.name, 200)
        if (!cancelled) setLog(text)
      } catch (e) {
        if (!cancelled) setLog(e instanceof Error ? e.message : String(e))
      }
    }
    void load()
    const timer = window.setInterval(() => { void load() }, POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [logsOpen, visible, sessionId, service.name])

  const running = service.status === 'running'
  return (
    <li className="rounded-lg border border-border bg-card px-3 py-2" data-testid={`service-${service.name}`}>
      <div className="flex items-center gap-2">
        <StatusDot service={service} />
        <span className="font-mono text-xs font-medium text-foreground">{service.name}</span>
        {service.port ? <span className="font-mono text-[11px] text-muted-foreground">:{service.port}</span> : null}
        <span className="text-[11px] text-muted-foreground">{statusText(service)}</span>
        {running && service.startedAt && <span className="text-[11px] text-muted-foreground">· up {uptime(service.startedAt)}</span>}
        {running && service.pid ? <span className="text-[11px] text-muted-foreground">· pid {service.pid}</span> : null}
        <div className="ml-auto flex items-center gap-1">
          <Button size="sm" variant="ghost" aria-label={`Restart ${service.name}`} disabled={pending !== null} onClick={() => void act('restart')}>
            <RotateCw className={cn('size-3.5', pending === 'restart' && 'animate-spin')} aria-hidden /> Restart
          </Button>
          {running ? (
            <Button size="sm" variant="ghost" aria-label={`Stop ${service.name}`} disabled={pending !== null} onClick={() => void act('stop')}>
              <Square className="size-3.5" aria-hidden /> Stop
            </Button>
          ) : (
            <Button size="sm" variant="ghost" aria-label={`Start ${service.name}`} disabled={pending !== null} onClick={() => void act('start')}>
              <Play className="size-3.5" aria-hidden /> Start
            </Button>
          )}
          <Button size="sm" variant={logsOpen ? 'secondary' : 'ghost'} aria-label={`Logs of ${service.name}`} aria-pressed={logsOpen} onClick={() => setLogsOpen(o => !o)}>
            <FileText className="size-3.5" aria-hidden /> Logs
          </Button>
        </div>
      </div>
      <p className="mt-1 truncate font-mono text-[11px] text-muted-foreground" title={service.command}>{service.command}</p>
      {error && <p className="mt-1 text-xs text-destructive" role="alert">{error}</p>}
      {logsOpen && (
        <pre className="mt-2 max-h-64 overflow-auto rounded-md bg-muted p-2 font-mono text-[11px] whitespace-pre-wrap text-foreground" data-testid={`service-log-${service.name}`}>
          {log || 'No output yet.'}
        </pre>
      )}
    </li>
  )
}

/** Managed long-running processes in the session (servers, dev UIs, watchers). */
export default function ServicesPane({ sessionId, visible }: ServicesPaneProps) {
  const [services, setServices] = useState<CodeService[] | null>(null)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      const next = await listCodeServices(sessionId)
      setServices(next)
      setError(null)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [sessionId])

  useEffect(() => {
    if (!visible) return
    void load()
    const timer = window.setInterval(() => { void load() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [visible, load])

  if (error && services === null) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center" role="alert">
        <p className="text-sm text-destructive">Could not load services: {error}</p>
        <Button size="sm" variant="outline" onClick={() => void load()}>Retry</Button>
      </div>
    )
  }
  if (services === null) {
    return (
      <div className="space-y-2 p-3" aria-busy="true" data-testid="services-loading">
        <div className="h-10 animate-pulse rounded-lg bg-muted" />
        <div className="h-10 animate-pulse rounded-lg bg-muted" />
      </div>
    )
  }
  if (services.length === 0) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
        <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground"><Activity className="size-5" aria-hidden /></span>
        <p className="text-sm font-medium text-foreground">No services yet</p>
        <p className="max-w-xs text-xs text-muted-foreground">Long-running processes started by the agent or start-services.sh appear here.</p>
      </div>
    )
  }
  return (
    <div className="h-full overflow-auto p-3">
      {error && <p className="mb-2 text-xs text-destructive" role="alert">{error}</p>}
      <ul className="space-y-2">
        {services.map(s => <ServiceRow key={s.name} sessionId={sessionId} service={s} visible={visible} onChanged={() => void load()} />)}
      </ul>
    </div>
  )
}
