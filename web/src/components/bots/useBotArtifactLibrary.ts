import { useCallback, useEffect, useRef, useState } from 'react'
import { listBotArtifacts, invalidatesBotFiles, type BotArtifactRecord } from '@/api/botFiles'
import { BotAPIError, type Bot } from '@/api/bots'
import { BotLibraryStatus } from './BotFileLibrary'

export function useBotArtifactLibrary(bot: Bot, revision: number) {
  const [artifacts, setArtifacts] = useState<BotArtifactRecord[]>([])
  const [status, setStatus] = useState<BotLibraryStatus>(BotLibraryStatus.Ready)
  const [error, setError] = useState('')
  const [next, setNext] = useState<string>()
  const open = useRef(false)
  const controller = useRef<AbortController | null>(null)
  const generation = useRef(0)
  const loadedPages = useRef(1)
  const identity = `${bot.id}/${bot.scope}/${bot.home?.id || ''}/${bot.home_session_id || ''}`
  const loadedIdentity = useRef(identity)
  const load = useCallback(async (cursor?: string) => {
    controller.current?.abort()
    const request = new AbortController(); controller.current = request
    const gen = ++generation.current
    // Refresh only the range the viewer has loaded, following fresh cursors.
    // Do not publish page one as Ready: absence there cannot delete page-two selection.
    const pageLimit = cursor ? 1 : loadedPages.current
    setStatus(BotLibraryStatus.Loading); setError('')
    try {
      const rows: BotArtifactRecord[] = []
      let pageCursor = cursor, pageNext: string | undefined, pages = 0
      const seenCursors = new Set<string>()
      do {
        const page = await listBotArtifacts(bot.id, bot.scope, request.signal, pageCursor)
        if (request.signal.aborted || gen !== generation.current) return
        if (page.artifacts.some(a => a.home_id !== bot.home?.id || a.home_session_id !== bot.home_session_id)) throw new BotAPIError(403, 'Artifact Home mismatch')
        rows.push(...page.artifacts); pages++; pageNext = page.next
        if (pageNext && seenCursors.has(pageNext)) throw new Error('Invalid artifact registry cursor')
        if (pageNext) seenCursors.add(pageNext)
        pageCursor = pageNext
      } while (pageNext && pages < pageLimit)
      setArtifacts(previous => [...new Map([...(cursor ? previous : []), ...rows].map(a => [a.id, a])).values()].sort((a, b) => Date.parse(b.ready_at) - Date.parse(a.ready_at) || b.id.localeCompare(a.id)))
      loadedPages.current = cursor ? loadedPages.current + pages : pages
      setNext(pageNext); setStatus(BotLibraryStatus.Ready)
    } catch (e) {
      if (request.signal.aborted || gen !== generation.current) return
      setError(e instanceof Error ? e.message : 'Files unavailable')
      if (invalidatesBotFiles(e)) { setArtifacts([]); setNext(undefined); loadedPages.current = 1; setStatus(BotLibraryStatus.Unavailable) } else setStatus(BotLibraryStatus.Error)
    }
  }, [bot.id, bot.scope, bot.home?.id, bot.home_session_id])
  const refresh = useCallback(() => { if (open.current) void load() }, [load])
  useEffect(() => {
    // Last-known rows are scoped to one immutable Home, never a new owner/Home.
    // Reset only on an actual identity change, never on the mount pass:
    // passive effects can flush after a fast first interaction (opening the
    // library), and resetting then aborts that load and marks the panel
    // closed, leaving "No files yet" with no further fetch.
    if (loadedIdentity.current === identity) return
    loadedIdentity.current = identity
    controller.current?.abort(); generation.current++
    open.current = false; loadedPages.current = 1
    setArtifacts([]); setNext(undefined); setError(''); setStatus(BotLibraryStatus.Ready)
  }, [identity])
  useEffect(() => {
    refresh()
    window.addEventListener('astonish:bots-updated', refresh)
    const scopedRefresh = (e: Event) => { if ((e as CustomEvent).detail?.botId === bot.id) refresh() }
    window.addEventListener('astonish:bot-files-refresh', scopedRefresh)
    return () => { window.removeEventListener('astonish:bots-updated', refresh); window.removeEventListener('astonish:bot-files-refresh', scopedRefresh); controller.current?.abort() }
  }, [refresh, revision])
  return { artifacts, status, error, next, refresh, onOpen: () => { open.current = true; void load() }, onClose: () => { open.current = false; controller.current?.abort() }, retry: () => void load(), loadMore: () => { if (next && status === BotLibraryStatus.Ready) void load(next) } }
}
