import { useCallback, useState } from 'react'
import { Loader2, RotateCcw, ShieldCheck } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Switch } from '@/components/ui/switch'
import {
  getSessionPermissions, PermissionScope, PermissionSource, setSessionPermission,
  type PermissionScopeId, type SessionPermissions,
} from './localEngine'
import { READ_ONLY_TEXT } from './localTransport'

const SOURCE_TEXT: Record<string, string> = {
  [PermissionSource.Current]: 'Asking for each tool',
  [PermissionSource.Plan]: 'Granted from a plan approval',
  [PermissionSource.Session]: 'Granted for this session',
  [PermissionSource.CLI]: 'Auto-approve is on in the composer',
}

export interface SessionPermissionsButtonProps {
  repoId: string
  sessionId: string
  readOnly?: boolean
}

/** Header shield: shows and changes the session's permission grants. */
export default function SessionPermissionsButton({ repoId, sessionId, readOnly }: SessionPermissionsButtonProps) {
  const [open, setOpen] = useState(false)
  const [perms, setPerms] = useState<SessionPermissions | null>(null)
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    setLoadError(null)
    try {
      setPerms(await getSessionPermissions(repoId, sessionId))
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err))
    } finally {
      setLoading(false)
    }
  }, [repoId, sessionId])

  const change = async (scope: PermissionScopeId, allow: boolean) => {
    if (!perms) return
    const before = perms
    const key = scope === PermissionScope.AllFolders ? 'allFolders' : scope === PermissionScope.AllTools ? 'allTools' : 'planFullAccess'
    setPerms({ ...perms, [key]: allow })
    setActionError(null)
    try {
      setPerms(await setSessionPermission(repoId, sessionId, scope, allow))
    } catch (err) {
      setPerms(before)
      setActionError(err instanceof Error ? err.message : String(err))
    }
  }

  const locked = !!perms?.cliOverride
  return (
    <Popover open={open} onOpenChange={o => { setOpen(o); if (o) void load() }}>
      <PopoverTrigger asChild>
        <Button size="sm" variant="ghost" aria-label="Session permissions" title={readOnly ? READ_ONLY_TEXT : 'Session permissions'} disabled={readOnly}>
          <ShieldCheck className="size-3.5" aria-hidden />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-80 space-y-3 p-4">
        <h2 className="text-sm font-semibold text-foreground">Permissions for this session</h2>
        {loading && !perms && (
          <div className="flex items-center gap-2 text-xs text-muted-foreground"><Loader2 className="size-3.5 animate-spin" aria-hidden /> Loading…</div>
        )}
        {loadError && (
          <div role="alert" className="space-y-2 text-xs text-destructive">
            <p>{loadError}</p>
            <Button size="sm" variant="outline" onClick={() => { void load() }}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
          </div>
        )}
        {perms && (
          <div className="space-y-3">
            <label className="flex items-center justify-between gap-3 text-xs text-foreground">
              Access to all folders
              <Switch aria-label="Access to all folders" checked={perms.allFolders} disabled={locked}
                onCheckedChange={v => { void change(PermissionScope.AllFolders, v === true) }} />
            </label>
            <label className="flex items-center justify-between gap-3 text-xs text-foreground">
              Run all tools without asking
              <Switch aria-label="Run all tools without asking" checked={perms.allTools} disabled={locked}
                onCheckedChange={v => { void change(PermissionScope.AllTools, v === true) }} />
            </label>
            {perms.planFullAccess && (
              <div className="flex items-center justify-between gap-3 text-xs text-foreground">
                Plan full access
                <Button size="sm" variant="outline" disabled={locked} onClick={() => { void change(PermissionScope.PlanFullAccess, false) }}>Revoke</Button>
              </div>
            )}
            <p className="text-[11px] text-muted-foreground" data-testid="permission-source">{SOURCE_TEXT[perms.source] ?? perms.source}</p>
            {actionError && <p role="alert" className="text-[11px] text-destructive">{actionError}</p>}
          </div>
        )}
      </PopoverContent>
    </Popover>
  )
}
