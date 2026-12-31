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

const AREA_KEY = 'astonish-desktop-area'

/** The last open area of the window ('code' or 'platform'); null when unset. */
export function loadArea(): string | null {
  try {
    return window.localStorage.getItem(AREA_KEY)
  } catch {
    return null
  }
}

export function saveArea(area: string): void {
  try {
    window.localStorage.setItem(AREA_KEY, area)
  } catch {
    /* storage unavailable */
  }
}
