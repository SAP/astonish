import { useState } from 'react'
import { AlertCircle, Cloud, Download, Loader2, RotateCcw, Sparkles } from 'lucide-react'

import type { CodeProcessTrack, CodeProject } from '@/api/code'
import { Button } from '@/components/ui/button'
import CodeComposer from './CodeComposer'
import CodeModelChip from './CodeModelChip'
import { CODE_SUGGESTIONS, CodeMode, loadCodeMode, saveCodeMode, type CodeModeId } from './codeModes'

export interface StartRequest {
  text: string
  mode: CodeModeId
  autoApprove: boolean
  /** Boot from this project's current env instead of starting from scratch. */
  projectId?: string
  /** Factory: the track to run (absent = Auto, classified on the server). */
  track?: CodeProcessTrack
  /** Factory: the process to run (absent = the project's default). */
  packId?: string
  /** Model picked on the home for the new session / Factory run (absent = default). */
  provider?: string
  model?: string
}

export interface CodeHomeProps {
  onStart: (request: StartRequest) => void
  /** True while the session is being created. */
  starting?: boolean
  /** Creation error shown inline with Retry. */
  error?: string | null
  onRetry?: () => void
  onDismissError?: () => void
  /** Projects for the target picker (only those with a published env are offered). */
  projects?: CodeProject[]
  /** Opens the Import repository page; the link is hidden when absent. */
  onImport?: () => void
}

export default function CodeHome({ onStart, starting, error, onRetry, onDismissError, projects = [], onImport }: CodeHomeProps) {
  const [text, setText] = useState('')
  const [projectId, setProjectId] = useState('')
  // Ignore a selection whose project disappeared or lost its env.
  const target = projects.some(p => p.id === projectId && p.currentEnv > 0) ? projectId : ''
  const [mode, setModeState] = useState<CodeModeId>(() => loadCodeMode({ allowFactory: true }))
  const [track, setTrack] = useState<CodeProcessTrack | ''>('')
  const [pack, setPackState] = useState('')
  // The process choice belongs to a target: reset it when the target changes.
  const [packTarget, setPackTarget] = useState(target)
  if (packTarget !== target) {
    setPackTarget(target)
    setPackState('')
    setTrack('')
  }
  const setPack = (next: string) => {
    setPackState(next)
    setTrack('')
  }
  const [autoApprove, setAutoApprove] = useState(true)
  const [preModel, setPreModel] = useState<{ provider: string; model: string } | null>(null)

  const setMode = (next: CodeModeId) => {
    setModeState(next)
    saveCodeMode(next)
  }

  const start = (raw: string) => {
    const value = raw.trim()
    if (!value || starting) return
    const req: StartRequest = { text: value, mode, autoApprove }
    if (target) req.projectId = target
    if (mode === CodeMode.Factory && track) req.track = track
    if (mode === CodeMode.Factory && pack) req.packId = pack
    if (preModel?.provider && preModel.model) {
      req.provider = preModel.provider
      req.model = preModel.model
    }
    onStart(req)
    setText('')
  }

  return (
    <div className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto flex min-h-full w-full max-w-3xl flex-col items-center justify-center gap-8 px-6 py-12 animate-in fade-in-0 slide-in-from-bottom-2 duration-500">
        <div className="flex flex-col items-center gap-4 text-center">
          <div className="relative">
            <div className="relative flex size-14 items-center justify-center rounded-2xl bg-secondary text-foreground ring-1 ring-[color:var(--border)]">
              <Cloud className="size-7" aria-hidden />
            </div>
          </div>
          <div className="space-y-2">
            <h1 className="text-3xl font-semibold tracking-tight text-foreground">What should we build?</h1>
            <p className="mx-auto max-w-md text-sm text-muted-foreground">
              A fresh, isolated container builds it from scratch and runs it right here. Nothing touches your machine.
            </p>
          </div>
        </div>

        <div className="w-full">
          <CodeComposer
            variant="hero"
            value={text}
            onChange={setText}
            onSubmit={() => start(text)}
            mode={mode}
            onModeChange={setMode}
            autoApprove={autoApprove}
            onAutoApproveChange={setAutoApprove}
            busy={starting}
            autoFocus
            projects={projects}
            projectId={target}
            onProjectChange={setProjectId}
            allowFactory
            track={track}
            onTrackChange={setTrack}
            pack={pack}
            onPackChange={setPack}
            toolbarSlot={
              <CodeModelChip
                mode={mode}
                disabled={starting}
                value={preModel}
                onChange={(provider, model) => setPreModel(provider && model ? { provider, model } : null)}
              />
            }
          />
        </div>

        {starting && (
          <div role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
            <Loader2 className="size-4 animate-spin text-primary" aria-hidden />
            Starting your container…
          </div>
        )}

        {error && !starting && (
          <div role="alert" className="flex w-full items-start gap-3 rounded-xl border border-destructive/30 bg-destructive/10 px-4 py-3 text-sm">
            <AlertCircle className="mt-0.5 size-4 shrink-0 text-destructive" aria-hidden />
            <div className="min-w-0 flex-1">
              <p className="font-medium text-foreground">Couldn't start a session</p>
              <p className="mt-0.5 break-words text-muted-foreground">{error}</p>
            </div>
            <div className="flex shrink-0 items-center gap-1">
              {onDismissError && <Button variant="ghost" size="sm" onClick={onDismissError}>Dismiss</Button>}
              {onRetry && (
                <Button variant="outline" size="sm" onClick={onRetry}>
                  <RotateCcw aria-hidden />
                  Retry
                </Button>
              )}
            </div>
          </div>
        )}

        <div className="grid w-full gap-2 sm:grid-cols-3" aria-label="Suggestions">
          {CODE_SUGGESTIONS.map(s => (
            <button
              key={s}
              type="button"
              disabled={starting}
              onClick={() => start(s)}
              className="group flex items-start gap-2 rounded-xl border border-border bg-card/60 px-3.5 py-3 text-left text-[13px] text-foreground transition hover:border-primary/50 hover:bg-[color:var(--item-hover)] disabled:pointer-events-none disabled:opacity-50"
            >
              <Sparkles className="mt-0.5 size-3.5 shrink-0 text-primary opacity-70 transition group-hover:opacity-100" aria-hidden />
              <span className="leading-snug">{s}</span>
            </button>
          ))}
        </div>

        {onImport && (
          <button
            type="button"
            onClick={onImport}
            className="inline-flex items-center gap-1.5 text-sm text-muted-foreground hover:text-foreground hover:underline"
          >
            <Download className="size-3.5" aria-hidden />
            Have an existing repo? Import it as a project
          </button>
        )}
      </div>
    </div>
  )
}
