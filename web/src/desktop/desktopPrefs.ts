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
