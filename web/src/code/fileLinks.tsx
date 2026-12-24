import type { ReactNode } from 'react'
import type { Components } from 'react-markdown'

import { markdownComponents } from '@/components/chat/markdownComponents'
import { languageFor } from './codeHighlight'
import { isBinaryFileName, WORKSPACE_LINK_SCHEME, workspaceFilePath } from './fileKinds'
import WorkspaceFileLink from './WorkspaceFileLink'

const WORKSPACE_PREFIXES = ['/root/workspace/', '/sandbox/workspace/', 'workspace/', './']

/**
 * The workspace-relative file a chat link or inline code names, or null.
 * Accepts relative paths (`docs/x/requirements.md`, `src/app.ts`) and paths
 * under the container workspace; URLs, anchors and bare words are not files.
 */
export function workspaceFileRef(raw: string): string | null {
  let p = raw.trim()
  if (!p || p.length > 300 || /\s/.test(p) || /^[a-z][a-z0-9+.-]*:/i.test(p) || p.startsWith('#') || p.startsWith('//')) return null
  p = p.replace(/[#?].*$/, '').replace(/:\d+(:\d+)?$/, '')
  for (const prefix of WORKSPACE_PREFIXES) {
    if (p.startsWith(prefix)) { p = p.slice(prefix.length); break }
  }
  if (!p || p.startsWith('/') || p.split('/').includes('..')) return null
  const name = p.split('/').pop() || ''
  if (!/^[\w@.+-]+\.[A-Za-z][A-Za-z0-9]{0,9}$/.test(name) && !/^(Makefile|Dockerfile|README|LICENSE)$/.test(name)) return null
  // A bare "name.ext" counts only for known document/source types (not "e.g." or "v1.2").
  if (!p.includes('/') && !/\.(md|markdown|txt)$/i.test(name) && !languageFor(name)) return null
  return p
}

/** What agent messages can do with the workspace files they name. */
export interface FileLinkOptions {
  /** Opens a text file in the Files tab (links and inline paths). */
  onOpenFile?: (path: string) => void
  /** Downloads a file: binary files, and every file when nothing opens them. */
  download?: (path: string) => Promise<void>
  /** Absolute workspace path inside the container (default /root/workspace). */
  workspace?: string
}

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
export function fileLinkComponents({ onOpenFile, download, workspace }: FileLinkOptions = {}): Partial<Components> {
  if (!onOpenFile && !download) return markdownComponents
  const baseCode = markdownComponents.code
  return {
    ...markdownComponents,
    a({ href, children, node: _node, ...props }) {
      const path = workspaceFilePath(href, workspace)
      const explicit = !!href && href.trim().startsWith(WORKSPACE_LINK_SCHEME)
      if (path && onOpenFile && !isBinaryFileName(path) && (explicit || workspaceFileRef(path))) {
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
