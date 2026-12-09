import { useCallback, useEffect, useRef, useState } from 'react'
import { listBotArtifacts, invalidatesBotFiles, type BotArtifactRecord } from '@/api/botFiles'
import type { Bot } from '@/api/bots'
import { BotLibraryStatus } from './BotFileLibrary'

export function useBotArtifactLibrary(bot: Bot, revision: number) {
  const [artifacts, setArtifacts] = useState<BotArtifactRecord[]>([])
  const [status, setStatus] = useState<BotLibraryStatus>(BotLibraryStatus.Ready)
  const [error, setError] = useState('')
  const [next, setNext] = useState<string>()
  const open = useRef(false)
  const controller = useRef<AbortController | null>(null)
  const generation = useRef(0)
  const load = useCallback(async (cursor?: string) => {
    controller.current?.abort()
    const request = new AbortController(); controller.current = request
    const gen = ++generation.current
    setStatus(BotLibraryStatus.Loading); setError('')
    try {
      const page = await listBotArtifacts(bot.id, bot.scope, request.signal, cursor)
      if (request.signal.aborted || gen !== generation.current) return
      if (page.artifacts.some(a => a.home_id !== bot.home?.id || a.home_session_id !== bot.home_session_id)) throw new Error('Artifact Home mismatch')
      setArtifacts(previous => [...new Map([...(cursor ? previous : []), ...page.artifacts].map(a => [a.id, a])).values()].sort((a, b) => Date.parse(b.ready_at) - Date.parse(a.ready_at) || b.id.localeCompare(a.id)))
      setNext(page.next); setStatus(BotLibraryStatus.Ready)
    } catch (e) {
      if (request.signal.aborted || gen !== generation.current) return
      setError(e instanceof Error ? e.message : 'Files unavailable')
      if (invalidatesBotFiles(e)) { setArtifacts([]); setNext(undefined); setStatus(BotLibraryStatus.Unavailable) } else setStatus(BotLibraryStatus.Error)
    }
  }, [bot.id, bot.scope, bot.home?.id, bot.home_session_id])
  const refresh = useCallback(() => { if (open.current) void load() }, [load])
  useEffect(() => {
    // Last-known rows are scoped to one immutable Home, never a new owner/Home.
    controller.current?.abort(); generation.current++
    open.current = false
    setArtifacts([]); setNext(undefined); setError(''); setStatus(BotLibraryStatus.Ready)
  }, [bot.id, bot.scope, bot.home?.id, bot.home_session_id])
  useEffect(() => {
    refresh()
    window.addEventListener('astonish:bots-updated', refresh)
    const scopedRefresh = (e: Event) => { if ((e as CustomEvent).detail?.botId === bot.id) refresh() }
    window.addEventListener('astonish:bot-files-refresh', scopedRefresh)
    return () => { window.removeEventListener('astonish:bots-updated', refresh); window.removeEventListener('astonish:bot-files-refresh', scopedRefresh); controller.current?.abort() }
  }, [refresh, revision])
  return { artifacts, status, error, next, refresh, onOpen: () => { open.current = true; void load() }, onClose: () => { open.current = false; controller.current?.abort() }, retry: () => void load(), loadMore: () => void load(next) }
}
