import type { CodePort } from '@/api/code'

/**
 * Where the Preview pane loads an app from. `src` is the iframe address and
 * `external` the address "Open in new tab" opens.
 */
export interface PreviewSource {
  src: string
  external: string
}

/**
 * Resolves a Code Cloud preview. The web needs none (the pane loads the
 * port's token URL on the same preview host); the desktop app installs one
 * that asks its local engine for a loopback preview address.
 */
export type CodePreviewResolver = (sessionId: string, port: CodePort) => Promise<PreviewSource>

let previewResolver: CodePreviewResolver | null = null

/** Install (or, with null, remove) the preview resolver. */
export function setCodePreviewResolver(r: CodePreviewResolver | null): void {
  previewResolver = r
}

/** The installed preview resolver, or null for the web default. */
export function getCodePreviewResolver(): CodePreviewResolver | null {
  return previewResolver
}
