// Studio chats on the signed-in platform, reached through the engine gateway
// (Desktop P4c). The chat itself is Studio's own StudioChat, whose API calls
// go through desktopStudioFetch (studioRouter.ts); this module keeps the
// list and delete calls the Chat section's sidebar uses. No platform token
// ever reaches this code.
import { remoteFetch, remoteJSON } from './remotePlatform'

/** Session app name of Studio chats (the server's default chat app). */
export const PLATFORM_CHAT_APP = 'astonish'

/** One Studio chat in the platform's list. */
export interface PlatformChat {
  id: string
  title: string
  createdAt: string
  updatedAt: string
  messageCount: number
}

const enc = encodeURIComponent

function str(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

/** The user's Studio chats, most recent first (the platform's order). */
export async function listPlatformChats(): Promise<PlatformChat[]> {
  const data = await remoteJSON<unknown>('sessions')
  if (!Array.isArray(data)) return []
  return data
    .filter((item): item is Record<string, unknown> => !!item && typeof item === 'object' && typeof (item as { id?: unknown }).id === 'string')
    .map(item => ({
      id: item.id as string,
      title: str(item.title),
      createdAt: str(item.createdAt),
      updatedAt: str(item.updatedAt),
      messageCount: typeof item.messageCount === 'number' ? item.messageCount : 0,
    }))
}

export async function deletePlatformChat(id: string): Promise<void> {
  await remoteFetch(`sessions/${enc(id)}`, { method: 'DELETE' })
}
