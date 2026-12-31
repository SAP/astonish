// One way to save a file the user downloads (artifacts, reports, exports).
// The web uses file-saver (a browser download); the desktop app installs a
// handler that saves through its local engine, because its webview does not
// save blob downloads.

export type SaveFileHandler = (blob: Blob, fileName: string) => Promise<void>

let handler: SaveFileHandler | null = null

/** Install (or, with null, remove) the handler used by saveBlob. */
export function setSaveFileHandler(h: SaveFileHandler | null) {
  handler = h
}

export async function saveBlob(blob: Blob, fileName: string): Promise<void> {
  if (handler) {
    await handler(blob, fileName)
    return
  }
  const { saveAs } = await import('file-saver')
  saveAs(blob, fileName)
}
