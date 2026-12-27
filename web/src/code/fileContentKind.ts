/** How the Files viewer renders a text file. */
export type FileContentKind = 'markdown' | 'code' | 'text'

const CODE_EXTENSIONS: Record<string, string> = {
  js: 'javascript', mjs: 'javascript', cjs: 'javascript', jsx: 'javascript',
  ts: 'typescript', tsx: 'typescript', json: 'json', jsonl: 'json',
  py: 'python', go: 'go', rs: 'rust', java: 'java', kt: 'kotlin', c: 'c', h: 'c', cpp: 'cpp', hpp: 'cpp', cs: 'csharp',
  rb: 'ruby', php: 'php', swift: 'swift', sh: 'shell', bash: 'shell', zsh: 'shell',
  yaml: 'yaml', yml: 'yaml', toml: 'toml', xml: 'xml', html: 'html', htm: 'html', css: 'css', scss: 'scss', sql: 'sql',
  dockerfile: 'dockerfile', makefile: 'makefile',
}

function extensionOf(path: string): string {
  const name = (path.split('/').pop() ?? '').toLowerCase()
  if (name === 'dockerfile' || name === 'makefile') return name
  const dot = name.lastIndexOf('.')
  return dot > 0 ? name.slice(dot + 1) : ''
}

/** The viewer for a file: rendered Markdown, highlighted code, or plain text. */
export function fileContentKind(path: string): FileContentKind {
  const ext = extensionOf(path)
  if (ext === 'md' || ext === 'markdown' || ext === 'mdx') return 'markdown'
  return CODE_EXTENSIONS[ext] ? 'code' : 'text'
}

/** The language name of a code file (for the syntax highlighter). */
export function codeLanguage(path: string): string {
  return CODE_EXTENSIONS[extensionOf(path)] ?? ''
}
