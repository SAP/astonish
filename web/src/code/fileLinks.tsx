import type { ReactNode } from 'react'
import type { Components } from 'react-markdown'

import { markdownComponents } from '@/components/chat/markdownComponents'
import { languageFor } from './codeHighlight'
import { EXTENSIONLESS_FILE_NAMES, hrefPathPortion, isBinaryFileName, stripFileLineRef, WORKSPACE_LINK_SCHEME, workspaceFilePath } from './fileKinds'
import WorkspaceFileLink from './WorkspaceFileLink'

const WORKSPACE_PREFIXES = ['/root/workspace/', '/sandbox/workspace/', 'workspace/', './']

/** Whether a workspace-relative path names a file worth opening (a document or known source type). */
function openablePath(p: string): boolean {
  if (!p || p.startsWith('/') || p.split('/').includes('..')) return false
  const name = p.split('/').pop() || ''
  if (!/^[^/]+\.[A-Za-z][A-Za-z0-9]{0,9}$/.test(name) && !EXTENSIONLESS_FILE_NAMES.includes(name)) return false
  // A bare "name.ext" counts only for known document/source types (not "e.g." or "v1.2").
  return p.includes('/') || EXTENSIONLESS_FILE_NAMES.includes(name) || /\.(md|markdown|txt)$/i.test(name) || !!languageFor(name)
}

/**
 * The workspace-relative file inline code names, or null. Accepts relative
 * paths (`docs/x/requirements.md`, `src/app.ts:12`) and paths under the
 * container workspace; URLs, anchors and bare words are not files.
 */
export function workspaceFileRef(raw: string): string | null {
  // The line reference goes first: `main.go:12` is a file and line, not a
  // "main.go:" scheme.
  let p = stripFileLineRef(hrefPathPortion(raw))
  if (!p || raw.trim().length > 300 || /\s/.test(raw.trim()) || /^[a-z][a-z0-9+.-]*:/i.test(p) || raw.trim().startsWith('#') || p.startsWith('//')) return null
  for (const prefix of WORKSPACE_PREFIXES) {
    if (p.startsWith(prefix)) { p = p.slice(prefix.length); break }
  }
  return /^[\w@.+/-]+$/.test(p) && openablePath(p) ? p : null
}

/**
 * The workspace file a markdown link targets: the query and fragment are cut
 * from the raw href first (so an encoded `%23` stays part of the name), the
 * rest is decoded and resolved against the workspace, and a trailing line
 * reference is dropped. `explicit` is true for `workspace:` links.
 */
export function linkedWorkspaceFile(href: string | undefined, workspace?: string): { path: string; explicit: boolean } | null {
  const raw = href?.trim() ?? ''
  if (!raw) return null
  // The line reference is cut from the raw (still encoded) href, before the
  // scheme check: `main.go:12` is a file and line, not a "main.go:" URL, and
  // an encoded literal colon (`report.md%3A12`) stays part of the name.
  const path = workspaceFilePath(stripFileLineRef(hrefPathPortion(raw)), workspace)
  return path ? { path, explicit: raw.startsWith(WORKSPACE_LINK_SCHEME) } : null
}

/** What agent messages can do with the workspace files they name. */
export interface FileLinkOptions {
  /** Opens a text file in the Files tab (links and inline paths). */
  onOpenFile?: (path: string) => void
  /** Downloads a file: binary files, and every file when nothing opens them. */
  download?: (path: string) => Promise<void>
  /** Absolute workspace path inside the container (default /root/workspace). */
  workspace?: string
  /** Opens the full Delivery Dossier (the chat summary's `#dossier` link). */
  onOpenDossier?: () => void
}

/** The chat summary's link to the full Delivery Dossier (process.DossierChatLink). */
export const DOSSIER_LINK = '#dossier'

function plainLabel(children: ReactNode): string | undefined {
  if (typeof children === 'string') return children
  if (Array.isArray(children) && children.every(c => typeof c === 'string')) return children.join('')
  return undefined
}

/**
 * Markdown components for agent messages. A link to a workspace file opens it
 * (text files, when onOpenFile is set) or renders as a download card (binary
 * files, or any file when only download is set); inline code naming a file
 * opens it. Other links open in a new tab.
 */
export function fileLinkComponents({ onOpenFile, download, workspace, onOpenDossier }: FileLinkOptions = {}): Partial<Components> {
  if (!onOpenFile && !download && !onOpenDossier) return markdownComponents
  const baseCode = markdownComponents.code
  return {
    ...markdownComponents,
    a({ href, children, node: _node, ...props }) {
      if (href === DOSSIER_LINK) {
        return onOpenDossier
          ? <a href={DOSSIER_LINK} onClick={e => { e.preventDefault(); onOpenDossier() }} data-dossier-link {...props}>{children}</a>
          : <span {...props}>{children}</span>
      }
      const linked = linkedWorkspaceFile(href, workspace)
      const path = linked?.path
      if (linked && path && onOpenFile && !isBinaryFileName(path) && (linked.explicit || openablePath(path))) {
        return (
          <a href={`#file:${path}`} onClick={e => { e.preventDefault(); onOpenFile(path) }} title={`Open ${path}`} data-file-link={path} {...props}>
            {children}
          </a>
        )
      }
      if (path && download) return <WorkspaceFileLink path={path} label={plainLabel(children)} download={download} />
      return <a href={href} target="_blank" rel="noopener noreferrer" {...props}>{children}</a>
    },
    code(props) {
      const { className, children } = props
      const text = String(children ?? '')
      const file = onOpenFile && !className && !text.includes('\n') ? workspaceFileRef(text) : null
      if (file && onOpenFile && !isBinaryFileName(file)) {
        return (
          <button type="button" onClick={() => onOpenFile(file)} title={`Open ${file}`} data-file-link={file}
            className="cursor-pointer rounded font-mono text-[0.9em] text-primary underline decoration-dotted underline-offset-2 hover:decoration-solid">
            {text}
          </button>
        )
      }
      return typeof baseCode === 'function' ? (baseCode as (p: typeof props) => ReactNode)(props) : <code className={className}>{children}</code>
    },
  }
}
