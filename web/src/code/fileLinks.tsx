import type { ReactNode } from 'react'
import type { Components } from 'react-markdown'

import { markdownComponents } from '@/components/chat/markdownComponents'
import { languageFor } from './codeHighlight'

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

/** Markdown components that open workspace files named by links or inline code. */
export function fileLinkComponents(onOpenFile?: (path: string) => void): Partial<Components> {
  if (!onOpenFile) return markdownComponents
  const baseCode = markdownComponents.code
  return {
    ...markdownComponents,
    a({ href, children, ...props }) {
      const file = href ? workspaceFileRef(decodeURI(href)) : null
      if (file) {
        return (
          <a href={`#file:${file}`} onClick={e => { e.preventDefault(); onOpenFile(file) }} title={`Open ${file}`} data-file-link={file} {...props}>
            {children}
          </a>
        )
      }
      return <a href={href} target="_blank" rel="noopener noreferrer" {...props}>{children}</a>
    },
    code(props) {
      const { className, children } = props
      const text = String(children ?? '')
      const file = !className && !text.includes('\n') ? workspaceFileRef(text) : null
      if (file) {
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
