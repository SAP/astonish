import { useState } from 'react'
import { ShieldCheck, TriangleAlert } from 'lucide-react'

import { Switch } from '@/components/ui/switch'
import { loadAutoApproveDefault, saveAutoApproveDefault } from '../desktopPrefs'

export const AUTO_APPROVE_WARNING = 'Tools then run on this Mac without asking, including shell commands and file edits.'

/** Settings → Permissions: the default auto-approve for new sessions. */
export default function PermissionsPane() {
  const [on, setOn] = useState(loadAutoApproveDefault)
  const toggle = (v: boolean) => {
    setOn(v)
    saveAutoApproveDefault(v)
  }
  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold text-foreground">Permissions</h2>
      <div className="space-y-2 rounded-xl border border-border bg-card p-3">
        <label className="flex items-center gap-3 text-sm">
          <Switch aria-label="Auto-approve tools in new sessions" checked={on} onCheckedChange={toggle} />
          <span className="text-foreground">Auto-approve tools in new sessions</span>
        </label>
        {on && (
          <p role="note" className="flex items-start gap-1.5 text-xs text-[color:var(--warning,#b45309)]">
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden /> {AUTO_APPROVE_WARNING}
          </p>
        )}
      </div>
      <p className="flex items-start gap-1.5 text-xs text-muted-foreground">
        <ShieldCheck className="mt-0.5 size-3.5 shrink-0" aria-hidden />
        Each session's own grants (access to all folders, running all tools, plan full access) are under the shield button in the session header, where they can also be revoked.
      </p>
    </div>
  )
}
