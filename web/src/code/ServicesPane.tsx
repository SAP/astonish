import { useCallback, useEffect, useState } from 'react'
import { FileCode2, FileText, Loader2, Play, RotateCw, Square, Star } from 'lucide-react'

import {
  controlCodeService, fetchCodeServiceLogs, fetchMakeTargets, listCodeServices, runMakeTarget, setPinnedTargets,
  type CodeMakeTarget, type CodeMakeTargets, type CodeService, type CodeServiceAction,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

/** Where Services data comes from (Code Cloud API by default). */
export interface ServicesDataSource {
  makeTargets: (sid: string) => Promise<CodeMakeTargets>
  runTarget: (sid: string, target: string) => Promise<CodeService>
  list: (sid: string) => Promise<CodeService[]>
  control: (sid: string, name: string, action: CodeServiceAction) => Promise<CodeService>
  logs: (sid: string, name: string, tail?: number) => Promise<string>
}

export const codeServicesSource: ServicesDataSource = {
  makeTargets: fetchMakeTargets,
  runTarget: runMakeTarget,
  list: listCodeServices,
  control: controlCodeService,
  logs: fetchCodeServiceLogs,
}

export const NO_MAKEFILE_HINT = "Run the 'Set up the environment' step and the agent will create one, or add a Makefile to the repository."

export const NO_MAKE_TEXT = 'make is not installed in this environment; targets cannot be run.'

export interface ServicesPaneProps {
  sessionId: string
  visible: boolean
  /** Data source (defaults to the Code Cloud API). */
  source?: ServicesDataSource
  /** Text under "No Makefile". */
  noMakefileHint?: string
  /** Note shown when make is missing. */
  noMakeText?: string
  /** The bound project; enables pin toggles. */
  projectId?: string
  /** Called after the pinned targets changed. */
  onPinsChanged?: (pinned: string[]) => void
}

const POLL_MS = 3000

function errText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

function formatSecs(secs: number): string {
  if (secs < 60) return `${secs}s`
  if (secs < 3600) return `${Math.floor(secs / 60)}m`
  return `${Math.floor(secs / 3600)}h ${Math.floor((secs % 3600) / 60)}m`
}

function uptime(startedAt?: string): string {
  const started = Number(startedAt)
  if (!started) return ''
  return formatSecs(Math.max(0, Math.floor(Date.now() / 1000 - started)))
}

/** Duration of a finished run, or '' when unknown. */
function runDuration(s: CodeService): string {
  const start = Number(s.startedAt)
  const end = Number(s.finishedAt)
  if (!start || !end || end < start) return ''
  return formatSecs(end - start)
}

function StatusDot({ service }: { service: CodeService }) {
  const color = service.status === 'running' ? 'bg-[color:var(--success)]' : service.status === 'exited' ? (service.exitCode === 0 ? 'bg-[color:var(--success)]' : 'bg-destructive') : 'bg-muted-foreground/60'
  return <span className={cn('inline-block size-2 shrink-0 rounded-full', color)} aria-hidden />
}

function statusText(s: CodeService): string {
  if (s.status === 'exited') return s.exitCode !== undefined ? `exited ${s.exitCode}` : 'exited'
  return s.status
}

/** Live tail of one service's log while open and visible. */
function ServiceLog({ source, sessionId, name, visible }: { source: ServicesDataSource; sessionId: string; name: string; visible: boolean }) {
  const [log, setLog] = useState('')
  useEffect(() => {
    if (!visible) return
    let cancelled = false
    const load = async () => {
      try {
        const text = await source.logs(sessionId, name, 200)
        if (!cancelled) setLog(text)
      } catch (e) {
        if (!cancelled) setLog(errText(e))
      }
    }
    void load()
    const timer = window.setInterval(() => { void load() }, POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [visible, sessionId, name, source])
  return (
    <pre className="mt-2 max-h-64 overflow-auto rounded-md bg-muted p-2 font-mono text-[11px] whitespace-pre-wrap text-foreground" data-testid={`service-log-${name}`}>
      {log || 'No output yet.'}
    </pre>
  )
}

function ServiceRow({ source, sessionId, service, visible, onChanged }: { source: ServicesDataSource; sessionId: string; service: CodeService; visible: boolean; onChanged: () => void }) {
  const [pending, setPending] = useState<CodeServiceAction | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [logsOpen, setLogsOpen] = useState(false)

  const act = async (action: CodeServiceAction) => {
    setPending(action)
    setError(null)
    try {
      await source.control(sessionId, service.name, action)
      onChanged()
    } catch (e) {
      setError(errText(e))
    } finally {
      setPending(null)
    }
  }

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
      {logsOpen && <ServiceLog source={source} sessionId={sessionId} name={service.name} visible={visible} />}
    </li>
  )
}

/** Status of a target's last run: task (✓/✗ with duration) or service (running with port). */
function TargetStatus({ service }: { service?: CodeService }) {
  if (!service) return null
  if (service.status === 'running') {
    return (
      <span className="inline-flex items-center gap-1.5 text-[11px] text-muted-foreground" data-testid="target-status">
        <StatusDot service={service} />
        running{service.startedAt ? ` · up ${uptime(service.startedAt)}` : ''}
        {service.port ? <span className="font-mono">:{service.port}</span> : null}
      </span>
    )
  }
  if (service.status === 'exited') {
    const d = runDuration(service)
    if (service.exitCode === 0) {
      return <span className="text-[11px] text-[color:var(--success)]" data-testid="target-status">✓ done{d ? ` in ${d}` : ''}</span>
    }
    return <span className="text-[11px] text-destructive" data-testid="target-status">✗ exit {service.exitCode ?? '?'}{d ? ` · ${d}` : ''}</span>
  }
  return <span className="text-[11px] text-muted-foreground" data-testid="target-status">stopped</span>
}

type TargetAction = 'run' | 'stop' | 'restart'

function TargetRow({ source, sessionId, target, visible, canPin, canRun, onTogglePin, onChanged }: {
  source: ServicesDataSource
  sessionId: string
  target: CodeMakeTarget
  visible: boolean
  canPin: boolean
  canRun: boolean
  onTogglePin: (name: string) => void
  onChanged: () => void
}) {
  const [pending, setPending] = useState<TargetAction | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [logsOpen, setLogsOpen] = useState(false)
  const svc = target.service
  const running = svc?.status === 'running'

  const act = async (action: TargetAction) => {
    setPending(action)
    setError(null)
    try {
      if (action === 'run') await source.runTarget(sessionId, target.name)
      else if (svc) await source.control(sessionId, svc.name, action)
      onChanged()
    } catch (e) {
      setError(errText(e))
    } finally {
      setPending(null)
    }
  }

  return (
    <li className="rounded-lg border border-border bg-card px-3 py-2" data-testid={`target-${target.name}`}>
      <div className="flex items-center gap-2">
        {canPin && (
          <button
            type="button"
            aria-label={target.pinned ? `Unpin ${target.name}` : `Pin ${target.name}`}
            aria-pressed={target.pinned}
            title={target.pinned ? 'Unpin from the session header' : 'Pin to the session header'}
            onClick={() => onTogglePin(target.name)}
            className="text-muted-foreground transition hover:text-foreground"
          >
            <Star className={cn('size-3.5', target.pinned && 'fill-current text-[color:var(--warning,currentColor)]')} aria-hidden />
          </button>
        )}
        <span className="font-mono text-xs font-medium text-foreground">{target.name}</span>
        <TargetStatus service={svc} />
        <div className="ml-auto flex items-center gap-1">
          {running ? (
            <>
              <Button size="sm" variant="ghost" aria-label={`Restart ${target.name}`} disabled={pending !== null} onClick={() => void act('restart')}>
                <RotateCw className={cn('size-3.5', pending === 'restart' && 'animate-spin')} aria-hidden /> Restart
              </Button>
              <Button size="sm" variant="ghost" aria-label={`Stop ${target.name}`} disabled={pending !== null} onClick={() => void act('stop')}>
                <Square className="size-3.5" aria-hidden /> Stop
              </Button>
            </>
          ) : (
            <Button size="sm" variant="ghost" aria-label={`Run ${target.name}`} disabled={pending !== null || !canRun} onClick={() => void act('run')}>
              {pending === 'run' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Play className="size-3.5" aria-hidden />} Run
            </Button>
          )}
          {svc && (
            <Button size="sm" variant={logsOpen ? 'secondary' : 'ghost'} aria-label={`Logs of ${target.name}`} aria-pressed={logsOpen} onClick={() => setLogsOpen(o => !o)}>
              <FileText className="size-3.5" aria-hidden /> Logs
            </Button>
          )}
        </div>
      </div>
      {target.description && <p className="mt-0.5 text-[11px] text-muted-foreground">{target.description}</p>}
      {error && <p className="mt-1 text-xs text-destructive" role="alert">{error}</p>}
      {logsOpen && svc && <ServiceLog source={source} sessionId={sessionId} name={svc.name} visible={visible} />}
    </li>
  )
}

/** Makefile targets (run as tasks/services) plus other managed processes. */
export default function ServicesPane({ sessionId, visible, projectId, onPinsChanged, source = codeServicesSource, noMakefileHint = NO_MAKEFILE_HINT, noMakeText = NO_MAKE_TEXT }: ServicesPaneProps) {
  const [make, setMake] = useState<CodeMakeTargets | null>(null)
  const [others, setOthers] = useState<CodeService[]>([])
  const [error, setError] = useState<string | null>(null)
  const [pinError, setPinError] = useState<string | null>(null)
  // Optimistic pin state while a save is in flight.
  const [pinOverride, setPinOverride] = useState<string[] | null>(null)

  const load = useCallback(async () => {
    try {
      const [targets, services] = await Promise.all([source.makeTargets(sessionId), source.list(sessionId)])
      setMake(targets)
      setOthers(services.filter(s => !s.target))
      setError(null)
    } catch (e) {
      setError(errText(e))
    }
  }, [sessionId, source])

  useEffect(() => {
    if (!visible) return
    void load()
    const timer = window.setInterval(() => { void load() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [visible, load])

  const pinned = pinOverride ?? (make?.targets.filter(t => t.pinned).map(t => t.name) ?? [])

  const togglePin = async (name: string) => {
    if (!projectId) return
    const before = pinned
    const next = before.includes(name) ? before.filter(n => n !== name) : [...before, name]
    setPinOverride(next)
    setPinError(null)
    try {
      await setPinnedTargets(projectId, next)
      setMake(m => (m ? { ...m, targets: m.targets.map(t => ({ ...t, pinned: next.includes(t.name) })) } : m))
      onPinsChanged?.(next)
    } catch (e) {
      setPinError(`Could not save pinned targets: ${errText(e)}`)
    } finally {
      setPinOverride(null)
    }
  }

  if (error && make === null) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center" role="alert">
        <p className="text-sm text-destructive">Could not load Makefile targets: {error}</p>
        <Button size="sm" variant="outline" onClick={() => void load()}>Retry</Button>
      </div>
    )
  }
  if (make === null) {
    return (
      <div className="space-y-2 p-3" aria-busy="true" data-testid="services-loading">
        <div className="h-10 animate-pulse rounded-lg bg-muted" />
        <div className="h-10 animate-pulse rounded-lg bg-muted" />
      </div>
    )
  }

  const otherList = others.length > 0 && (
    <section className="mt-4" aria-label="Other services">
      <h3 className="mb-2 text-[11px] font-medium tracking-wide text-muted-foreground uppercase">Other services</h3>
      <ul className="space-y-2">
        {others.map(s => <ServiceRow key={s.name} source={source} sessionId={sessionId} service={s} visible={visible} onChanged={() => void load()} />)}
      </ul>
    </section>
  )

  if (!make.hasMakefile) {
    return (
      <div className="h-full overflow-auto p-3">
        <div className="flex flex-col items-center justify-center gap-3 px-6 py-10 text-center" data-testid="no-makefile">
          <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground"><FileCode2 className="size-5" aria-hidden /></span>
          <p className="text-sm font-medium text-foreground">No Makefile</p>
          <p className="max-w-xs text-xs text-muted-foreground">{noMakefileHint}</p>
        </div>
        {otherList}
      </div>
    )
  }

  const shown = make.targets.map(t => ({ ...t, pinned: pinned.includes(t.name) }))
  const canRun = make.makeAvailable !== false
  return (
    <div className="h-full overflow-auto p-3">
      {error && <p className="mb-2 text-xs text-destructive" role="alert">{error}</p>}
      {pinError && <p className="mb-2 text-xs text-destructive" role="alert">{pinError}</p>}
      <section aria-label="Makefile targets">
        <h3 className="mb-2 text-[11px] font-medium tracking-wide text-muted-foreground uppercase">Makefile targets{make.file ? <span className="ml-1 font-mono normal-case">· {make.file}</span> : null}</h3>
        {!canRun && <p className="mb-2 text-xs text-muted-foreground">{noMakeText}</p>}
        {shown.length === 0 ? (
          <p className="text-xs text-muted-foreground">The Makefile has no targets.</p>
        ) : (
          <ul className="space-y-2">
            {shown.map(t => (
              <TargetRow key={t.name} source={source} sessionId={sessionId} target={t} visible={visible} canPin={!!projectId} canRun={canRun} onTogglePin={n => void togglePin(n)} onChanged={() => void load()} />
            ))}
          </ul>
        )}
      </section>
      {otherList}
    </div>
  )
}
