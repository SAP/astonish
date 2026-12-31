import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Cloud } from 'lucide-react'

import { Button } from '@/components/ui/button'

import useAgentChat, { type AgentChatTransport } from '@/agents/useAgentChat'
import type { AttachmentPayload } from '@/api/studioChat'
import ChatComposer from '@/components/chat/ChatComposer'
import ChatToolbar, { type MemoryScope } from '@/components/chat/ChatToolbar'
import type { TokenUsage } from '@/components/chat/UsagePopover'
import useChatAttachments from '@/components/chat/useChatAttachments'
import CodeTranscript from '@/code/CodeTranscript'
import { withNotifications } from './LocalSessionView'
import { makePlatformTransport, PLATFORM_CHAT_APP } from './platformChats'
import { PlatformModelBadge, PlatformModelBanner, usePlatformChatModel } from './PlatformModelBadge'
import { UNTITLED_SESSION } from './SidebarSessionRow'

export const PLATFORM_CHAT_EMPTY_TEXT = 'Ask anything — this chat runs on your platform.'

export interface PlatformTurnOpts {
  attachments?: AttachmentPayload[]
}

export const ZERO_USAGE: TokenUsage = { inputTokens: 0, outputTokens: 0, totalTokens: 0 }

/** The placeholder of a platform chat's composer, like Studio chat's. */
export function platformChatPlaceholder(streaming: boolean, hasAttachments: boolean): string {
  if (streaming) return 'Agent is responding...'
  if (hasAttachments) return 'Add a message or press Enter to send attachments...'
  return 'Say hi, or drop a task in here…'
}

export interface PlatformChatViewProps {
  sessionId: string
  title: string
  /** The platform host (pill, hints). */
  host: string
  expired?: boolean
  /** The sign-in lacks tool permission: chat works, tools are refused. */
  noTools?: boolean
  onTurnDone?: () => void
  onStreamingChange?: (streaming: boolean) => void
  onSignIn?: () => void
  /** The memory scope to start with (a new chat hands its choice over). */
  initialMemoryScope?: MemoryScope
  /** Overrides the platform transport (tests). */
  transport?: AgentChatTransport
}

/** Header of a platform chat (shared with the new-chat view). */
export function PlatformChatHeader({ title, host, working }: { title: string; host: string; working: boolean }) {
  return (
    <header className="flex h-12 shrink-0 items-center gap-3 border-b border-border px-4">
      <h1 className="min-w-0 truncate text-sm font-semibold text-foreground" title={title}>{title}</h1>
      <span className="inline-flex shrink-0 items-center gap-1 rounded-full border border-[color:var(--border-soft)] px-2 py-0.5 text-[10px] font-medium text-muted-foreground" data-testid="session-context">
        <Cloud className="size-3" aria-hidden /> {host}
      </span>
      {working && <span className="rounded-full bg-primary/15 px-2 py-0.5 text-[10px] font-medium text-primary">Working</span>}
    </header>
  )
}

/** The banner text over a chat whose platform sign-in expired. */
export function platformExpiredText(host: string): string {
  return `Your session on ${host} expired. Sign in again to continue.`
}

/** Shown under the header while the platform sign-in is expired. */
export function PlatformExpiredBanner({ host, onSignIn }: { host: string; onSignIn?: () => void }) {
  return (
    <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b border-border bg-muted px-4 py-2 text-xs text-foreground">
      <span>{platformExpiredText(host)}</span>
      <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again</Button>
    </div>
  )
}

/** The notice over a chat whose sign-in does not allow tools. */
export function platformNoToolsText(host: string): string {
  return `Tools are turned off for this sign-in to ${host}. Sign in again to let Astonish use tools (this needs an up-to-date platform).`
}

/** Shown under the header while the sign-in lacks tool permission. */
export function PlatformNoToolsBanner({ host, onSignIn }: { host: string; onSignIn?: () => void }) {
  return (
    <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b border-border bg-muted px-4 py-2 text-xs text-foreground">
      <span>{platformNoToolsText(host)}</span>
      <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again</Button>
    </div>
  )
}

/**
 * One Studio chat on the platform, laid out like Studio chat: the toolbar
 * (model, Team / Personal memory, usage), the transcript, and Studio's
 * composer (attach, drag and drop, pasted images, send / stop).
 */
