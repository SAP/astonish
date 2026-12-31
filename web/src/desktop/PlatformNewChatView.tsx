import { useCallback, useEffect, useMemo, useRef, useState } from 'react'

import type { AgentChatTransport } from '@/agents/useAgentChat'
import type { AttachmentPayload } from '@/api/studioChat'
import type { ChatMsg } from '@/components/chat/chatTypes'
import CodeComposer from '@/code/CodeComposer'
import CodeTranscript from '@/code/CodeTranscript'
import { CodeMode } from '@/code/codeModes'
import { loadAutoApproveDefault } from './desktopPrefs'
import { makePlatformTransport, PLATFORM_CHAT_APP } from './platformChats'
import { CHAT_MODE_PILL, PLATFORM_CHAT_EMPTY_TEXT, PlatformChatHeader, PlatformExpiredBanner, platformExpiredText, PlatformNoToolsBanner } from './PlatformChatView'

/** States of the new-chat view. */
export const NewChatState = {
  Idle: 'idle',
  Starting: 'starting',
  Failed: 'failed',
} as const
export type NewChatStateId = typeof NewChatState[keyof typeof NewChatState]

export const NEW_CHAT_TITLE = 'New chat'
export const NOT_STARTED_TEXT = 'The platform did not start the chat. Try again.'

export interface PlatformNewChatViewProps {
  host: string
  expired?: boolean
  /** The sign-in lacks tool permission: chat works, tools are refused. */
  noTools?: boolean
  /** The platform created the chat: open it (its view re-attaches to the turn). */
  onCreated: (sessionId: string) => void
  /** The platform's chat list may have changed without a handover (a chat
   *  stopped before its id arrived, or a failed start): refresh it. */
  onChanged?: () => void
  onSignIn?: () => void
  /** Overrides the platform transport (tests). */
  transport?: AgentChatTransport
}

/**
 * A chat that does not exist yet. The first message starts it; as soon as
 * the platform announces the new session id (`session` event) this view
 * stops watching (the turn keeps running on the platform) and hands over to
 * the chat view, which restores the history and re-attaches. So the
 * transcript is always built by the shared chat hook.
 */
/** How long a stopped start keeps listening for its session id. */
export const STOP_DRAIN_MS = 60_000

export default function PlatformNewChatView({ host, expired = false, noTools = false, onCreated, onChanged, onSignIn, transport: override }: PlatformNewChatViewProps) {
  const transport = useMemo(() => override ?? makePlatformTransport(), [override])
  const [state, setState] = useState<NewChatStateId>(NewChatState.Idle)
  const [error, setError] = useState<string | null>(null)
  const [messages, setMessages] = useState<ChatMsg[]>([])
  const [input, setInput] = useState('')
  const [images, setImages] = useState<AttachmentPayload[]>([])
  const [autoApprove, setAutoApprove] = useState(loadAutoApproveDefault)
  const ctrl = useRef<AbortController | null>(null)
  const handed = useRef(false)
  const sent = useRef<{ text: string; images: AttachmentPayload[] }>({ text: '', images: [] })
  const onCreatedRef = useRef(onCreated)
  const onChangedRef = useRef(onChanged)
  useEffect(() => { onCreatedRef.current = onCreated; onChangedRef.current = onChanged })
  // A start the user stopped before its id arrived: still listening so the
  // chat, if the platform created it, can be stopped (see stop()).
  const draining = useRef<{ ctrl: AbortController; stopped: boolean } | null>(null)
  useEffect(() => () => { ctrl.current?.abort() }, [])

  const restore = useCallback(() => {
    setInput(sent.current.text)
    setImages(sent.current.images)
    setMessages([])
  }, [])

  const submit = useCallback(() => {
    if (expired || state === NewChatState.Starting) return
    const text = input.trim()
    if (!text && images.length === 0) return
    sent.current = { text: input, images }
    handed.current = false
    setError(null)
    setInput('')
    setImages([])
    setMessages([{ type: 'user', content: text } as ChatMsg])
    setState(NewChatState.Starting)
    // The callbacks act only for this attempt (not after a Stop or a handover).
    const c = transport.connect({
      sessionId: '',
      message: text,
      appName: PLATFORM_CHAT_APP,
      autoApprove,
      ...(images.length ? { attachments: images } : {}),
      onEvent: (type, data) => {
        if (type !== 'session') return
        const id = typeof data.sessionId === 'string' ? data.sessionId : ''
        if (!id) return
        const d = draining.current
        if (d && d.ctrl === c) {
          // Stopped before the id arrived: the platform created the chat
          // anyway and runs its turn detached. Stop it, and show it.
          if (d.stopped) return
          d.stopped = true
          draining.current = null
          c.abort()
          void transport.stop(id).finally(() => onChangedRef.current?.())
          return
        }
        if (handed.current || ctrl.current !== c) return
        handed.current = true
        c.abort()
        onCreatedRef.current(id)
      },
      onError: err => {
        if (draining.current?.ctrl === c) { draining.current = null; onChangedRef.current?.(); return }
        if (handed.current || ctrl.current !== c) return
        ctrl.current = null
        setError(err.message)
        setState(NewChatState.Failed)
        restore()
        // The platform may have accepted the turn before failing (e.g. the
        // gateway's header timeout): refresh so a created chat shows up.
        onChangedRef.current?.()
      },
      onDone: () => {
        if (draining.current?.ctrl === c) { draining.current = null; return }
        if (handed.current || ctrl.current !== c) return
        ctrl.current = null
        setError(NOT_STARTED_TEXT)
        setState(NewChatState.Failed)
        restore()
      },
    })
    ctrl.current = c
  }, [transport, expired, state, input, images, autoApprove, restore])

  // Stop before the id arrived: the platform may already run the turn on a
  // detached runner that aborting our stream would not stop. Keep listening
  // (bounded) for the session event and stop that chat when it comes; the
  // composer goes back to idle with the text right away.
  const stop = useCallback(() => {
    const c = ctrl.current
    ctrl.current = null
    if (c) {
      draining.current = { ctrl: c, stopped: false }
      window.setTimeout(() => {
        if (draining.current?.ctrl === c) { draining.current = null; c.abort() }
      }, STOP_DRAIN_MS)
    }
    setState(NewChatState.Idle)
    restore()
  }, [restore])

  const starting = state === NewChatState.Starting
  return (
    <div className="flex h-full min-h-0 flex-col">
      <PlatformChatHeader title={NEW_CHAT_TITLE} host={host} working={starting} />
      {expired && <PlatformExpiredBanner host={host} onSignIn={onSignIn} />}
      {!expired && noTools && <PlatformNoToolsBanner host={host} onSignIn={onSignIn} />}
      <section className="relative flex min-h-0 min-w-0 flex-1 flex-col">
        <CodeTranscript
          messages={messages}
          isStreaming={starting}
          loading={false}
          emptyText={PLATFORM_CHAT_EMPTY_TEXT}
          workingText="Starting…"
        />
        <div className="mx-auto w-full max-w-3xl px-6 pb-5">
          {state === NewChatState.Failed && error && (
            <p role="alert" className="pb-2 text-xs text-destructive">{error}</p>
          )}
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
            busy={starting}
            onStop={stop}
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
