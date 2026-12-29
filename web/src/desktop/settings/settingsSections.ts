import { Bot, Info, Palette, type LucideIcon } from 'lucide-react'

export const SettingsSection = {
  Models: 'models',
  Appearance: 'appearance',
  About: 'about',
} as const
export type SettingsSectionId = typeof SettingsSection[keyof typeof SettingsSection]

export interface SettingsSectionInfo {
  id: SettingsSectionId
  label: string
  icon: LucideIcon
}

/** The sections in display order. */
export const SETTINGS_SECTIONS: SettingsSectionInfo[] = [
  { id: SettingsSection.Models, label: 'Models & providers', icon: Bot },
  { id: SettingsSection.Appearance, label: 'Appearance', icon: Palette },
  { id: SettingsSection.About, label: 'About', icon: Info },
]
