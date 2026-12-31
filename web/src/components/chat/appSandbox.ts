// Where the generative UI sandbox document is loaded from. The web serves it
// at /api/app-preview/sandbox-full on the same host; the desktop app's webview
// has no such route (its pages come from tauri://), so it points this at the
// local engine, which serves the same document.
const DEFAULT_APP_SANDBOX_URL = '/api/app-preview/sandbox-full'

let sandboxUrl = DEFAULT_APP_SANDBOX_URL

/** Override (or, with null, restore) the sandbox document URL. */
export function setAppSandboxUrl(url: string | null) {
  sandboxUrl = url || DEFAULT_APP_SANDBOX_URL
}

export function getAppSandboxUrl(): string {
  return sandboxUrl
}
