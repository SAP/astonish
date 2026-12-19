import { useEffect, useState } from 'react'
import { Loader2 } from 'lucide-react'

import type { CodeProject, CodeProjectResourcesResult } from '@/api/code'
import { updateProjectResources } from '@/api/code'
import { Button } from '@/components/ui/button'

export interface ProjectResourcesProps {
  project: CodeProject
  /** Called with the updated project after a successful save. */
  onSaved?: (project: CodeProject) => void
  /** Injectable for tests. */
  save?: (id: string, r: { memoryMiB: number; cpus: number }) => Promise<CodeProjectResourcesResult>
}

const SELECT_CLASS = 'h-9 w-full rounded-md border border-input bg-transparent px-3 text-sm text-foreground shadow-xs outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:opacity-50'

const MEMORY_OPTIONS_MIB = [2048, 4096, 8192, 16384]

function gib(mib: number): string {
  const v = mib / 1024
  return `${Number.isInteger(v) ? v : v.toFixed(1)} GiB`
}

function savedMessage(r: CodeProjectResourcesResult): string {
  if (!r.liveResize) return 'Saved. Applies to new sessions.'
  const n = r.applied
  let msg = `Saved. Applied to ${n} running session${n === 1 ? '' : 's'}.`
  if (r.failed > 0) msg += ` ${r.failed} could not be resized and will pick it up on restart.`
  return msg
}

/** Project page card for session memory / CPU sizing. */
export default function ProjectResources({ project, onSaved, save = updateProjectResources }: ProjectResourcesProps) {
  const res = project.resources
  const [memory, setMemory] = useState(res?.memoryMiB ?? 0)
  const [cpus, setCpus] = useState(res?.cpus ?? 0)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)

  useEffect(() => {
    setMemory(res?.memoryMiB ?? 0)
    setCpus(res?.cpus ?? 0)
  }, [res?.memoryMiB, res?.cpus])

  if (!res) return null

  const maxMem = res.maxMemoryMiB
  const maxCpus = res.maxCpus > 0 ? res.maxCpus : Math.max(8, res.defaultCpus, res.cpus)
  const memOptions = Array.from(new Set([...MEMORY_OPTIONS_MIB, ...(res.memoryMiB > 0 ? [res.memoryMiB] : [])])).sort((a, b) => a - b)
  const changed = memory !== res.memoryMiB || cpus !== res.cpus
  const defaultLabel = `${res.defaultMemoryMiB > 0 ? gib(res.defaultMemoryMiB) : 'no limit'} · ${res.defaultCpus > 0 ? `${res.defaultCpus} CPU${res.defaultCpus === 1 ? '' : 's'}` : 'no CPU limit'}`

  const onSave = async () => {
    setSaving(true)
    setError(null)
    setMessage(null)
    try {
      const r = await save(project.id, { memoryMiB: memory, cpus })
      setMessage(savedMessage(r))
      onSaved?.(r.project)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <section className="space-y-3 rounded-xl border border-border px-4 py-3" aria-labelledby="project-resources-heading" data-testid="project-resources">
      <div className="flex items-center justify-between gap-2">
        <h2 id="project-resources-heading" className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Resources</h2>
        <Button size="sm" variant="outline" onClick={() => { void onSave() }} disabled={!changed || saving}>
          {saving && <Loader2 className="animate-spin" aria-hidden />}
          Save
        </Button>
      </div>
      <p className="text-xs text-muted-foreground">
        Memory and CPUs for this project's sessions and environment builds. Default: {defaultLabel}.
      </p>
      <div className="grid gap-3 sm:grid-cols-2">
        <label className="space-y-1 text-xs text-muted-foreground">
          <span>Memory</span>
          <select aria-label="Memory" value={memory} onChange={e => setMemory(Number(e.target.value))} className={SELECT_CLASS} disabled={saving}>
            <option value={0}>Default ({res.defaultMemoryMiB > 0 ? gib(res.defaultMemoryMiB) : 'no limit'})</option>
            {memOptions.map(m => {
              const over = maxMem > 0 && m > maxMem
              return (
                <option key={m} value={m} disabled={over}>
                  {gib(m)}{over ? ' — exceeds host' : ''}
                </option>
              )
            })}
          </select>
        </label>
        <label className="space-y-1 text-xs text-muted-foreground">
          <span>CPUs</span>
          <select aria-label="CPUs" value={cpus} onChange={e => setCpus(Number(e.target.value))} className={SELECT_CLASS} disabled={saving}>
            <option value={0}>Default ({res.defaultCpus > 0 ? res.defaultCpus : 'no limit'})</option>
            {Array.from({ length: maxCpus }, (_, i) => i + 1).map(n => (
              <option key={n} value={n}>{n}</option>
            ))}
          </select>
        </label>
      </div>
      {!res.liveResize && <p className="text-xs text-muted-foreground">This sandbox backend applies changes to new sessions only.</p>}
      {message && <p role="status" className="text-xs text-[color:var(--success)]">{message}</p>}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
    </section>
  )
}
