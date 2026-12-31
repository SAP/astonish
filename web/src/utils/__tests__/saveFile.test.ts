import { afterEach, describe, expect, it, vi } from 'vitest'

const saveAs = vi.fn()
vi.mock('file-saver', () => ({ saveAs: (...args: unknown[]) => saveAs(...args) }))

import { saveBlob, setSaveFileHandler } from '../saveFile'

describe('saveBlob', () => {
  afterEach(() => {
    setSaveFileHandler(null)
    saveAs.mockReset()
  })

  it('uses file-saver by default', async () => {
    const blob = new Blob(['x'])
    await saveBlob(blob, 'a.txt')
    expect(saveAs).toHaveBeenCalledWith(blob, 'a.txt')
  })

  it('uses an installed handler instead', async () => {
    const h = vi.fn().mockResolvedValue(undefined)
    setSaveFileHandler(h)
    const blob = new Blob(['y'])
    await saveBlob(blob, 'b.pdf')
    expect(h).toHaveBeenCalledWith(blob, 'b.pdf')
    expect(saveAs).not.toHaveBeenCalled()
  })

  it('propagates handler failures', async () => {
    setSaveFileHandler(() => Promise.reject(new Error('disk full')))
    await expect(saveBlob(new Blob(['z']), 'c')).rejects.toThrow('disk full')
  })
})
