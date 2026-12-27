import { afterEach, describe, expect, it, vi } from 'vitest'

import { botAttachmentMessage, uploadBotFile } from '../bots'

describe('Bot uploads', () => {
  afterEach(() => { vi.unstubAllGlobals() })

  it('posts the raw file to the Bot upload endpoint', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ name: 'a.zip', path: '/root/workspace/uploads/a.zip', relPath: 'uploads/a.zip', size: 2 }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    const file = new File(['PK'], 'a b.zip', { type: 'application/zip' })
    const res = await uploadBotFile('b1', file)
    expect(res.relPath).toBe('uploads/a.zip')
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/api/studio/bots/b1/files/upload?name=a+b.zip')
    expect(init.method).toBe('POST')
    expect(init.body).toBe(file)
    expect(new Headers(init.headers).get('Content-Type')).toBe('application/zip')
  })

  it('reports a server error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: 'too big' }), { status: 413 })))
    await expect(uploadBotFile('b1', new File(['x'], 'x.bin'), { extract: false })).rejects.toThrow('too big')
  })

  it('builds the Employee message with the file paths', () => {
    expect(botAttachmentMessage('hi', [])).toBe('hi')
    const msg = botAttachmentMessage('', [
      { name: 'x.zip', path: '/w/uploads/x.zip', relPath: 'uploads/x.zip', size: 1, extractError: 'bad zip' },
    ])
    expect(msg).toBe('Please take a look at the attached files.\n\nI attached a file. It is saved in your computer at:\n- /w/uploads/x.zip (zip kept packed: bad zip)')
  })

  it('names the Bot skills a zip installed', () => {
    const msg = botAttachmentMessage('use this', [
      { name: 'k.zip', path: '/w/uploads/k.zip', relPath: 'uploads/k.zip', size: 1, extractedTo: '/w/uploads/k', extractedFiles: 3, skills: ['skills/cinematic-explainer'] },
    ])
    expect(msg).toContain('(zip extracted to /w/uploads/k, 3 files); saved as the Bot\'s own skill (used instead of any platform skill with the same name): skills/cinematic-explainer')
  })

  it('says a zip with an existing skill did not replace it', () => {
    const msg = botAttachmentMessage('', [
      { name: 'k.zip', path: '/w/uploads/k.zip', relPath: 'uploads/k.zip', size: 1, extractedTo: '/w/uploads/k (2)', extractedFiles: 2,
        pendingSkills: [{ name: 'cinematic-explainer', path: '/w/uploads/k (2)/cinematic-explainer', relPath: 'uploads/k (2)/cinematic-explainer' }] },
    ])
    expect(msg).toContain('new version of your existing skill cinematic-explainer at /w/uploads/k (2)/cinematic-explainer — not installed (your skills/cinematic-explainer is unchanged)')
    expect(msg).not.toContain('saved as the Bot')
  })
})

describe('Bot file download', () => {
  afterEach(() => { vi.unstubAllGlobals() })

  it('fetches the download endpoint and saves the file under its name', async () => {
    const saveAs = vi.fn()
    vi.doMock('file-saver', () => ({ saveAs }))
    const fetchMock = vi.fn().mockResolvedValue(new Response(new Blob(['PK']), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    const { downloadBotFile } = await import('../bots')
    await downloadBotFile('b1', 'outputs/data set.zip')
    expect(fetchMock.mock.calls[0][0]).toBe('/api/studio/bots/b1/files/download?path=outputs%2Fdata+set.zip')
    expect(saveAs).toHaveBeenCalledWith(expect.any(Blob), 'data set.zip')
    vi.doUnmock('file-saver')
  })

  it('reports a server error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: 'file not found' }), { status: 404 })))
    const { downloadBotFile } = await import('../bots')
    await expect(downloadBotFile('b1', 'x.zip')).rejects.toThrow('file not found')
  })
})
