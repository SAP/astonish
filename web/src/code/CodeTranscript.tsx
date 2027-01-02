import { createContext, memo, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import ReactMarkdown, { defaultUrlTransform, type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { AlertCircle, ArrowDown, Check, Cloud, Info, ListChecks, Loader2, PanelRight, RotateCcw, ShieldCheck, ShieldQuestion, ShieldX } from 'lucide-react'

import { Button } from '@/components/ui/button'
import PlanPanel from '@/components/chat/PlanPanel'
import ToolActivityBlock from '@/components/chat/ToolActivityBlock'
import QuestionCard from '@/components/chat/questions/QuestionCard'
import { isChatQuestionAnswered } from '@/components/chat/chatQuestions'
import { buildChronologicalActivityRenderIndex } from '@/components/chat/toolActivity'
import { CommandBlock } from '@/components/chat/ToolStepDetail'
import { clip, toolFields, toolTitle, toolView } from '@/components/chat/toolPresentation'
import type { AgentMessage, ApprovalMessage, ChatMsg, ChatQuestionMessage, PlanMessage, UserMessage } from '@/components/chat/chatTypes'
import { cn } from '@/lib/utils'
import FileChangeCard from './FileChangeCard'
import { fileChangeFromStep, type FileChange } from './fileChange'
import { fileLinkComponents, type FileLinkOptions } from './fileLinks'
import { planAwaitingApproval, planProgress } from './planProgress'
import { keepWorkspaceLinks } from './fileKinds'

/** How agent messages handle workspace file links (null = plain links). */
const WorkspaceFilesContext = createContext<FileLinkOptions | null>(null)

export interface CodeTranscriptProps {
  messages: ChatMsg[]
  isStreaming: boolean
  loading: boolean
  starting?: boolean
  container?: string
  /**
   * Replaces the "working in <container>" status line, e.g. the desktop
   * app's "working in this folder on your Mac". Code Cloud leaves it unset.
   */
  workingText?: string
  /** What the container is built from, e.g. "Env v1" or "@base". */
  source?: string
  /** Absent in read-only views (role sessions): plans show without Approve. */
  onApprovePlan?: () => void
  /** Opens the plan in the side panel. When set, plans render as a compact card here. */
  onShowPlan?: () => void
  /** Absent in read-only views: approval prompts show without buttons. */
  onApproval?: (option: string) => void
  /** Answers an ask_user question; the answer is sent as the next user turn. */
  onAnswerQuestion?: (questionId: string, answer: string) => void
  onRetry?: () => void
  /** Shown when the transcript is empty (defaults to the Code Cloud text). */
  emptyText?: string
  /** Replaces the empty text with a whole view (e.g. Studio chat's home). */
  emptyContent?: ReactNode
  /**
   * Downloads a workspace file. When set, links in agent messages that point
   * at workspace files (workspace:outputs/a.pdf, /root/workspace/a.zip,
   * outputs/a.csv) render as download cards (binary files only, when
   * onOpenFile is also set).
   */
  onDownloadFile?: (path: string) => Promise<void>
  /** Absolute workspace path inside the container (default /root/workspace). */
  workspace?: string
  /** Opens a workspace text file the agent mentions (links and inline paths). */
  onOpenFile?: (path: string) => void
  /** Opens the full Delivery Dossier (the Process tab) from the chat summary's link. */
  onOpenDossier?: () => void
}

function startingSteps(source: string): string[] {
  return [`Provisioning ${source} container`, 'Preparing workspace', 'Indexing for code intelligence']
}

function StartingCard({ source }: { source: string }) {
  return (
    <div className="mx-auto mt-10 w-full max-w-md rounded-2xl border border-border bg-card p-5 shadow-sm" role="status">
      <div className="mb-4 flex items-center gap-3">
        <span className="flex size-9 items-center justify-center rounded-xl bg-primary/15 text-primary"><Cloud className="size-4" aria-hidden /></span>
        <div>
          <p className="text-sm font-medium text-foreground">Starting your container…</p>
          <p className="text-xs text-muted-foreground">A fresh isolated environment for this session</p>
        </div>
      </div>
      <ol className="space-y-2.5">
        {startingSteps(source).map((step, i) => (
          <li key={step} className="flex items-center gap-2.5 text-xs text-muted-foreground">
            <Loader2 className="size-3.5 animate-spin text-primary" style={{ animationDelay: `${i * 150}ms` }} aria-hidden />
            {step}
          </li>
        ))}
      </ol>
    </div>
  )
}

/** Shared Studio markdown typography (headings, lists, paragraphs, code); workspace files open or download. */
function AgentMarkdown({ content }: { content: string }) {
  const files = useContext(WorkspaceFilesContext)
  const components = useMemo<Partial<Components>>(() => fileLinkComponents(files ?? {}), [files])
  return (
    <div className="markdown-body min-w-0 text-sm text-foreground">
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}
        urlTransform={files ? (url => keepWorkspaceLinks(url, defaultUrlTransform)) : undefined}>{content}</ReactMarkdown>
    </div>
  )
}

/** Final agent answer: plain text on the page (no bubble), same as Studio chat. */
function AgentBubble({ content }: { content: string }) {
  return (
    <div className="flex justify-start" data-testid="code-agent-bubble">
      <div className="chat-bubble-agent min-w-0 overflow-x-auto [&_.markdown-body>*:last-child]:mb-0">
        <AgentMarkdown content={content} />
      </div>
    </div>
  )
}

/** Compact in-chat plan card; the full live checklist is in the panel's Plan tab. */
function PlanSummaryCard({ plan, disabled, onApprove, onShow }: { plan: PlanMessage; disabled: boolean; onApprove?: () => void; onShow: () => void }) {
  const p = planProgress(plan)
  return (
    <div className="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3 shadow-sm" data-testid="code-plan-summary">
      <ListChecks className="size-4 shrink-0 text-primary" aria-hidden />
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-semibold text-foreground" title={plan.goal}>{plan.goal}</p>
        <p className="truncate text-xs text-muted-foreground">
          {p.label} · {p.done}/{p.total} phases{p.running ? ` · ${p.running.description || p.running.name}` : ''}
        </p>
      </div>
      {planAwaitingApproval(plan) && onApprove && <Button size="sm" onClick={onApprove} disabled={disabled}>Approve plan</Button>}
      <Button size="sm" variant="outline" onClick={onShow}><PanelRight className="size-3.5" aria-hidden /> View plan</Button>
    </div>
  )
}

/** Longest argument value shown in an approval card before it is cut. */
const APPROVAL_ARG_LIMIT = 4000

/** What a tool approval will run: the command for shell tools, else the arguments. */
function ApprovalArgs({ toolName, args }: { toolName: string; args?: Record<string, unknown> }) {
  if (!args || Object.keys(args).length === 0) return null
  const view = toolView(toolName, args, undefined)
  if (view.kind === 'command' && view.command) {
    return (
      <div className="mb-3 space-y-1">
        {view.cwd && <div className="truncate font-mono text-[11px] text-muted-foreground" title={view.cwd}>in {view.cwd}</div>}
        <CommandBlock command={clip(view.command, APPROVAL_ARG_LIMIT)} />
      </div>
    )
  }
  return (
    <dl aria-label="Arguments" className="mb-3 max-h-60 space-y-1.5 overflow-auto rounded-md border border-[color:var(--border-soft)] bg-background/60 px-3 py-2 text-xs">
      {toolFields(args).map(f => (
        <div key={f.key} className={cn('min-w-0', f.multiline ? 'space-y-0.5' : 'flex gap-2')}>
          <dt className="shrink-0 font-medium text-muted-foreground">{f.key}</dt>
          <dd className="min-w-0 whitespace-pre-wrap break-all font-mono text-foreground">{clip(f.value, APPROVAL_ARG_LIMIT)}</dd>
        </div>
      ))}
    </dl>
  )
}

/** Server-side prose of an authorization prompt (shown by the card instead). */
function isApprovalPromptProse(text: string): boolean {
  const t = text.trim()
  return t.includes('wants to access files outside the project directory:') || t.startsWith('**Requesting approval to execute tool:')
}

/** The choice behind a stored approval answer, or null for ordinary text. */
function storedApprovalAnswer(text: string): string | null {
  if (/^The user authorized `/.test(text)) return 'Allowed'
  if (/^The user did NOT authorize `/.test(text) || /^Denied: the user did not authorize `/.test(text)) return 'Denied'
  return null
}

/** Tooltip of an approval option. */
function approvalOptionHint(opt: string, toolName: string): string | undefined {
  if (/^always/i.test(opt)) return `Allow ${toolName} for the rest of this session without asking again`
  if (/^(yes|approve|allow)/i.test(opt)) return 'Allow this call only'
  if (/^(no|deny)/i.test(opt)) return 'Refuse this call; the agent is told it was denied'
  return undefined
}

/** Messages rendered at first; earlier ones load in pages of this size. */
export const TRANSCRIPT_PAGE = 150

function CodeTranscript({ messages, isStreaming, loading, starting = false, container, workingText, source = '@base', onApprovePlan, onShowPlan, onApproval, onAnswerQuestion, onRetry, emptyText = "Describe what to build — the agent works inside this session's container.", emptyContent, onDownloadFile, workspace, onOpenFile, onOpenDossier }: CodeTranscriptProps) {
  const files = useMemo<FileLinkOptions | null>(() => (onDownloadFile || onOpenFile || onOpenDossier ? { download: onDownloadFile, workspace, onOpenFile, onOpenDossier } : null), [onDownloadFile, workspace, onOpenFile, onOpenDossier])
  const scrollRef = useRef<HTMLDivElement>(null)
  const [pinned, setPinned] = useState(true)
  const { activityByStart, skipIndices, lastActivityStart } = useMemo(() => buildChronologicalActivityRenderIndex(messages), [messages])

  // Long sessions render only their latest messages; earlier ones load a
  // page at a time from the top (button, or scrolling up to the top).
  const [shown, setShown] = useState(TRANSCRIPT_PAGE)
  const start = useMemo(() => {
    let i = Math.max(0, messages.length - shown)
    // Never cut a tool-activity block in half.
    for (const a of activityByStart.values()) {
      if (a.start < i && i <= a.end) i = a.start
    }
    return i
  }, [messages.length, shown, activityByStart])
  const hidden = start
  const anchor = useRef<number | null>(null)
  const showEarlier = useCallback(() => {
    const el = scrollRef.current
    if (el) anchor.current = el.scrollHeight - el.scrollTop
    setShown(n => n + TRANSCRIPT_PAGE)
  }, [])
  useLayoutEffect(() => {
    // Keep the view on the same message after earlier ones are inserted above.
    const el = scrollRef.current
    if (el && anchor.current !== null) {
      el.scrollTop = el.scrollHeight - anchor.current
      anchor.current = null
    }
  }, [start])

  useEffect(() => {
    const el = scrollRef.current
    if (el && pinned) el.scrollTop = el.scrollHeight
  }, [messages, isStreaming, pinned, loading])

  // Content keeps growing after a render (markdown, code blocks, images,
  // expanding tool activity): while pinned, stay on the latest message, so an
  // opened session shows its end without scrolling.
  const contentRef = useRef<HTMLDivElement>(null)
  const pinnedRef = useRef(pinned)
  pinnedRef.current = pinned
  // A transcript inside a hidden view (display: none, e.g. the desktop app's
  // inactive section) has no layout and loses its scroll offset: remember the
  // last offset while visible and put it back when the view shows again.
  const savedTop = useRef(0)
  const wasHidden = useRef(false)
  useEffect(() => {
    const el = scrollRef.current
    const content = contentRef.current
    if (!el || !content || typeof ResizeObserver === 'undefined') return
    const obs = new ResizeObserver(() => {
      if (el.clientHeight === 0) { wasHidden.current = true; return }
      if (wasHidden.current) {
        wasHidden.current = false
        if (!pinnedRef.current) { el.scrollTop = savedTop.current; return }
      }
      if (pinnedRef.current && anchor.current === null) el.scrollTop = el.scrollHeight
    })
    obs.observe(content)
    obs.observe(el)
    return () => obs.disconnect()
  }, [])

  const onScroll = () => {
    const el = scrollRef.current
    if (!el) return
    // Hidden: no layout, offsets read 0; ignore so neither the pin nor paging changes.
    if (el.clientHeight === 0) return
    savedTop.current = el.scrollTop
    setPinned(el.scrollHeight - el.scrollTop - el.clientHeight < 48)
    if (hidden > 0 && el.scrollTop < 120 && anchor.current === null) showEarlier()
  }
  const jumpToLatest = () => {
    const el = scrollRef.current
    if (el) el.scrollTop = el.scrollHeight
    setPinned(true)
  }

  const lastErrorIndex = messages.map(m => m.type).lastIndexOf('error')
  // An approval is answered once a later user message exists (the choice is
  // sent as the next turn); it then shows as a one-line record, not buttons.
  const { approvalAnswers, answerIndices } = useMemo(() => {
    const answers = new Map<number, string>()
    const replies = new Set<number>()
    let pending: number[] = []
    messages.forEach((m, i) => {
      if (m.type === 'approval') pending.push(i)
      else if (m.type === 'user' && pending.length) {
        const text = String((m as UserMessage).content ?? '').trim()
        // A restored session stores the answer as the instruction the agent
        // received ("The user authorized `x`…"); read it back as the choice.
        const stored = storedApprovalAnswer(text)
        for (const a of pending) answers.set(a, stored ?? text)
        // The reply is the chosen option ("Allow"): shown on the decision line, not as a bubble.
        const options = (messages[pending[pending.length - 1]] as ApprovalMessage).options
        if (stored || (Array.isArray(options) && options.map(String).includes(text))) replies.add(i)
        pending = []
      }
    })
    return { approvalAnswers: answers, answerIndices: replies }
  }, [messages])
  // The prompt prose the server sends with an approval ("`read_file` wants
  // to access files outside…", "Requesting approval to execute tool…")
  // repeats what the card shows; hidden so the card is the last thing.
  const approvalProse = useMemo(() => {
    const hide = new Set<number>()
    messages.forEach((m, i) => {
      if (m.type !== 'agent' || !isApprovalPromptProse(String((m as AgentMessage).content ?? ''))) return
      for (let j = i - 1; j >= 0 && j >= i - 3; j--) {
        if (messages[j].type === 'approval') { hide.add(i); return }
      }
    })
    return hide
  }, [messages])

  const renderMessage = (msg: ChatMsg, index: number) => {
    const activity = activityByStart.get(index)
    if (activity) {
      const trailingAgent = messages.slice(activity.end + 1).some(m => m.type === 'agent')
      const streaming = isStreaming && activity.start === lastActivityStart && (activity.steps.some(s => s.status === 'running') || !trailingAgent)
      // Like the TUI and Code Cloud: each file a write_file / edit_file wrote
      // shows as a diff card after the activity line that produced it.
      const changes = activity.steps.map(fileChangeFromStep).filter((c): c is FileChange => c !== null)
      return (
        <div key={`activity-${activity.start}`} className="flex flex-col gap-2">
          <ToolActivityBlock
            blockId={`code-activity-${activity.start}`}
            entries={activity.entries}
            streaming={streaming}
            renderMessage={(m, i) => <AgentMarkdown key={i} content={m.content} />}
          />
          {changes.map((c, i) => <FileChangeCard key={`${c.path}-${i}`} change={c} root={workspace} />)}
        </div>
      )
    }
    if (skipIndices.has(index) || answerIndices.has(index) || approvalProse.has(index)) return null
    switch (msg.type) {
      case 'user': {
        const images = ((msg as UserMessage).attachments ?? []).filter(a => a.data && a.mimeType.startsWith('image/'))
        return (
          <div key={index} className="flex flex-col items-end gap-1.5">
            {images.length > 0 && (
              <div className="flex max-w-[85%] flex-wrap justify-end gap-1.5">
                {images.map((a, i) => (
                  <img key={i} src={`data:${a.mimeType};base64,${a.data}`} alt={a.filename || 'Pasted image'}
                    className="max-h-40 max-w-[240px] rounded-lg border border-border object-contain" />
                ))}
              </div>
            )}
            {msg.content && <div className="chat-bubble-user max-w-[85%] rounded-2xl px-4 py-2.5 text-sm whitespace-pre-wrap">{msg.content}</div>}
          </div>
        )
      }
      case 'agent':
        return (msg as AgentMessage).content ? <AgentBubble key={index} content={(msg as AgentMessage).content} /> : null
      case 'plan':
        if (onShowPlan) {
          return <PlanSummaryCard key={index} plan={msg as PlanMessage} disabled={isStreaming} onApprove={onApprovePlan} onShow={onShowPlan} />
        }
        return (
          <div key={index} className="rounded-2xl border border-border bg-card p-1 shadow-sm">
            <PlanPanel data={msg as PlanMessage} disabled={isStreaming} onApprove={onApprovePlan} />
          </div>
        )
      case 'approval': {
        const options = Array.isArray(msg.options) ? (msg.options as unknown[]).map(String) : []
        const folder = msg.kind === 'folder'
        const paths = folder && Array.isArray(msg.paths) ? msg.paths : []
        const answer = approvalAnswers.get(index)
        if (answer !== undefined) {
          const denied = /^(no|deny|denied)/i.test(answer)
          const args = (msg as ApprovalMessage).args
          const title = toolTitle(String(msg.toolName), args, 'request')
          const what = folder ? paths.join(', ') : title.detail
          const verb = folder ? 'folder access' : title.verb
          return (
            <p key={index} className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground" aria-label={folder ? 'Folder access decision' : 'Tool approval decision'} title={folder ? undefined : String(msg.toolName)}>
              {denied ? <ShieldX className="size-3.5 shrink-0 text-destructive" aria-hidden /> : <ShieldCheck className="size-3.5 shrink-0 text-[color:var(--success)]" aria-hidden />}
              <span className="shrink-0 font-medium">{denied ? 'Denied' : options.includes(answer) || answer === 'Allowed' ? answer : 'Answered'}</span>
              <span className="shrink-0">·</span>
              <span className="shrink-0">{verb}</span>
              {what && <span className={cn('truncate', !folder && title.mono && 'font-mono')} title={what}>{what}</span>}
            </p>
          )
        }
        return (
          <div key={index} className="rounded-xl border border-l-[3px] border-[color:var(--border-soft)] border-l-primary bg-card p-3 shadow-sm" role="group" aria-label={folder ? 'Folder access approval' : 'Tool approval'}>
            <div className="mb-2 flex items-center gap-2">
              <ShieldQuestion className="size-4 shrink-0 text-primary" aria-hidden />
              <p className="min-w-0 flex-1 text-sm font-medium text-foreground" data-testid="approval-title">
                {folder ? 'Allow access outside the project' : toolTitle(String(msg.toolName), (msg as ApprovalMessage).args, 'request').verb}
                {msg.subAgent && <span className="font-normal text-muted-foreground"> (sub-agent)</span>}
              </p>
              {!folder && <code className="shrink-0 rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">{String(msg.toolName)}</code>}
            </div>
            {!folder && <ApprovalArgs toolName={String(msg.toolName)} args={(msg as ApprovalMessage).args} />}
            {paths.length > 0 && (
              <ul className="mb-2 space-y-0.5" aria-label="Requested paths">
                {paths.map(p => <li key={p} className="font-mono text-xs break-all text-foreground">{p}</li>)}
              </ul>
            )}
            <div className="flex flex-wrap gap-2">
              {options.map((opt, oi) => {
                const hint = folder ? undefined : approvalOptionHint(opt, String(msg.toolName))
                const hintId = hint ? `approval-${index}-hint-${oi}` : undefined
                return (
                  <span key={opt} className="contents">
                    <Button size="sm" variant={/^(yes|approve|allow)/i.test(opt) ? 'default' : 'outline'} onClick={() => onApproval?.(opt)} disabled={isStreaming || !onApproval} title={hint} aria-describedby={hintId}>
                      {opt}
                    </Button>
                    {hint && <span id={hintId} className="sr-only">{hint}</span>}
                  </span>
                )
              })}
            </div>
          </div>
        )
      }
      case 'chat_question': {
        const q = msg as ChatQuestionMessage
        if (isChatQuestionAnswered(messages, index)) {
          return q.prompt ? <AgentBubble key={index} content={q.prompt} /> : null
        }
        return (
          <div key={index} className="w-full max-w-2xl" data-testid="code-question">
            <QuestionCard
              key={q.questionId}
              question={q}
              answered={q.answered}
              disabled={isStreaming || !onAnswerQuestion}
              onAnswer={({ label }) => onAnswerQuestion?.(q.questionId, label)}
            />
          </div>
        )
      }
      case 'auto_approved':
        return (
          <p key={index} className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Check className="size-3" aria-hidden /> Auto-approved <code className="font-mono">{String(msg.toolName)}</code>
          </p>
        )
      case 'system':
        return (
          <p key={index} className="flex items-start gap-2 rounded-lg bg-muted/60 px-3 py-2 text-xs text-muted-foreground">
            <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden /> {msg.content}
          </p>
        )
      case 'error':
      case 'error_info': {
        const text = msg.type === 'error' ? msg.content : `${String(msg.title || 'Error')}: ${String(msg.reason || '')}`
        return (
          <div key={index} className="flex items-start gap-3 rounded-xl border border-destructive/30 bg-destructive/10 p-3 text-sm" role="alert">
            <AlertCircle className="mt-0.5 size-4 shrink-0 text-destructive" aria-hidden />
            <p className="flex-1 text-foreground">{text}</p>
            {onRetry && index === lastErrorIndex && !isStreaming && (
              <Button size="sm" variant="outline" onClick={onRetry}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
            )}
          </div>
        )
      }
      default:
        return null
    }
  }

  return (
    <WorkspaceFilesContext.Provider value={files}>
    <div className="relative min-h-0 flex-1">
      <div ref={scrollRef} onScroll={onScroll} className="absolute inset-0 overflow-y-auto" data-testid="code-transcript">
        <div ref={contentRef} className="mx-auto flex w-full max-w-3xl flex-col gap-4 px-6 py-6">
          {loading ? (
            <div className="flex justify-center py-16"><Loader2 className="size-5 animate-spin text-primary" aria-label="Loading" /></div>
          ) : messages.length === 0 && starting ? (
            <StartingCard source={source} />
          ) : messages.length === 0 ? (
            emptyContent ?? <p className="py-16 text-center text-sm text-muted-foreground">{emptyText}</p>
          ) : (
            <>
              {hidden > 0 && (
                <div className="flex justify-center">
                  <button type="button" onClick={showEarlier}
                    className="rounded-full border border-border bg-card px-3 py-1 text-xs text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
                    Show earlier messages ({hidden})
                  </button>
                </div>
              )}
              {messages.slice(start).map((m, i) => renderMessage(m, start + i))}
            </>
          )}
          {isStreaming && (
            <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
              <span className="relative flex size-2"><span className="absolute inline-flex size-full animate-ping rounded-full bg-primary/60" /><span className="relative inline-flex size-2 rounded-full bg-primary" /></span>
              {workingText ?? <>Astonish is working in <span className="font-mono">{container || 'the container'}</span>…</>}
            </p>
          )}
        </div>
      </div>
      {!pinned && (
        <button
          type="button"
          onClick={jumpToLatest}
          className={cn('absolute bottom-3 left-1/2 inline-flex -translate-x-1/2 items-center gap-1.5 rounded-full border border-border bg-card px-3 py-1.5 text-xs font-medium text-foreground shadow-md transition hover:bg-[color:var(--item-hover)]')}
        >
          <ArrowDown className="size-3.5" aria-hidden /> Jump to latest
        </button>
      )}
    </div>
    </WorkspaceFilesContext.Provider>
  )
}

/** Memoized: typing in the composer must not re-render a long transcript. */
export default memo(CodeTranscript)
