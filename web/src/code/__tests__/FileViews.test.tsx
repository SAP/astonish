import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { diffFileNeedsRaw, parseUnifiedDiff, unquoteGitPath } from '../gitDiffParse'
import GitDiffView from '../GitDiffView'
import { highlightLines, languageFor } from '../codeHighlight'
import { fileLinkComponents, linkedWorkspaceFile, workspaceFileRef } from '../fileLinks'
import ReactMarkdown, { defaultUrlTransform } from 'react-markdown'
import { isFileLineHref, keepWorkspaceLinks } from '../fileKinds'

const DIFF = `diff --git a/src/app.ts b/src/app.ts
index 1111111..2222222 100644
--- a/src/app.ts
+++ b/src/app.ts
@@ -1,3 +1,4 @@ function main()
 const a = 1
-const b = 2
+const b = 3
+const c = 4
 export { a }
diff --git a/new.md b/new.md
new file mode 100644
--- /dev/null
+++ b/new.md
@@ -0,0 +1 @@
+# Title
\\ No newline at end of file
`

describe('parseUnifiedDiff', () => {
  it('splits files and hunks and numbers old and new lines', () => {
    const d = parseUnifiedDiff(DIFF)
    expect(d.files.map(f => [f.path, f.status, f.added, f.removed])).toEqual([['src/app.ts', 'modified', 2, 1], ['new.md', 'added', 1, 0]])
    const rows = d.files[0].hunks[0].rows
    expect(d.files[0].hunks[0].section).toBe('function main()')
    expect(rows.map(r => [r.kind, r.oldNo, r.newNo, r.text])).toEqual([
      ['context', 1, 1, 'const a = 1'], ['del', 2, undefined, 'const b = 2'], ['add', undefined, 2, 'const b = 3'],
      ['add', undefined, 3, 'const c = 4'], ['context', 3, 4, 'export { a }'],
    ])
    expect(d.files[1].hunks[0].rows[1]).toEqual({ kind: 'note', text: '\\ No newline at end of file' })
  })

  it('keeps a git show header and detects renames, deletions and binaries', () => {
    const d = parseUnifiedDiff('commit abc\nAuthor: A\n\n    msg\n\ndiff --git a/x b/y\nsimilarity index 90%\nrename from x\nrename to y\ndiff --git a/gone.txt b/gone.txt\ndeleted file mode 100644\n--- a/gone.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-bye\ndiff --git a/i.png b/i.png\nBinary files a/i.png and b/i.png differ\n')
    expect(d.preamble[0]).toBe('commit abc')
    expect(d.files.map(f => [f.path, f.status, f.binary])).toEqual([['y', 'renamed', false], ['gone.txt', 'deleted', false], ['i.png', 'modified', true]])
  })
})

describe('parseUnifiedDiff edge cases', () => {
  it('keeps mode-only changes and their mode metadata', () => {
    const d = parseUnifiedDiff('diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n')
    expect(d.files).toHaveLength(1)
    expect(d.files[0]).toMatchObject({ path: 'run.sh', oldMode: '100644', newMode: '100755', hunks: [] })
    expect(diffFileNeedsRaw(d.files[0])).toBe(false)
  })

  it('reads paths with spaces and C-quoted paths', () => {
    const spaced = parseUnifiedDiff('diff --git a/my file.txt b/my file.txt\nold mode 100644\nnew mode 100755\n')
    expect(spaced.files[0].path).toBe('my file.txt')
    const bin = parseUnifiedDiff('diff --git a/assets/big logo.png b/assets/big logo.png\nindex 1..2 100644\nBinary files a/assets/big logo.png and b/assets/big logo.png differ\n')
    expect(bin.files[0]).toMatchObject({ path: 'assets/big logo.png', binary: true })
    const quoted = parseUnifiedDiff('diff --git "a/caf\\303\\251 x.txt" "b/caf\\303\\251 x.txt"\n--- "a/caf\\303\\251 x.txt"\n+++ "b/caf\\303\\251 x.txt"\n@@ -1 +1 @@\n-a\n+b\n')
    expect(quoted.files[0].path).toBe('café x.txt')
    expect(unquoteGitPath('"tab\\there"')).toBe('tab\there')
    expect(unquoteGitPath('"emoji 😀 \\303\\251.txt"')).toBe('emoji 😀 é.txt')
  })

  it('falls back to the raw patch when the header cannot be parsed', () => {
    const d = parseUnifiedDiff('diff --git weird-header\nsomething git printed\n')
    expect(d.files[0].unparsed).toBe(true)
    expect(diffFileNeedsRaw(d.files[0])).toBe(true)
    expect(d.files[0].raw).toEqual(['diff --git weird-header', 'something git printed'])
  })
})

