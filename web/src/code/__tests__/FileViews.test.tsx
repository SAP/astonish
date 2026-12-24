import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { parseUnifiedDiff } from '../gitDiffParse'
import GitDiffView from '../GitDiffView'
import FileViewer, { looksBinary } from '../FileViewer'
import { highlightLines, languageFor } from '../codeHighlight'
import { fileLinkComponents, workspaceFileRef } from '../fileLinks'
import ReactMarkdown from 'react-markdown'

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

describe('FileViewer', () => {
  it('renders markdown as a document with a Source toggle', async () => {
    render(<FileViewer path="docs/requirements.md" content={'# Requirements\n\n- one'} />)
    expect(screen.getByTestId('file-markdown').querySelector('h1')).toHaveTextContent('Requirements')
    await userEvent.click(screen.getByRole('tab', { name: /Source/ }))
    expect(screen.getByTestId('code-view')).toHaveTextContent('# Requirements')
    expect(screen.queryByTestId('file-markdown')).toBeNull()
    await userEvent.click(screen.getByRole('tab', { name: /Preview/ }))
    expect(screen.getByTestId('file-markdown')).toBeInTheDocument()
  })

  it('shows source code numbered and highlighted, and says when truncated', async () => {
    render(<FileViewer path="main.py" content={'def f():\n    return 1\n'} truncated />)
    const view = screen.getByTestId('code-view')
    expect(view).toHaveTextContent('1def f():')
    expect(screen.queryByRole('tab')).toBeNull()
    expect(screen.getByTestId('file-truncated')).toBeInTheDocument()
    await waitFor(() => expect(view.querySelector('.tok-keyword')).not.toBeNull())
  })

  it('does not render binary content', () => {
    expect(looksBinary('abc\u0000def')).toBe(true)
    render(<FileViewer path="a.bin" content={'PK\u0000\u0003'} />)
    expect(screen.getByText(/Binary file/)).toBeInTheDocument()
  })
})

describe('workspace file links', () => {
  it('recognizes workspace paths, not URLs or words', () => {
    expect(workspaceFileRef('docs/coupon/requirements.md')).toBe('docs/coupon/requirements.md')
    expect(workspaceFileRef('/root/workspace/src/app.ts:12')).toBe('src/app.ts')
    expect(workspaceFileRef('requirements.md')).toBe('requirements.md')
    expect(workspaceFileRef('main.go')).toBe('main.go')
    for (const bad of ['https://example.com/a.md', 'e.g.', 'v1.2', '/etc/passwd', '../x.md', 'two words.md', '#anchor', 'npm']) {
      expect(workspaceFileRef(bad)).toBeNull()
    }
  })

  it('makes links and inline paths open the file', async () => {
    const open = vi.fn()
    render(<ReactMarkdown components={fileLinkComponents(open)}>{'See [the spec](docs/x/requirements.md), `src/app.ts`, `npm test` and [site](https://example.com).'}</ReactMarkdown>)
    await userEvent.click(screen.getByText('the spec'))
    expect(open).toHaveBeenCalledWith('docs/x/requirements.md')
    await userEvent.click(screen.getByRole('button', { name: 'src/app.ts' }))
    expect(open).toHaveBeenCalledWith('src/app.ts')
    expect(screen.queryByRole('button', { name: 'npm test' })).toBeNull()
    expect(screen.getByText('site')).toHaveAttribute('target', '_blank')
  })
})
