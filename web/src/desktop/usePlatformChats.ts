import { useCallback, useEffect, useRef, useState } from 'react'

import { EngineError } from './localEngine'
import { PlatformState, type PlatformInfo } from './localPlatform'
import { deletePlatformChat, listPlatformChats, type PlatformChat } from './platformChats'
import { PlatformExpiredError } from './remotePlatform'

/** States of the sidebar's Chats section. */
export const PlatformChatsStatus = {
  Hidden: 'hidden',
  Disconnected: 'disconnected',
  Expired: 'expired',
  Loading: 'loading',
  Ready: 'ready',
  Failed: 'failed',
} as const
export type PlatformChatsStatusId = typeof PlatformChatsStatus[keyof typeof PlatformChatsStatus]

export interface PlatformChats {
  chats: PlatformChat[]
  status: PlatformChatsStatusId
  error: string | null
  refresh: () => void
  /** Deletes a chat; rejects with a readable Error for the row. */
  remove: (id: string) => Promise<void>
}

/** Window focus refreshes the list at most this often. */
export const FOCUS_REFRESH_MS = 5000

/** The platform's Studio chats for the sidebar (null platform: no platform support). */
export default function usePlatformChats(platform: PlatformInfo | null): PlatformChats {
  const state = platform?.state
  const url = platform?.url ?? ''
  const connected = state === PlatformState.Connected
  const [chats, setChats] = useState<PlatformChat[]>([])
  const [loadState, setLoadState] = useState<'loading' | 'ready' | 'failed'>('loading')
  const [error, setError] = useState<string | null>(null)
  const seq = useRef(0)
  const loadedOnce = useRef(false)

  const refresh = useCallback(() => {
    if (!connected) return
    const n = ++seq.current
    if (!loadedOnce.current) setLoadState('loading')
    listPlatformChats()
      .then(list => {
        if (n !== seq.current) return
        loadedOnce.current = true
        setChats(list)
        setError(null)
        setLoadState('ready')
      })
      .catch(err => {
        if (n !== seq.current) return
        // An expired sign-in switches the platform state through the window event.
        if (err instanceof PlatformExpiredError) return
        setError(err instanceof Error ? err.message : String(err))
        setLoadState('failed')
      })
  }, [connected])

  useEffect(() => {
    seq.current++
    loadedOnce.current = false
    setChats([])
    setError(null)
    setLoadState('loading')
    if (connected) refresh()
  }, [connected, url, refresh])

  useEffect(() => {
    if (!connected) return
    // Quick window switches refresh at most once per FOCUS_REFRESH_MS.
    let last = 0
    const onFocus = () => {
      const now = Date.now()
      if (now - last < FOCUS_REFRESH_MS) return
      last = now
      refresh()
    }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [connected, refresh])

  const remove = useCallback(async (id: string) => {
    try {
      await deletePlatformChat(id)
    } catch (err) {
      if (err instanceof EngineError && err.status === 404) throw new Error('This chat no longer exists.', { cause: err })
      throw err instanceof Error ? err : new Error(String(err))
    }
    setChats(prev => prev.filter(c => c.id !== id))
  }, [])

  let status: PlatformChatsStatusId
  if (!platform) status = PlatformChatsStatus.Hidden
  else if (state === PlatformState.Expired) status = PlatformChatsStatus.Expired
  else if (!connected) status = PlatformChatsStatus.Disconnected
  else status = loadState === 'ready' ? PlatformChatsStatus.Ready : loadState === 'failed' ? PlatformChatsStatus.Failed : PlatformChatsStatus.Loading

  return { chats: connected ? chats : [], status, error, refresh, remove }
}
