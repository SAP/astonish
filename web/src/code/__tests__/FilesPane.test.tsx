import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeFileListing } from '@/api/code'
import FilesPane from '../FilesPane'

const listing = {
  path: '',
  entries: [
    { name: 'outputs', path: 'outputs', dir: true, size: 0 },
    { name: 'bundle.zip', path: 'bundle.zip', dir: false, size: 2048 },
    { name: 'notes.md', path: 'notes.md', dir: false, size: 12 },
    { name: 'blob', path: 'blob', dir: false, size: 9 },
  ],
}

function setup(read: (id: string, path: string) => Promise<string>) {
  const list = vi.fn().mockResolvedValue(listing)
  const download = vi.fn().mockResolvedValue(undefined)
  render(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={read} download={download} />)
  return { list, download }
}

describe('FilesPane', () => {
  it('opening a known binary file downloads it instead of showing its bytes', async () => {
    const read = vi.fn()
    const { download } = setup(read)
    await userEvent.click(await screen.findByText('bundle.zip'))
    expect(download).toHaveBeenCalledWith('s1', 'bundle.zip')
    expect(read).not.toHaveBeenCalled()
  })

  it('every file row has a Download button', async () => {
    const { download } = setup(vi.fn())
    await userEvent.click(await screen.findByRole('button', { name: 'Download notes.md' }))
    expect(download).toHaveBeenCalledWith('s1', 'notes.md')
    expect(screen.queryByRole('button', { name: 'Download outputs' })).toBeNull()
  })

  it('a text file shows its content with a Download button in the header', async () => {
    const { download } = setup(vi.fn().mockResolvedValue('# Notes'))
    await userEvent.click(await screen.findByText('notes.md'))
    expect(await screen.findByRole('heading', { name: 'Notes' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Download notes.md' }))
    expect(download).toHaveBeenCalledWith('s1', 'notes.md')
  })

  it('a file the server reports as binary (415) shows a download card', async () => {
    const err = Object.assign(new Error('This file cannot be shown here; download it instead'), { status: 415 })
    const { download } = setup(vi.fn().mockRejectedValue(err))
    await userEvent.click(await screen.findByText('blob'))
    const card = await screen.findByTestId('files-binary')
    expect(card).toHaveTextContent("This file can't be shown here.")
    expect(card).not.toHaveTextContent('download it instead')
    await userEvent.click(screen.getAllByRole('button', { name: /Download/ }).find(b => b.textContent?.includes('Download'))!)
    expect(download).toHaveBeenCalledWith('s1', 'blob')
  })

  it('shows a download error', async () => {
    const list = vi.fn().mockResolvedValue(listing)
    const download = vi.fn().mockRejectedValue(new Error('file not found'))
    render(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={vi.fn()} download={download} />)
    await userEvent.click(await screen.findByText('bundle.zip'))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Could not download bundle.zip: file not found'))
  })

  it('a Markdown file renders formatted, with a Source toggle for the raw text', async () => {
    setup(vi.fn().mockResolvedValue('# Review\n\n| a | b |\n|---|---|\n| 1 | 2 |'))
    await userEvent.click(await screen.findByText('notes.md'))
    const md = await screen.findByTestId('file-markdown')
    expect(md.querySelector('h1')).toHaveTextContent('Review')
    expect(md.querySelector('table')).not.toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Source' }))
    expect(screen.getByTestId('file-raw')).toHaveTextContent('# Review')
    await userEvent.click(screen.getByRole('button', { name: 'Preview' }))
    expect(screen.getByTestId('file-markdown')).toBeInTheDocument()
  })

  it('a slower earlier read never shows its content under the current file', async () => {
    let resolveFirst: (v: string) => void = () => {}
    const read = vi.fn()
      .mockImplementationOnce(() => new Promise<string>(r => { resolveFirst = r }))
      .mockImplementationOnce(() => Promise.resolve('# Second'))
    const list = vi.fn().mockResolvedValue({ path: '', entries: [
      { name: 'a.md', path: 'a.md', dir: false, size: 1 },
      { name: 'b.md', path: 'b.md', dir: false, size: 1 },
    ] })
    const openA = { path: 'a.md', seq: 1 }
    const { rerender } = render(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={read} download={vi.fn()} openPath={openA} />)
    rerender(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={read} download={vi.fn()} openPath={{ path: 'b.md', seq: 2 }} />)
    expect(await screen.findByRole('heading', { name: 'Second' })).toBeInTheDocument()
    resolveFirst('# First')
    await new Promise(r => setTimeout(r, 20))
    expect(screen.getByTestId('files-path')).toHaveTextContent('workspace/b.md')
    expect(screen.queryByRole('heading', { name: 'First' })).toBeNull()
    expect(screen.getByRole('heading', { name: 'Second' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Download b.md' })).toBeInTheDocument()
  })

  it('Back after a direct link shows the parent folder, not a slower root listing', async () => {
    let resolveRoot: (v: CodeFileListing) => void = () => {}
    const list = vi.fn((_: string, path: string): Promise<CodeFileListing> => (path === ''
      ? new Promise<CodeFileListing>(r => { resolveRoot = r })
      : Promise.resolve({ path, entries: [{ name: 'req.md', path: 'docs/c/req.md', dir: false, size: 1 }, { name: 'ux.md', path: 'docs/c/ux.md', dir: false, size: 1 }] })))
    const read = vi.fn().mockResolvedValue('# Req')
    const { rerender } = render(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={read} download={vi.fn()} />)
    rerender(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={read} download={vi.fn()} openPath={{ path: 'docs/c/req.md', seq: 1 }} />)
    expect(await screen.findByRole('heading', { name: 'Req' })).toBeInTheDocument()
    resolveRoot({ path: '', entries: [{ name: 'root-only.txt', path: 'root-only.txt', dir: false, size: 1 }] })
    await new Promise(r => setTimeout(r, 20))
    await userEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(screen.getByTestId('files-path')).toHaveTextContent('workspace/docs/c')
    expect(await screen.findByText('ux.md')).toBeInTheDocument()
    expect(screen.queryByText('root-only.txt')).toBeNull()
  })

  it('while a folder loads, the previous folder\'s entries are not shown under its breadcrumb', async () => {
    let resolveSub: (v: CodeFileListing) => void = () => {}
    const list = vi.fn((_: string, path: string): Promise<CodeFileListing> => (path === ''
      ? Promise.resolve({ path: '', entries: [{ name: 'src', path: 'src', dir: true, size: 0 }, { name: 'root.txt', path: 'root.txt', dir: false, size: 1 }] })
      : new Promise<CodeFileListing>(r => { resolveSub = r })))
    render(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={vi.fn()} download={vi.fn()} />)
    await userEvent.click(await screen.findByText('src'))
    expect(screen.getByTestId('files-path')).toHaveTextContent('workspace/src')
    expect(screen.queryByText('root.txt')).toBeNull()
    expect(screen.getByLabelText('Loading files')).toBeInTheDocument()
    resolveSub({ path: 'src', entries: [{ name: 'app.ts', path: 'src/app.ts', dir: false, size: 1 }] })
    expect(await screen.findByText('app.ts')).toBeInTheDocument()
  })

  it('a refresh of the same folder keeps its entries while it reloads', async () => {
    let calls = 0
    let resolveSecond: (v: CodeFileListing) => void = () => {}
    const list = vi.fn((): Promise<CodeFileListing> => (++calls === 1
      ? Promise.resolve({ path: '', entries: [{ name: 'a.txt', path: 'a.txt', dir: false, size: 1 }] })
      : new Promise<CodeFileListing>(r => { resolveSecond = r })))
    render(<FilesPane sessionId="s1" visible refreshSignal={0} list={list} read={vi.fn()} download={vi.fn()} />)
    expect(await screen.findByText('a.txt')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Refresh files' }))
    expect(screen.getByText('a.txt')).toBeInTheDocument()
    resolveSecond({ path: '', entries: [{ name: 'b.txt', path: 'b.txt', dir: false, size: 1 }] })
    expect(await screen.findByText('b.txt')).toBeInTheDocument()
  })
})
