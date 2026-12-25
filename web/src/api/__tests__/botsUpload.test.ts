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
    expect(msg).toBe('Please take a look at the attached files.\n\nI attached a file. It is saved in your computer at:\n- /w/uploads/x.zip (could not extract: bad zip)')
  })
})
