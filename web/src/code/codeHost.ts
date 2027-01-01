/**
 * Which Code Cloud panes the host can show. The web enables everything; the
 * desktop app turns off panes that still need the browser (Terminal, Preview,
 * Computer) and credential screens, and shows "Open in browser" instead.
 * The host is set once at startup, before the Code UI renders.
 */
export interface CodeHost {
  /** Terminal tab (a WebSocket to the session container). */
  terminal: boolean
  /** Preview tab (preview host and cookie). */
  preview: boolean
  /** Computer tab (VNC view of the session browser). */
  computer: boolean
  /** GitHub sign-in, token connect/disconnect and secret values. */
  credentials: boolean
  /** The browser address of a web route (e.g. "/code/s/abc"); undefined when unknown. */
  browserUrl: (route: string) => string | undefined
  /** Opens a URL outside the app (desktop); the link opens normally when unset. */
  openExternal?: (url: string) => void
}

function webBrowserUrl(route: string): string | undefined {
  if (typeof window === 'undefined') return undefined
  const path = route.startsWith('/') ? route : `/${route}`
  return `${window.location.origin}${window.location.pathname}#${path}`
}

export const WEB_CODE_HOST: CodeHost = {
  terminal: true,
  preview: true,
  computer: true,
  credentials: true,
  browserUrl: webBrowserUrl,
}

let host: CodeHost = WEB_CODE_HOST

/** Replaces the host (desktop startup). Unset fields keep the web default. */
export function setCodeHost(next: Partial<CodeHost>): void {
  host = { ...WEB_CODE_HOST, ...next }
}

export function getCodeHost(): CodeHost {
  return host
}

/** Restores the web default (tests). */
export function resetCodeHost(): void {
  host = WEB_CODE_HOST
}

/** The current host. A plain getter: the host never changes after startup. */
export function useCodeHost(): CodeHost {
  return host
}
