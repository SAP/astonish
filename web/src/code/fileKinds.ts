/** File extensions that cannot be shown as text: opening one downloads it. */
const BINARY_EXTENSIONS = new Set([
  'zip', 'gz', 'tgz', 'tar', 'bz2', 'xz', 'zst', '7z', 'rar', 'jar', 'war', 'whl', 'apk', 'dmg', 'iso',
  'pdf', 'png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico', 'tif', 'tiff', 'heic', 'avif', 'psd',
  'mp3', 'wav', 'ogg', 'flac', 'm4a', 'aac', 'mp4', 'mov', 'webm', 'mkv', 'avi', 'm4v',
  'doc', 'docx', 'xls', 'xlsx', 'ppt', 'pptx', 'odt', 'ods', 'odp', 'key', 'numbers', 'pages',
  'exe', 'dll', 'so', 'dylib', 'bin', 'o', 'a', 'class', 'pyc', 'wasm', 'deb', 'rpm',
  'woff', 'woff2', 'ttf', 'otf', 'eot',
  'sqlite', 'sqlite3', 'db', 'parquet', 'avro', 'orc', 'pkl', 'npy', 'npz', 'h5', 'onnx', 'pt',
])

/** Whether a workspace file is known to be binary from its name. */
export function isBinaryFileName(path: string): boolean {
  const name = path.split('/').pop() ?? ''
  const dot = name.lastIndexOf('.')
  if (dot <= 0) return false
  return BINARY_EXTENSIONS.has(name.slice(dot + 1).toLowerCase())
}

/** Link scheme the Bot uses for workspace files: [report.md](workspace:outputs/report.md). */
export const WORKSPACE_LINK_SCHEME = 'workspace:'

/**
 * Resolves a markdown link target to a workspace-relative file path, or null
 * when it is not a workspace file. Accepted: `workspace:rel/path`, absolute
 * paths inside the workspace, and bare relative paths (`outputs/a.pdf`).
 * Web links, anchors and other schemes stay ordinary links.
 */
export function workspaceFilePath(href: string | undefined, workspace = '/root/workspace'): string | null {
  if (!href) return null
  let p = href.trim()
  if (p.startsWith(WORKSPACE_LINK_SCHEME)) p = p.slice(WORKSPACE_LINK_SCHEME.length)
  else if (/^[a-z][a-z0-9+.-]*:/i.test(p) || p.startsWith('#') || p.startsWith('//') || p.startsWith('?')) return null
  try { p = decodeURIComponent(p) } catch { /* keep as written */ }
  const ws = workspace.replace(/\/+$/, '')
  if (p === ws || p.startsWith(ws + '/')) p = p.slice(ws.length)
  else if (p.startsWith('/')) {
    if (!href.trim().startsWith(WORKSPACE_LINK_SCHEME)) return null // outside the workspace
  }
  p = p.replace(/^\.?\/+/, '').replace(/\/+$/, '')
  if (!p || p.split('/').some(part => part === '' || part === '.' || part === '..')) return null
  return p
}

/** Well-known file names without an extension (Makefile, Dockerfile, …). */
export const EXTENSIONLESS_FILE_NAMES = ['Makefile', 'GNUmakefile', 'Dockerfile', 'Containerfile', 'Jenkinsfile', 'Procfile', 'Gemfile', 'README', 'LICENSE']

// One path segment as written in a raw (still percent-encoded) href: word
// characters and %XX escapes, never a literal colon or slash.
const RAW_SEG = '(?:[\\w@.+-]|%[0-9A-Fa-f]{2})+'
// A file name: name.ext or a well-known extensionless name.
const RAW_FILE = `(?:${RAW_SEG}\\.[A-Za-z][A-Za-z0-9]{0,9}|${EXTENSIONLESS_FILE_NAMES.join('|')})`
// `file:line[:col]` at the end of a path (after a slash, a scheme colon or the start).
const FILE_LINE_SUFFIX_RE = new RegExp(`(^|[/:])(${RAW_FILE}):\\d+(?::\\d+)?$`)
// A whole relative path ending in `file:line[:col]` (what a URL sanitizer
// would mistake for a "main.go:" scheme).
const RELATIVE_FILE_LINE_RE = new RegExp(`^(?:\\./)?(?:${RAW_SEG}/)*${RAW_FILE}:\\d+(?::\\d+)?$`)

/** The path portion of a raw href (before any query or fragment). */
export function hrefPathPortion(href: string): string {
  return href.trim().split(/[?#]/)[0]
}

/**
 * Removes a trailing `:line[:col]` that follows a file name in a raw path
 * (`main.go:12`, `scripts/Makefile:3:1`, `workspace:a.ts:9`). Only a literal
 * colon counts: an encoded `%3A` is part of the name.
 */
export function stripFileLineRef(rawPath: string): string {
  return rawPath.replace(FILE_LINE_SUFFIX_RE, '$1$2')
}

/**
 * Whether an href is a relative file reference with a line number
 * (`main.go:12`, `Makefile:3#target`): it looks like a URL scheme to URL
 * sanitizers but is not one. Narrow on purpose: only the path portion is
 * checked, and only relative word-character paths qualify.
 */
export function isFileLineHref(url: string): boolean {
  return RELATIVE_FILE_LINE_RE.test(hrefPathPortion(url))
}

/** react-markdown URL transform that keeps workspace: and file:line links (others: default). */
export function keepWorkspaceLinks(url: string, fallback: (url: string) => string): string {
  const u = url.trim()
  return u.startsWith(WORKSPACE_LINK_SCHEME) || isFileLineHref(u) ? url : fallback(url)
}
