import { Cloud, MessageSquarePlus } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { PlatformChatsStatus, type PlatformChatsStatusId } from './usePlatformChats'

export interface PlatformHomeProps {
  status: PlatformChatsStatusId
  host: string
  onNewChat: () => void
  onConnect: () => void
  onSignIn: () => void
}

/** The Platform area's main view when no chat is open. */
export default function PlatformHome({ status, host, onNewChat, onConnect, onSignIn }: PlatformHomeProps) {
  let body
  if (status === PlatformChatsStatus.Disconnected) {
    body = (
      <>
        <h1 className="text-lg font-semibold text-foreground">Connect to an Astonish platform</h1>
        <p className="max-w-md text-center text-sm text-muted-foreground">
          Chat with your platform's agents, and later use its flows, bots, apps and slides. Local Code sessions work without it.
        </p>
        <Button onClick={onConnect}><Cloud /> Connect to a platform</Button>
      </>
    )
  } else if (status === PlatformChatsStatus.Expired) {
    body = (
      <>
        <h1 className="text-lg font-semibold text-foreground">Signed out of {host}</h1>
        <p className="max-w-md text-center text-sm text-muted-foreground">Sign in again to continue your chats.</p>
        <Button onClick={onSignIn}>Sign in again</Button>
      </>
    )
  } else {
    body = (
      <>
        <h1 className="text-lg font-semibold text-foreground">Chat on {host}</h1>
        <p className="max-w-md text-center text-sm text-muted-foreground">Open a chat from the list, or start a new one.</p>
        <Button onClick={onNewChat}><MessageSquarePlus /> New chat</Button>
      </>
    )
  }
  return <div className="flex h-full flex-col items-center justify-center gap-4 px-8">{body}</div>
}