describe('GitDiffView', () => {
  it('renders each file with counts, gutters and colored rows', async () => {
    render(<GitDiffView diff={DIFF} />)
    const files = screen.getAllByTestId('git-diff-file')
    expect(files).toHaveLength(2)
    expect(files[0]).toHaveTextContent('src/app.ts')
    expect(files[0]).toHaveTextContent('+2')
    expect(files[0]).toHaveTextContent('−1')
    expect(files[1]).toHaveTextContent('added')
    const added = files[0].querySelectorAll('tr[data-diff="add"]')
    expect(added).toHaveLength(2)
    expect(added[0]).toHaveTextContent('2+const b = 3')
    // Collapsing a file hides its rows.
    await userEvent.click(within(files[1]).getByRole('button', { expanded: true }))
    expect(files[1].querySelector('table')).toBeNull()
  })

  it('highlights code by the file language', async () => {
    render(<GitDiffView diff={DIFF} />)
    await waitFor(() => expect(screen.getAllByTestId('git-diff-file')[0].querySelector('.tok-keyword')).not.toBeNull())
  })

  it('shows a mode change and a raw fallback', () => {
    const { unmount } = render(<GitDiffView diff={'diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n'} />)
    expect(screen.getByTestId('git-diff-mode')).toHaveTextContent('mode 100644 → 100755')
    expect(screen.getByTestId('git-diff-file')).toHaveTextContent('File mode changed; no content changes')
    unmount()
    render(<GitDiffView diff={'diff --git weird-header\nsomething git printed\n'} />)
    expect(screen.getByTestId('git-diff-raw')).toHaveTextContent('something git printed')
  })

  it('a rename across languages highlights each side with its own language', async () => {
    const diff = 'diff --git a/conf.txt b/conf.ts\nsimilarity index 80%\nrename from conf.txt\nrename to conf.ts\n--- a/conf.txt\n+++ b/conf.ts\n@@ -1 +1 @@\n-const a = 1\n+const a = 2\n'
    render(<GitDiffView diff={diff} />)
    const file = screen.getAllByTestId('git-diff-file')[0]
    await waitFor(() => expect(file.querySelector('tr[data-diff="add"] .tok-keyword')).not.toBeNull())
    expect(file.querySelector('tr[data-diff="del"] .tok-keyword')).toBeNull()
  })

  it('highlights old and new sides separately', async () => {
    // Removing a comment opener must not make the added code look commented out.
    const diff = 'diff --git a/a.js b/a.js\n--- a/a.js\n+++ b/a.js\n@@ -1,2 +1,2 @@\n-/* old\n+const x = 1\n const y = 2\n'
    render(<GitDiffView diff={diff} />)
    const added = screen.getAllByTestId('git-diff-file')[0].querySelector('tr[data-diff="add"]')!
    await waitFor(() => expect(added.querySelector('.tok-keyword')).not.toBeNull())
    expect(added.querySelector('.tok-comment')).toBeNull()
  })

  it('shows a non-diff text (an error) as is', () => {
    render(<GitDiffView diff="fatal: bad revision" />)
    expect(screen.getByTestId('git-diff')).toHaveTextContent('fatal: bad revision')
  })
})

describe('code highlighting', () => {
  it('finds languages by name and splits highlighted lines', async () => {
    expect(languageFor('src/main.go')?.name).toBe('Go')
    expect(languageFor('Dockerfile')).not.toBeNull()
    expect(languageFor('notes.unknownext')).toBeNull()
    const lines = await highlightLines('const x = "a"\nlet y', 'a.ts')
    expect(lines).toHaveLength(2)
    expect(lines[0].some(s => s.cls.includes('tok-keyword') && s.text === 'const')).toBe(true)
    expect(lines[0].some(s => s.cls.includes('tok-string'))).toBe(true)
  })
})

