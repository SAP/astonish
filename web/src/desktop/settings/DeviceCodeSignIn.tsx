import { useCallback, useEffect, useRef, useState } from 'react'
import { Check, Copy, Loader2, LogIn, RotateCcw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import {
  AuthFlowStatus, cancelProviderAuth, DeviceAuthKind, providerAuthStatus, startProviderAuth,
  type DeviceAuthKindId, type ProviderAuthStart,
} from '../localSettings'

export const POLL_MS = 2000
export const EXPIRED_TEXT = 'The code expired. Try again.'

const SignInState = {
  Idle: 'idle',
  Starting: 'starting',
  Waiting: 'waiting',
  Failed: 'failed',
  Expired: 'expired',
  Cancelled: 'cancelled',
} as const
type SignInStateId = typeof SignInState[keyof typeof SignInState]

export interface DeviceCodeSignInProps {
  kind: DeviceAuthKindId
  /** Name of the provider the sign-in creates. */
  name: string
  onDone: (providerName: string) => void
  onCancel?: () => void
}

function serviceName(kind: DeviceAuthKindId): string {
  return kind === DeviceAuthKind.Copilot ? 'GitHub' : 'xAI'
}

/** Device-code sign-in: shows the code to enter in the browser and waits. */
export default function DeviceCodeSignIn({ kind, name, onDone, onCancel }: DeviceCodeSignInProps) {
  const [state, setState] = useState<SignInStateId>(SignInState.Idle)
  const [flow, setFlow] = useState<ProviderAuthStart | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [copied, setCopied] = useState<'code' | 'link' | null>(null)
  const flowRef = useRef<string | null>(null)
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone

  // Cancel a pending flow when leaving.
  useEffect(() => () => {
    if (flowRef.current) void cancelProviderAuth(flowRef.current).catch(() => {})
  }, [])

  useEffect(() => {
    if (state !== SignInState.Waiting || !flow) return
    let alive = true
    const tick = async () => {
      try {
        const st = await providerAuthStatus(flow.flowId)
        if (!alive) return
        if (st.status === AuthFlowStatus.Done) {
          flowRef.current = null
          onDoneRef.current(st.provider || name)
        } else if (st.status === AuthFlowStatus.Expired) {
          flowRef.current = null
          setState(SignInState.Expired)
        } else if (st.status === AuthFlowStatus.Failed) {
          flowRef.current = null
          setError(st.error || 'Sign-in failed.')
          setState(SignInState.Failed)
        } else if (st.status === AuthFlowStatus.Cancelled) {
          flowRef.current = null
          setState(SignInState.Cancelled)
        }
      } catch (err) {
        if (!alive) return
        setError(err instanceof Error ? err.message : String(err))
        setState(SignInState.Failed)
      }
    }
    const t = window.setInterval(() => { void tick() }, POLL_MS)
    return () => { alive = false; window.clearInterval(t) }
  }, [state, flow, name])

  const start = useCallback(async () => {
    setState(SignInState.Starting)
    setError(null)
    try {
      const f = await startProviderAuth(kind, name)
      flowRef.current = f.flowId
      setFlow(f)
      setState(SignInState.Waiting)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setState(SignInState.Failed)
    }
  }, [kind, name])

  const cancel = useCallback(() => {
    if (flowRef.current) void cancelProviderAuth(flowRef.current).catch(() => {})
    flowRef.current = null
    setState(SignInState.Cancelled)
    onCancel?.()
  }, [onCancel])

  const copy = (what: 'code' | 'link', text: string) => {
    void navigator.clipboard?.writeText(text).then(() => setCopied(what)).catch(() => {})
  }

  if (state === SignInState.Waiting && flow) {
    return (
      <div className="space-y-3 rounded-xl border border-border bg-card p-4">
        <p className="text-sm text-foreground">Enter this code on the {serviceName(kind)} page:</p>
        <div className="flex items-center gap-3">
          <code className="rounded-lg bg-muted px-3 py-2 font-mono text-2xl font-semibold tracking-widest text-foreground" data-testid="user-code">{flow.userCode}</code>
          <Button size="sm" variant="outline" onClick={() => copy('code', flow.userCode)}>
            {copied === 'code' ? <Check className="size-3.5" aria-hidden /> : <Copy className="size-3.5" aria-hidden />} Copy code
          </Button>
        </div>
        <div className="space-y-1 text-xs text-muted-foreground">
          {!flow.opened && <p>Open this link in your browser:</p>}
          <div className="flex items-center gap-2">
            <span className="select-all break-all font-mono text-foreground">{flow.verificationUrl}</span>
            <Button size="sm" variant="ghost" onClick={() => copy('link', flow.verificationUrl)}>
              {copied === 'link' ? <Check className="size-3.5" aria-hidden /> : <Copy className="size-3.5" aria-hidden />} Copy link
            </Button>
          </div>
        </div>
        <p className="flex items-center gap-2 text-xs text-muted-foreground"><Loader2 className="size-3.5 animate-spin" aria-hidden /> Waiting for you to approve…</p>
        <Button size="sm" variant="ghost" onClick={cancel}>Cancel</Button>
      </div>
    )
  }

  return (
    <div className="space-y-3">
      {state === SignInState.Expired && <p role="alert" className="text-sm text-destructive">{EXPIRED_TEXT}</p>}
      {state === SignInState.Failed && error && <p role="alert" className="text-sm text-destructive">{error}</p>}
      {state === SignInState.Cancelled && <p className="text-sm text-muted-foreground">Sign-in cancelled.</p>}
      <Button onClick={() => { void start() }} disabled={state === SignInState.Starting}>
        {state === SignInState.Starting ? <Loader2 className="size-4 animate-spin" aria-hidden />
          : state === SignInState.Idle ? <LogIn className="size-4" aria-hidden /> : <RotateCcw className="size-4" aria-hidden />}
        {state === SignInState.Idle || state === SignInState.Starting ? `Sign in with ${serviceName(kind)}` : 'Try again'}
      </Button>
    </div>
  )
}
