import { useEffect, useState } from 'react'

import { Button } from '@/components/ui/button'
import ModelCredentialBanner from '@/components/chat/ModelCredentialBanner'
import { platformChatModel, type PlatformChatModel } from './platformChats'

/**
 * The model of a platform chat in the chat toolbar, styled like Studio's
 * SessionModelPicker trigger. Read only: picking a model needs the platform's
 * provider and model lists, which are not under /api/studio and so not
 * reachable through the engine gateway yet (planned for P5b).
 */
export function PlatformModelBadge({ model }: { model: PlatformChatModel | null }) {
  if (!model) return null
  const label = model.pinnedProvider
    ? `${model.pinnedProvider}${model.pinnedModel ? '/' + model.pinnedModel : ''}`
    : 'default'
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      disabled
      className="h-7 gap-1 px-2 text-xs text-muted-foreground disabled:opacity-100"
      title={`Model: ${model.effectiveProvider}/${model.effectiveModel}${model.pinnedProvider ? ' (pinned)' : ''}. Changing the model from the app comes later.`}
    >
      Model: {label}
    </Button>
  )
}

/** Studio's banner when the chat's pinned model has no credentials. */
export function PlatformModelBanner({ model }: { model: PlatformChatModel | null }) {
  if (!model || !model.pinnedProvider || model.credentialsAvailable) return null
  return (
    <div className="px-3 pt-2">
      <ModelCredentialBanner
        pinnedProvider={model.pinnedProvider}
        pinnedModel={model.pinnedModel}
        effectiveProvider={model.effectiveProvider}
        effectiveModel={model.effectiveModel}
        onPickAnother={() => {}}
      />
    </div>
  )
}

/** Reads a chat's model; re-reads when `refreshKey` changes (after each turn). */
export function usePlatformChatModel(sessionId: string | null, refreshKey: unknown): PlatformChatModel | null {
  const [model, setModel] = useState<PlatformChatModel | null>(null)
  useEffect(() => {
    if (!sessionId) return
    let cancelled = false
    platformChatModel(sessionId)
      .then(m => { if (!cancelled) setModel(m) })
      .catch(() => { if (!cancelled) setModel(null) })
    return () => { cancelled = true }
  }, [sessionId, refreshKey])
  return sessionId ? model : null
}
