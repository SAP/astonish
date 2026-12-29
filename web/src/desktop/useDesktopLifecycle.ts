// Desktop shell lifecycle: background notifications and the quit
// confirmation when sessions are still working. Both are no-ops outside Tauri.
import { useEffect } from 'react'
import { invoke } from '@tauri-apps/api/core'
import { listen } from '@tauri-apps/api/event'
import { ask } from '@tauri-apps/plugin-dialog'
import { isPermissionGranted, requestPermission, sendNotification } from '@tauri-apps/plugin-notification'

import { activeSessions, isTauri } from './localEngine'

/** Tauri event emitted when the user asks to quit (Cmd+Q, menu, last window). */
export const QUIT_REQUESTED_EVENT = 'app://quit-requested'
/** Tauri command that stops the engine and exits. */
export const QUIT_APP_COMMAND = 'quit_app'
/** Tauri command that cancels the shell's quit fallback timer. */
export const QUIT_ACK_COMMAND = 'quit_ack'

let permission: Promise<boolean> | null = null

/** Test hook: forget the cached notification permission. */
export function resetNotificationPermission(): void {
  permission = null
}

async function notificationsAllowed(): Promise<boolean> {
  if (!permission) {
    permission = (async () => {
      if (await isPermissionGranted()) return true
      return (await requestPermission()) === 'granted'
    })().catch(() => false)
  }
  return permission
}

/** Shows a system notification while the window is not focused. */
export async function notify(body: string): Promise<void> {
  if (!isTauri() || document.hasFocus()) return
  try {
    if (await notificationsAllowed()) sendNotification({ title: 'Astonish', body })
  } catch {
    /* notifications are best-effort */
  }
}

/** Text of the quit confirmation for n working sessions. */
export function quitPrompt(n: number): string {
  return `${n} session(s) working. Quit anyway?`
}

/** Answers a quit request: quits at once unless sessions are working and the user cancels. */
export async function handleQuitRequest(): Promise<void> {
  try {
    // Tell the shell the UI is handling the request, so its fallback timer
    // does not quit while the confirmation dialog is open.
    await invoke(QUIT_ACK_COMMAND)
  } catch {
    /* older shells have no ack; their fallback still quits */
  }
  try {
    const working = await activeSessions()
    if (working > 0) {
      const yes = await ask(quitPrompt(working), { title: 'Astonish', kind: 'warning', okLabel: 'Quit', cancelLabel: 'Cancel' })
      if (!yes) return
    }
  } catch {
    /* an unreachable engine must not block quitting */
  }
  await invoke(QUIT_APP_COMMAND)
}

/** Listens for quit requests from the Tauri shell. */
export default function useDesktopLifecycle(): void {
  useEffect(() => {
    if (!isTauri()) return
    let unlisten: (() => void) | undefined
    let disposed = false
    listen(QUIT_REQUESTED_EVENT, () => { void handleQuitRequest() })
      .then(fn => { if (disposed) fn(); else unlisten = fn })
      .catch(() => {})
    return () => { disposed = true; unlisten?.() }
  }, [])
}
