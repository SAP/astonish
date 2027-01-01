import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, Cloud, FolderGit2, GitBranchPlus, Loader2, Monitor } from 'lucide-react'

import type { CodeProject } from '@/api/code'
import type { AttachmentPayload } from '@/api/studioChat'
import { Button } from '@/components/ui/button'
import CodeComposer from '@/code/CodeComposer'
import { loadCodeMode, saveCodeMode, type CodeModeId } from '@/code/codeModes'
import { loadAutoApproveDefault } from './desktopPrefs'
import { fetchConfigSummary, WorkspaceCopy, type ConfigSummary, type Repository, type WorkspaceCopyId } from './localEngine'
import LocalModelChip from './LocalModelChip'
import { LOCAL_AUTO_APPROVE_HINT } from './LocalSessionView'
import { listProviderModels, listProviders } from './localSettings'

export const MISSING_FOLDER_TEXT = 'This folder no longer exists.'

export interface LocalStartRequest {
  text: string
  mode: CodeModeId
  autoApprove: boolean
  /** Images pasted into the start page composer. */
  attachments?: AttachmentPayload[]
  /** Start in a new managed workspace instead of the current branch. */
  workspace?: { copy: WorkspaceCopyId }
  /**
   * The model picked on the start page for the new session (its mode only).
   * Absent: the session starts on the configured default.
   */
  model?: { provider: string; model: string }
}

/** Where a new session works. */
export const SessionWhere = {
  CurrentBranch: 'current',
  Workspace: 'workspace',
} as const
type SessionWhereId = typeof SessionWhere[keyof typeof SessionWhere]

export interface LocalHomeProps {
  repository: Repository
  /** Creates a session and hands it the first turn. */
  onStart: (request: LocalStartRequest) => void
  /** True while the session is being created. */
  starting?: boolean
  error?: string | null
  /** Changes when the composer should take focus again (the sidebar +). */
  focusSignal?: number
  /** Opens Settings at Models & providers. */
  onManageProviders?: () => void
  /**
   * Called after a model was picked for the session about to start (the
   * configured default is not changed here).
   */
  onModelChanged?: () => void
  /** The Code Cloud project matching this repository's origin (shows Open in Cloud). */
  cloudProject?: CodeProject | null
  /** Starts a Cloud session on the project and opens it in the Cloud area. */
  onOpenInCloud?: (project: CodeProject) => Promise<void>
}