describe('workspace file links', () => {
  it('recognizes workspace paths, not URLs or words', () => {
    expect(workspaceFileRef('docs/coupon/requirements.md')).toBe('docs/coupon/requirements.md')
    expect(workspaceFileRef('/root/workspace/src/app.ts:12')).toBe('src/app.ts')
    expect(workspaceFileRef('requirements.md')).toBe('requirements.md')
    expect(workspaceFileRef('main.go')).toBe('main.go')
    expect(workspaceFileRef('main.go:12')).toBe('main.go')
    expect(workspaceFileRef('scripts/Makefile:12')).toBe('scripts/Makefile')
    expect(workspaceFileRef('Makefile:3')).toBe('Makefile')
    for (const bad of ['https://example.com/a.md', 'e.g.', 'v1.2', '/etc/passwd', '../x.md', 'two words.md', '#anchor', 'npm']) {
      expect(workspaceFileRef(bad)).toBeNull()
    }
  })

  it('resolves markdown link targets like inline paths', () => {
    expect(linkedWorkspaceFile('src/app.ts:12')).toEqual({ path: 'src/app.ts', explicit: false })
    expect(linkedWorkspaceFile('docs/req.md#acceptance-criteria')).toEqual({ path: 'docs/req.md', explicit: false })
    expect(linkedWorkspaceFile('docs/a%23b.md')).toEqual({ path: 'docs/a#b.md', explicit: false })
    expect(linkedWorkspaceFile('workspace:outputs/r.md?x=1')).toEqual({ path: 'outputs/r.md', explicit: true })
    expect(linkedWorkspaceFile('https://example.com/a.md')).toBeNull()
    expect(linkedWorkspaceFile('main.go:12')).toEqual({ path: 'main.go', explicit: false })
    expect(linkedWorkspaceFile('src/a.ts:3:1')).toEqual({ path: 'src/a.ts', explicit: false })
    expect(linkedWorkspaceFile('workspace:outputs/report.md%3A12')).toEqual({ path: 'outputs/report.md:12', explicit: true })
    expect(linkedWorkspaceFile('https://example.com:8080')).toBeNull()
    expect(linkedWorkspaceFile('scripts/Makefile:12')).toEqual({ path: 'scripts/Makefile', explicit: false })
    expect(linkedWorkspaceFile('Makefile:3:1')).toEqual({ path: 'Makefile', explicit: false })
    expect(linkedWorkspaceFile('main.go:12#details')).toEqual({ path: 'main.go', explicit: false })
    expect(linkedWorkspaceFile('workspace:scripts/Makefile:7')).toEqual({ path: 'scripts/Makefile', explicit: true })
    expect(linkedWorkspaceFile('my%20file.ts:4')).toEqual({ path: 'my file.ts', explicit: false })
  })

  it('a link with a line reference opens the file without it', async () => {
    const open = vi.fn()
    render(<ReactMarkdown components={fileLinkComponents({ onOpenFile: open })}>{'See [app](src/app.ts:12).'}</ReactMarkdown>)
    await userEvent.click(screen.getByText('app'))
    expect(open).toHaveBeenCalledWith('src/app.ts')
  })

  it('a root-level file:line link survives URL sanitizing and opens the file', async () => {
    const open = vi.fn()
    render(<ReactMarkdown components={fileLinkComponents({ onOpenFile: open })} urlTransform={u => keepWorkspaceLinks(u, defaultUrlTransform)}>
      {'See [main](main.go:12), [mk](scripts/Makefile:12), [det](main.go:12#details) and [bad](javascript:alert(1)).'}
    </ReactMarkdown>)
    await userEvent.click(screen.getByText('main'))
    expect(open).toHaveBeenCalledWith('main.go')
    await userEvent.click(screen.getByText('mk'))
    expect(open).toHaveBeenCalledWith('scripts/Makefile')
    open.mockClear()
    await userEvent.click(screen.getByText('det'))
    expect(open).toHaveBeenCalledWith('main.go')
    expect(screen.getByText('bad').getAttribute('href') ?? '').not.toContain('javascript')
    expect(isFileLineHref('main.go:12')).toBe(true)
    expect(isFileLineHref('main.go:12#details')).toBe(true)
    expect(isFileLineHref('scripts/Makefile:12')).toBe(true)
    for (const u of ['javascript:alert(1)', 'mailto:a@b.c', 'https://x.io:443', 'data:text/html,1', 'javascript:x.js:1', 'vbscript:a.go:1#x']) expect(isFileLineHref(u)).toBe(false)
  })

  it('makes links and inline paths open the file', async () => {
    const open = vi.fn()
    render(<ReactMarkdown components={fileLinkComponents({ onOpenFile: open })}>{'See [the spec](docs/x/requirements.md), `src/app.ts`, `main.go:12`, `npm test` and [site](https://example.com).'}</ReactMarkdown>)
    await userEvent.click(screen.getByText('the spec'))
    expect(open).toHaveBeenCalledWith('docs/x/requirements.md')
    await userEvent.click(screen.getByRole('button', { name: 'src/app.ts' }))
    expect(open).toHaveBeenCalledWith('src/app.ts')
    await userEvent.click(screen.getByRole('button', { name: 'main.go:12' }))
    expect(open).toHaveBeenCalledWith('main.go')
    expect(screen.queryByRole('button', { name: 'npm test' })).toBeNull()
    expect(screen.getByText('site')).toHaveAttribute('target', '_blank')
  })

  it('with both hooks, text files open and binary files are download cards', async () => {
    const open = vi.fn()
    const download = vi.fn().mockResolvedValue(undefined)
    render(<ReactMarkdown components={fileLinkComponents({ onOpenFile: open, download })}>{'[spec](docs/spec.md) and [bundle](outputs/site.zip)'}</ReactMarkdown>)
    await userEvent.click(screen.getByText('spec'))
    expect(open).toHaveBeenCalledWith('docs/spec.md')
    await userEvent.click(screen.getByRole('button', { name: 'Download site.zip' }))
    expect(download).toHaveBeenCalledWith('outputs/site.zip')
  })
})