export default function PlatformChatView({ sessionId, title, host, expired = false, noTools = false, onTurnDone, onStreamingChange, onSignIn, initialMemoryScope = 'team', transport: override }: PlatformChatViewProps) {
  const shown = title || UNTITLED_SESSION
  const titleRef = useRef(shown)
  useEffect(() => { titleRef.current = shown }, [shown])
  const [memoryScope, setMemoryScope] = useState<MemoryScope>(initialMemoryScope)
  const scopeRef = useRef(memoryScope)
  useEffect(() => { scopeRef.current = memoryScope }, [memoryScope])
  const [usage, setUsage] = useState<TokenUsage>(ZERO_USAGE)
  const [turnStart, setTurnStart] = useState<number | null>(null)
  const [turns, setTurns] = useState(0)
  const transport = useMemo(() => withNotifications(override ?? makePlatformTransport({
    memoryScope: () => scopeRef.current,
    onUsage: u => setUsage(prev => ({ inputTokens: prev.inputTokens + u.inputTokens, outputTokens: prev.outputTokens + u.outputTokens, totalTokens: prev.totalTokens + u.totalTokens })),
    onHistoryUsage: setUsage,
  }), () => titleRef.current), [override])
  const turnDone = useCallback(() => { setTurns(n => n + 1); onTurnDone?.() }, [onTurnDone])
  const chat = useAgentChat<PlatformTurnOpts>(sessionId, {
    appName: PLATFORM_CHAT_APP,
    transport,
    onTurnDone: turnDone,
    requestFlags: o => ({ ...(o.attachments?.length ? { attachments: o.attachments } : {}) }),
  })
  useEffect(() => { onStreamingChange?.(chat.isStreaming) }, [chat.isStreaming, onStreamingChange])
  const model = usePlatformChatModel(sessionId, turns)

  const [input, setInput] = useState('')
  const [composerError, setComposerError] = useState<string | null>(null)
  const files = useChatAttachments(setComposerError)
  const { send, answerQuestion, lastUserText } = chat
  const submit = useCallback(async () => {
    if (expired || chat.isStreaming) return
    if (!input.trim() && files.attachments.length === 0) return
    const attachments = files.attachments.length ? await files.toPayloads() : undefined
    setComposerError(null)
    setTurnStart(Date.now())
    send(input, { attachments })
    setInput('')
    files.clear()
  }, [expired, chat.isStreaming, input, files, send])

  const onApproval = useCallback((opt: string) => send(opt, {}), [send])
  const onAnswerQuestion = useCallback((id: string, a: string) => answerQuestion(id, a, {}), [answerQuestion])
  const onRetry = useMemo(() => (lastUserText ? () => send(lastUserText, {}) : undefined), [lastUserText, send])

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PlatformChatHeader title={shown} host={host} working={chat.isStreaming} />
      <ChatToolbar
        model={<PlatformModelBadge model={model} />}
        memoryScope={memoryScope}
        onMemoryScopeChange={setMemoryScope}
        usage={usage}
        isStreaming={chat.isStreaming}
        sessionStartTime={turnStart}
        below={<PlatformModelBanner model={model} />}
      />
      {expired && <PlatformExpiredBanner host={host} onSignIn={onSignIn} />}
      {!expired && noTools && <PlatformNoToolsBanner host={host} onSignIn={onSignIn} />}
      <section className="relative flex min-h-0 min-w-0 flex-1 flex-col">
        <CodeTranscript
          messages={chat.messages}
          isStreaming={chat.isStreaming}
          loading={chat.loading}
          emptyText={PLATFORM_CHAT_EMPTY_TEXT}
          workingText={`Astonish is working on ${host}…`}
          onApproval={expired ? undefined : onApproval}
          onAnswerQuestion={expired ? undefined : onAnswerQuestion}
          onRetry={expired ? undefined : onRetry}
        />
        <ChatComposer
          value={input}
          onChange={setInput}
          onSubmit={() => { void submit() }}
          attachments={files}
          streaming={chat.isStreaming}
          onStop={chat.stop}
          disabled={expired}
          ariaLabel={`Message Astonish on ${host}`}
          placeholder={expired ? platformExpiredText(host) : platformChatPlaceholder(chat.isStreaming, files.attachments.length > 0)}
          above={composerError ? <p role="alert" className="pb-2 text-xs text-destructive">{composerError}</p> : undefined}
          autoFocus
        />
      </section>
    </div>
  )
}
