import { useCallback, useEffect, useRef, useState } from 'react'
import { Loader2, RefreshCw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import CliInstallBanner from './CliInstallBanner'
import DesktopHome from './DesktopHome'
import RepositoriesSidebar from './RepositoriesSidebar'
import {
  addRepository, engineLogs, fetchConfigSummary, fetchHealth, getEngineInfo, isEngineLost, listRepositories,
  onEngineTerminated, pickFolder, removeRepository, resetEngineInfo, restartEngine,
  type ConfigSummary, type Repository,
} from './localEngine'

export const EngineStatus = {
  Connecting: 'connecting',
  Ready: 'ready',
  Failed: 'failed',
} as const
export type EngineStatusId = typeof EngineStatus[keyof typeof EngineStatus]

const NOTICE_MS = 3000

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export default function DesktopApp() {
  const [status, setStatus] = useState<EngineStatusId>(EngineStatus.Connecting)
  const [failure, setFailure] = useState<string>('')
  const [logs, setLogs] = useState<string[]>([])
  const [repositories, setRepositories] = useState<Repository[]>([])
  const [loadingRepos, setLoadingRepos] = useState(true)
  const [config, setConfig] = useState<ConfigSummary | null>(null)
  const [configError, setConfigError] = useState<string | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [listError, setListError] = useState<string | null>(null)
  const noticeTimer = useRef<number | undefined>(undefined)
  const [attempt, setAttempt] = useState(0)

  const showNotice = useCallback((text: string) => {
    setNotice(text)
    window.clearTimeout(noticeTimer.current)
    noticeTimer.current = window.setTimeout(() => setNotice(null), NOTICE_MS)
  }, [])
  useEffect(() => () => window.clearTimeout(noticeTimer.current), [])

  // The engine died after it was ready (Tauri event or a network failure):
  // forget the cached URL/token and show the failure screen with Retry.
  const engineLost = useCallback(async (reason: string) => {
    resetEngineInfo()
    setFailure(reason)
    setLogs(await engineLogs())
    setStatus(EngineStatus.Failed)
  }, [])

  useEffect(() => {
    let unlisten: (() => void) | undefined
    let disposed = false
    onEngineTerminated(reason => { void engineLost(reason) })
      .then(fn => { if (disposed) fn(); else unlisten = fn })
      .catch(() => {})
    return () => { disposed = true; unlisten?.() }
  }, [engineLost])

  // Server answers become inline errors; an unreachable engine is a failure.
  const handleError = useCallback((err: unknown) => {
    if (isEngineLost(err)) {
      void engineLost('The local engine stopped responding.')
      return
    }
    setListError(message(err))
  }, [engineLost])

  const reload = useCallback(async () => {
    setLoadingRepos(true)
    try {
      const list = await listRepositories()
      setRepositories(list)
      setListError(null)
      setSelectedId(prev => (prev && list.some(r => r.id === prev) ? prev : list[0]?.id ?? null))
    } catch (err) {
      handleError(err)
    } finally {
      setLoadingRepos(false)
    }
  }, [handleError])

  useEffect(() => {
    let cancelled = false
    setStatus(EngineStatus.Connecting)
    ;(async () => {
      try {
        await getEngineInfo()
        await fetchHealth()
        if (cancelled) return
        setStatus(EngineStatus.Ready)
        setConfig(null)
        setConfigError(null)
        fetchConfigSummary()
          .then(c => { if (!cancelled) setConfig(c) })
          .catch(err => { if (!cancelled) setConfigError(message(err)) })
        void reload()
      } catch (err) {
        if (cancelled) return
        setFailure(message(err))
        setLogs(await engineLogs())
        setStatus(EngineStatus.Failed)
      }
    })()
    return () => { cancelled = true }
  }, [attempt, reload])

  const retry = useCallback(async () => {
    setStatus(EngineStatus.Connecting)
    try {
      await restartEngine()
    } catch {
      /* the next connect attempt reports the failure */
    }
    setAttempt(a => a + 1)
  }, [])

  const add = useCallback(async () => {
    setListError(null)
    let path: string | null
    try {
      path = await pickFolder()
    } catch (err) {
      setListError(message(err))
      return
    }
    if (!path) return
    try {
      const result = await addRepository(path)
      if (result.status === 'duplicate') showNotice('Already added')
      await reload()
      setSelectedId(result.repository.id)
    } catch (err) {
      handleError(err)
    }
  }, [reload, showNotice, handleError])

  const remove = useCallback(async (id: string) => {
    try {
      await removeRepository(id)
      await reload()
    } catch (err) {
      handleError(err)
    }
  }, [reload, handleError])

  if (status === EngineStatus.Connecting) {
    return (
      <div className="flex h-screen items-center justify-center gap-3 bg-background text-sm text-muted-foreground">
        <Loader2 className="size-5 animate-spin text-primary" aria-hidden /> Starting local engine…
      </div>
    )
  }

  if (status === EngineStatus.Failed) {
    return (
      <div className="flex h-screen flex-col items-center justify-center gap-4 bg-background px-8">
        <h1 className="text-lg font-semibold text-foreground">Local engine failed to start</h1>
        <p className="max-w-xl text-center text-sm text-muted-foreground">{failure}</p>
        {logs.length > 0 && (
          <pre className="max-h-64 w-full max-w-3xl overflow-auto rounded-md border border-border bg-card p-3 text-xs text-muted-foreground">
            {logs.join('\n')}
          </pre>
        )}
        <Button onClick={retry}><RefreshCw /> Retry</Button>
      </div>
    )
  }

  const selected = repositories.find(r => r.id === selectedId) ?? null
  return (
    <div className="flex h-screen bg-background text-foreground">
      <RepositoriesSidebar
        repositories={repositories}
        loading={loadingRepos}
        selectedId={selectedId}
        notice={notice}
        error={listError}
        config={config}
        configError={configError}
        onSelect={setSelectedId}
        onAdd={add}
        onRemove={remove}
      />
      <main className="flex min-w-0 flex-1 flex-col">
        <CliInstallBanner />
        <div className="min-h-0 flex-1">
          <DesktopHome repositories={repositories} loading={loadingRepos} selected={selected} onAdd={add} />
        </div>
      </main>
    </div>
  )
}
