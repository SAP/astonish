import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Cloud, MessageSquare } from 'lucide-react'

import { Button } from '@/components/ui/button'

import useAgentChat, { type AgentChatTransport } from '@/agents/useAgentChat'
import type { AttachmentPayload } from '@/api/studioChat'
import CodeComposer from '@/code/CodeComposer'
import CodeTranscript from '@/code/CodeTranscript'
import { CodeMode } from '@/code/codeModes'
import { loadAutoApproveDefault } from './desktopPrefs'
import { withNotifications } from './LocalSessionView'
import { makePlatformTransport, PLATFORM_CHAT_APP } from './platformChats'
import { UNTITLED_SESSION } from './SidebarSessionRow'

export const PLATFORM_CHAT_EMPTY_TEXT = 'Ask anything — this chat runs on your platform.'

export interface PlatformTurnOpts {
  autoApprove: boolean
  attachments?: AttachmentPayload[]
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

/** The fixed mode pill of platform chats (Studio chats have no modes). */
export const CHAT_MODE_PILL = (
  <span className="inline-flex items-center gap-1 rounded-full border border-[color:var(--border-soft)] px-2 py-0.5 text-[11px] font-medium text-muted-foreground">
    <MessageSquare className="size-3" aria-hidden /> Chat
  </span>
)

/** One Studio chat on the platform: history, live turns, approvals, questions, stop. */
export default function PlatformChatView({ sessionId, title, host, expired = false, noTools = false, onTurnDone, onStreamingChange, onSignIn, transport: override }: PlatformChatViewProps) {
  const shown = title || UNTITLED_SESSION
  const titleRef = useRef(shown)
  useEffect(() => { titleRef.current = shown }, [shown])
  const transport = useMemo(() => withNotifications(override ?? makePlatformTransport(), () => titleRef.current), [override])
  const chat = useAgentChat<PlatformTurnOpts>(sessionId, {
    appName: PLATFORM_CHAT_APP,
    transport,
    onTurnDone,
    requestFlags: o => ({ autoApprove: o.autoApprove, ...(o.attachments?.length ? { attachments: o.attachments } : {}) }),
  })
  useEffect(() => { onStreamingChange?.(chat.isStreaming) }, [chat.isStreaming, onStreamingChange])

  const [input, setInput] = useState('')
  const [images, setImages] = useState<AttachmentPayload[]>([])
  const [autoApprove, setAutoApprove] = useState(loadAutoApproveDefault)
  const submit = useCallback(() => {
    if (expired) return
    if (!input.trim() && images.length === 0) return
    chat.send(input, { autoApprove, attachments: images })
    setInput('')
    setImages([])
  }, [chat, input, images, autoApprove, expired])

  const { send, answerQuestion, lastUserText } = chat
  const onApproval = useCallback((opt: string) => send(opt, { autoApprove }), [send, autoApprove])
  const onAnswerQuestion = useCallback((id: string, a: string) => answerQuestion(id, a, { autoApprove }), [answerQuestion, autoApprove])
  const onRetry = useMemo(() => (lastUserText ? () => send(lastUserText, { autoApprove }) : undefined), [lastUserText, send, autoApprove])

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PlatformChatHeader title={shown} host={host} working={chat.isStreaming} />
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
        <div className="mx-auto w-full max-w-3xl px-6 pb-5">
          <CodeComposer
            variant="docked"
            value={input}
            onChange={setInput}
            onSubmit={submit}
            mode={CodeMode.Normal}
            onModeChange={() => {}}
            modeSlot={CHAT_MODE_PILL}
            placeholder={`Message Astonish on ${host}…`}
            autoApprove={autoApprove}
            onAutoApproveChange={setAutoApprove}
            allowFactory={false}
            autoApproveHint={`Tools run on ${host}`}
            busy={chat.isStreaming}
            onStop={chat.stop}
            images={images}
            onImagesChange={setImages}
            disabled={expired}
            disabledReason={expired ? platformExpiredText(host) : undefined}
            autoFocus
          />
        </div>
      </section>
    </div>
  )
}
