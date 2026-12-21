import { useEffect, useState } from 'react'

import { fetchGitHubConnections, type CodeGitHubConnections } from '@/api/code'
import { Label } from '@/components/ui/label'

export const ADD_GIT_HOST = '__add__'

export interface GitHostPickerProps {
  id: string
  /** Selected host (normalized web URL), '' for the server's default host, or ADD_GIT_HOST. */
  value: string
  onChange: (host: string) => void
  /** Bumped after a connection is added or removed. */
  refreshSignal?: number
}

/**
 * Chooses the GitHub server: the server's default host, every host the user
 * connected with a token, and "Add GitHub server…".
 */
export default function GitHostPicker({ id, value, onChange, refreshSignal = 0 }: GitHostPickerProps) {
  const [data, setData] = useState<CodeGitHubConnections | null>(null)

  useEffect(() => {
    let cancelled = false
    fetchGitHubConnections()
      .then(d => { if (!cancelled) setData(d) })
      .catch(() => { if (!cancelled) setData(null) })
    return () => { cancelled = true }
  }, [refreshSignal])

  if (!data) return null
  const hosts = [
    { host: data.defaultHost, label: data.defaultLabel },
    ...data.connections.filter(c => !c.default).map(c => ({ host: c.host, label: c.label })),
  ]
  const selected = value === ADD_GIT_HOST || hosts.some(h => h.host === value) ? value : data.defaultHost
  return (
    <div className="grid gap-1.5">
      <Label htmlFor={id}>GitHub server</Label>
      <select
        id={id}
        value={selected}
        onChange={e => onChange(e.target.value === data.defaultHost ? '' : e.target.value)}
        className="h-9 w-full rounded-md border border-input bg-transparent px-3 text-sm text-foreground shadow-xs outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      >
        {hosts.map(h => <option key={h.host} value={h.host}>{h.label}</option>)}
        <option value={ADD_GIT_HOST}>Add GitHub server…</option>
      </select>
    </div>
  )
}