/** A repository's start page, like the Code Cloud home: describe the change to start a session. */
export default function LocalHome({
  repository, onStart, starting, error, focusSignal = 0, onManageProviders, onModelChanged, cloudProject, onOpenInCloud,
}: LocalHomeProps) {
  const composerRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (focusSignal > 0) composerRef.current?.querySelector('textarea')?.focus()
  }, [focusSignal])
  const [text, setText] = useState('')
  const [mode, setModeState] = useState<CodeModeId>(() => loadCodeMode())
  const [autoApprove, setAutoApprove] = useState(loadAutoApproveDefault)
  const [summary, setSummary] = useState<ConfigSummary | null>(null)
  // A model picked before the session exists applies to that session only.
  const [pick, setPick] = useState<{ provider: string; model: string } | null>(null)
  useEffect(() => { fetchConfigSummary().then(setSummary).catch(() => { /* the chip shows Choose a model */ }) }, [])
  const [providerNames, setProviderNames] = useState<string[]>([])
  const loadProviderNames = useCallback(() => {
    listProviders().then(list => setProviderNames(list.map(p => p.name))).catch(() => setProviderNames([]))
  }, [])
  const [where, setWhere] = useState<SessionWhereId>(SessionWhere.CurrentBranch)
  const [copy, setCopy] = useState<WorkspaceCopyId>(WorkspaceCopy.Committed)
  const setMode = (m: CodeModeId) => { setModeState(m); saveCodeMode(m) }
  const inWorkspace = repository.isGit && where === SessionWhere.Workspace

  const [opening, setOpening] = useState(false)
  const [openError, setOpenError] = useState<string | null>(null)
  const openInCloud = async () => {
    if (!cloudProject || !onOpenInCloud || opening) return
    setOpening(true)
    setOpenError(null)
    try {
      await onOpenInCloud(cloudProject)
    } catch (err) {
      setOpenError(err instanceof Error ? err.message : String(err))
    } finally {
      setOpening(false)
    }
  }

  const [images, setImages] = useState<AttachmentPayload[]>([])
  const start = () => {
    const value = text.trim()
    if ((!value && images.length === 0) || starting) return
    const base: LocalStartRequest = { text: value, mode, autoApprove, ...(images.length ? { attachments: images } : {}), ...(pick ? { model: pick } : {}) }
    onStart(inWorkspace ? { ...base, workspace: { copy } } : base)
    setText('')
    setImages([])
  }
  const option = 'inline-flex cursor-pointer items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-medium transition has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring/50'
  const optionOn = 'border-primary/40 bg-primary/10 text-foreground'
  const optionOff = 'border-[color:var(--border-soft)] bg-background/60 text-muted-foreground hover:text-foreground'

  return (
    <div className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto flex min-h-full w-full max-w-3xl flex-col items-center justify-center gap-8 px-6 py-12">
        <div className="flex flex-col items-center gap-4 text-center">
          <div className="flex size-14 items-center justify-center rounded-2xl bg-secondary text-foreground ring-1 ring-[color:var(--border)]">
            <FolderGit2 className="size-7" aria-hidden />
          </div>
          <div className="space-y-2">
            <h1 className="text-3xl font-semibold tracking-tight text-foreground">{repository.name}</h1>
            <p className="mx-auto max-w-md break-all font-mono text-xs text-muted-foreground">{repository.path}</p>
          </div>
          {cloudProject && onOpenInCloud && (
            <Button size="sm" variant="outline" disabled={opening} onClick={() => { void openInCloud() }}
              title={`Start a Code Cloud session on ${cloudProject.name}`}>
              {opening ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Cloud className="size-3.5" aria-hidden />}
              {`Open in Cloud · ${cloudProject.name}`}
            </Button>
          )}
          {openError && !opening && (
            <p role="alert" className="flex items-start gap-2 text-xs text-destructive">
              <AlertCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden /> <span className="break-words">{openError}</span>
            </p>
          )}
        </div>
        {repository.missing ? (
          <p className="text-sm text-destructive">{MISSING_FOLDER_TEXT}</p>
        ) : (
          <>
            <div className="w-full">
              <div className="mb-2 flex flex-wrap items-center gap-2 px-1" aria-label="Session context">
                <span className="inline-flex items-center gap-1.5 rounded-full border border-[color:var(--border-soft)] bg-background/60 px-2.5 py-1 text-[11px] font-medium text-foreground">
                  <Monitor className="size-3 text-muted-foreground" aria-hidden /> This Mac
                </span>
                {!repository.isGit && (
                  <span className="inline-flex items-center gap-1.5 rounded-full border border-[color:var(--border-soft)] bg-background/60 px-2.5 py-1 text-[11px] font-medium text-foreground">
                    <FolderGit2 className="size-3 text-muted-foreground" aria-hidden /> not a git repository
                  </span>
                )}
                {repository.isGit && (
                  <div role="radiogroup" aria-label="Where" className="flex flex-wrap items-center gap-2">
                    <label className={`${option} ${where === SessionWhere.CurrentBranch ? optionOn : optionOff}`}>
                      <input type="radio" name="where" className="sr-only" checked={where === SessionWhere.CurrentBranch}
                        onChange={() => setWhere(SessionWhere.CurrentBranch)} />
                      <FolderGit2 className="size-3" aria-hidden /> Current branch ({repository.branch || 'detached HEAD'})
                    </label>
                    <label className={`${option} ${where === SessionWhere.Workspace ? optionOn : optionOff}`}>
                      <input type="radio" name="where" className="sr-only" checked={where === SessionWhere.Workspace}
                        onChange={() => setWhere(SessionWhere.Workspace)} />
                      <GitBranchPlus className="size-3" aria-hidden /> New workspace
                    </label>
                    {inWorkspace && (
                      <label className="inline-flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        Start from
                        <select aria-label="Start from" value={copy} onChange={e => setCopy(e.target.value as WorkspaceCopyId)}
                          className="rounded-md border border-[color:var(--border-soft)] bg-background px-1.5 py-0.5 text-[11px] text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50">
                          <option value={WorkspaceCopy.Committed}>Last commit</option>
                          <option value={WorkspaceCopy.CurrentWork}>Current changes</option>
                        </select>
                      </label>
                    )}
                  </div>
                )}
              </div>
              {inWorkspace && (
                <p className="mb-2 px-1 text-[11px] text-muted-foreground">
                  The session works in its own checkout on a new astonish/ws-… branch; your checkout is not touched until you reintegrate.
                </p>
              )}
              <div ref={composerRef}>
              <CodeComposer
                variant="docked"
                value={text}
                onChange={setText}
                onSubmit={start}
                mode={mode}
                onModeChange={setMode}
                autoApprove={autoApprove}
                onAutoApproveChange={setAutoApprove}
                allowFactory={false}
                autoApproveHint={LOCAL_AUTO_APPROVE_HINT}
                busy={starting}
                images={images}
                onImagesChange={setImages}
                autoFocus
                placeholder={`Describe what you want to change in ${repository.name}…`}
                toolbarSlot={(
                  <LocalModelChip
                    provider={pick?.provider ?? summary?.defaultProvider ?? ''}
                    model={pick?.model ?? summary?.defaultModel ?? ''}
                    configured={!!pick || !!summary?.configured}
                    providers={providerNames}
                    onOpen={loadProviderNames}
                    loadModels={listProviderModels}
                    onSelect={async (p, m) => {
                      setPick({ provider: p, model: m })
                      onModelChanged?.()
                    }}
                    onManageProviders={onManageProviders}
                  />
                )}
              />
              </div>
            </div>
            {starting && (
              <div role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
                <Loader2 className="size-4 animate-spin text-primary" aria-hidden /> {inWorkspace ? 'Creating workspace…' : 'Starting session…'}
              </div>
            )}
            {error && !starting && (
              <div role="alert" className="flex w-full items-start gap-3 rounded-xl border border-destructive/30 bg-destructive/10 px-4 py-3 text-sm">
                <AlertCircle className="mt-0.5 size-4 shrink-0 text-destructive" aria-hidden />
                <div className="min-w-0 flex-1">
                  <p className="font-medium text-foreground">Couldn't start a session</p>
                  <p className="mt-0.5 break-words text-muted-foreground">{error}</p>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    </div>
  )
}
