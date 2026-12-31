import { AppWindow, Bot, Code2, MessageSquare } from 'lucide-react'
import type { ComponentType } from 'react'

// The window's sections (decision D10 in docs/architecture/desktop-app.md):
// Code is local and always there; the platform sections are part of the same
// navigation and appear only while a platform is connected (or its sign-in
// expired, so the user can sign in again). Sections are listed only once they
// are built: Flows and Slides join here in later phases.

export const AppSection = {
  Code: 'code',
  Chat: 'chat',
  Apps: 'apps',
  Bots: 'bots',
} as const
export type AppSectionId = typeof AppSection[keyof typeof AppSection]

export interface AppSectionInfo {
  id: AppSectionId
  label: string
  icon: ComponentType<{ className?: string; 'aria-hidden'?: boolean }>
  /** Needs a platform sign-in (hidden while disconnected). */
  platform: boolean
}

export const APP_SECTIONS: readonly AppSectionInfo[] = [
  { id: AppSection.Code, label: 'Code', icon: Code2, platform: false },
  { id: AppSection.Chat, label: 'Chat', icon: MessageSquare, platform: true },
  { id: AppSection.Apps, label: 'Apps', icon: AppWindow, platform: true },
  { id: AppSection.Bots, label: 'Bots', icon: Bot, platform: true },
]

export function isAppSection(v: unknown): v is AppSectionId {
  return APP_SECTIONS.some(s => s.id === v)
}

/** The sections shown in the title bar: Code, plus the platform ones when signed in. */
export function visibleSections(platformSignedIn: boolean): AppSectionInfo[] {
  return APP_SECTIONS.filter(s => !s.platform || platformSignedIn)
}

/** ⌘1, ⌘2, … for the visible sections in order. */
export function sectionShortcut(index: number): string {
  return `⌘${index + 1}`
}
