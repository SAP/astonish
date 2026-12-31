// Where the generative UI sandbox document is loaded from. The web serves it
// at /api/app-preview/sandbox-full on the same host; the desktop app's webview
// has no such route (its pages come from tauri://), so it installs a resolver
// that points at the local engine, which serves the same document. The URL is
// resolved per preview mount, so it follows an engine that restarted on a new
// port or started late.
export const DEFAULT_APP_SANDBOX_URL = '/api/app-preview/sandbox-full'

export type AppSandboxResolver = () => Promise<string>

const defaultResolver: AppSandboxResolver = () => Promise.resolve(DEFAULT_APP_SANDBOX_URL)

let resolver: AppSandboxResolver = defaultResolver

/** Override (or, with null, restore) how the sandbox document URL is resolved. */
export function setAppSandboxResolver(r: AppSandboxResolver | null) {
  resolver = r || defaultResolver
}

/** The current sandbox document URL; the default when the resolver fails. */
export async function resolveAppSandboxUrl(): Promise<string> {
  try {
    const url = await resolver()
    return url || DEFAULT_APP_SANDBOX_URL
  } catch (err) {
    console.warn('app sandbox: could not resolve the sandbox URL, using the default', err)
    return DEFAULT_APP_SANDBOX_URL
  }
}
