import type { AppSectionId } from './appSections'

// Desktop-only preferences kept in the webview's localStorage.

const AUTO_APPROVE_KEY = 'astonish-desktop-auto-approve-default'

/** Whether new sessions start with Auto-approve on (default off). */
export function loadAutoApproveDefault(): boolean {
  try {
    return window.localStorage.getItem(AUTO_APPROVE_KEY) === '1'
  } catch {
    return false
  }
}

export function saveAutoApproveDefault(value: boolean): void {
  try {
    window.localStorage.setItem(AUTO_APPROVE_KEY, value ? '1' : '0')
  } catch {
    /* storage unavailable */
  }
}

// The key keeps its first name ('area'): a value saved by an earlier build
// ('platform') is not a section id and falls back to Code.
const SECTION_KEY = 'astonish-desktop-area'

/** The last open window section (see appSections.ts); null when unset. */
export function loadSection(): string | null {
  try {
    return window.localStorage.getItem(SECTION_KEY)
  } catch {
    return null
  }
}

export function saveSection(section: AppSectionId): void {
  try {
    window.localStorage.setItem(SECTION_KEY, section)
  } catch {
    /* storage unavailable */
  }
}
