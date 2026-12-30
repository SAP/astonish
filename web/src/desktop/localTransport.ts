// AgentChatTransport over the desktop engine's local session API
// (/local/v1/repositories/{rid}/sessions/{sid}/...). The chat hook drives it
// exactly like the Studio transport, so live and restored transcripts share
// the same reducer.
import type { AgentChatAttachParams, AgentChatTransport } from '@/agents/useAgentChat'
import { readSSEStream, type ConnectChatParams } from '@/api/studioChat'
import { EngineError, engineFetch, LocalSessionError, sessionHistory, sessionPath, sessionStatus, stopSession } from './localEngine'

/** Shown when another Astonish process holds the session lock. */
export const READ_ONLY_TEXT = 'This session is open in another Astonish window. Close it there to continue here.'

type OnEvent = (type: string, data: Record<string, unknown>) => void

function dispatch(onEvent: OnEvent) {
  return (frame: { event: string; data: string }) => {
    let data: Record<string, unknown>
    try {
      data = JSON.parse(frame.data)
    } catch {
      return
    }
    onEvent(frame.event, data)
  }
}

function toError(err: unknown): Error {
  if (err instanceof EngineError && (err.status === 423 || err.code === LocalSessionError.ReadOnly)) {
    return new Error(READ_ONLY_TEXT)
  }
  return err instanceof Error ? err : new Error(String(err))
}

/** Runs one SSE request; abort ends it as done, failures become onError. */
function stream(
  path: string,
  init: RequestInit,
  p: { onEvent: OnEvent; onError?: (err: Error) => void; onDone?: () => void },
): AbortController {
  const controller = new AbortController()
  void (async () => {
    try {
      const res = await engineFetch(path, { ...init, signal: controller.signal })
      if (res.status !== 204 && res.body) {
        await readSSEStream(res.body, controller.signal, dispatch(p.onEvent))
      }
      p.onDone?.()
    } catch (err) {
      if (controller.signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        p.onDone?.()
        return
      }
      if (p.onError) p.onError(toError(err))
      else p.onDone?.()
    }
  })()
  return controller
}

/** The chat transport of a repository's local sessions. */
export function makeLocalTransport(rid: string): AgentChatTransport {
  return {
    connect: (p: ConnectChatParams) => stream(sessionPath(rid, p.sessionId || '', 'turn'), {
      method: 'POST',
      body: JSON.stringify({
        message: p.message || '',
        graphPlanMode: !!p.graphPlanMode,
        approvedPlanExecution: !!p.approvedPlanExecution,
        autoApprove: !!p.autoApprove,
        ...(p.attachments?.length ? { attachments: p.attachments } : {}),
      }),
    }, p),
    attach: (p: AgentChatAttachParams) => stream(sessionPath(rid, p.sessionId, 'stream'), {}, p),
    status: sid => sessionStatus(rid, sid),
    stop: sid => stopSession(rid, sid),
    history: sid => sessionHistory(rid, sid),
  }
}
