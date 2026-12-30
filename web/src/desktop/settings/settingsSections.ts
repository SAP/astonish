import { Bot, Braces, Globe, Info, Palette, Plug, ShieldCheck, Sparkles, type LucideIcon } from 'lucide-react'

export const SettingsSection = {
  Models: 'models',
  WebSearch: 'websearch',
  Mcp: 'mcp',
  Skills: 'skills',
  CodeIntel: 'codeintel',
  Permissions: 'permissions',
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
  { id: SettingsSection.WebSearch, label: 'Web search', icon: Globe },
  { id: SettingsSection.Mcp, label: 'MCP servers', icon: Plug },
  { id: SettingsSection.Skills, label: 'Skills', icon: Sparkles },
  { id: SettingsSection.CodeIntel, label: 'Code intelligence', icon: Braces },
  { id: SettingsSection.Permissions, label: 'Permissions', icon: ShieldCheck },
  { id: SettingsSection.Appearance, label: 'Appearance', icon: Palette },
  { id: SettingsSection.About, label: 'About', icon: Info },
]
