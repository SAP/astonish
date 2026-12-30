import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'

vi.mock('@/api/code', async orig => ({ ...(await orig<typeof import('@/api/code')>()), listCodeProcessPacks: vi.fn().mockResolvedValue({ packs: [] }) }))

import type { AttachmentPayload } from '@/api/studioChat'
import CodeComposer from '../CodeComposer'
import { CodeMode } from '../codeModes'
import { MAX_PASTED_IMAGE_BYTES } from '../pastedImages'

function pasteEvent(files: File[]) {
  return {
    clipboardData: {
      items: files.map(f => ({ kind: 'file', type: f.type, getAsFile: () => f })),
      files,
    },
  }
}

function Harness({ onSubmit, withImages = true }: { onSubmit: (images: AttachmentPayload[]) => void; withImages?: boolean }) {
  const [value, setValue] = useState('')
  const [images, setImages] = useState<AttachmentPayload[]>([])
  return (
    <CodeComposer variant="docked" value={value} onChange={setValue} onSubmit={() => onSubmit(images)}
      mode={CodeMode.Normal} onModeChange={() => {}} autoApprove={false} onAutoApproveChange={() => {}}
      {...(withImages ? { images, onImagesChange: setImages } : {})} />
  )
}

describe('CodeComposer pasted images', () => {
  it('adds a pasted image as a removable thumbnail and sends an image-only message', async () => {
    const sent = vi.fn()
    render(<Harness onSubmit={sent} />)
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    expect(screen.getByRole('button', { name: 'Send' })).toBeDisabled()
    fireEvent.paste(box, pasteEvent([new File(['png-bytes'], 'shot.png', { type: 'image/png' })]))
    const img = await screen.findByRole('img', { name: 'image-1.png' })
    expect(img.getAttribute('src')).toMatch(/^data:image\/png;base64,/)
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(sent).toHaveBeenCalledWith([expect.objectContaining({ filename: 'image-1.png', mimeType: 'image/png', data: btoa('png-bytes') })])
    fireEvent.click(screen.getByRole('button', { name: 'Remove image-1.png' }))
    expect(screen.queryByRole('img', { name: 'image-1.png' })).toBeNull()
  })

  it('rejects oversize and unsupported images with a message', async () => {
    render(<Harness onSubmit={vi.fn()} />)
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    const big = new File([new Uint8Array(MAX_PASTED_IMAGE_BYTES + 1)], 'big.png', { type: 'image/png' })
    fireEvent.paste(box, pasteEvent([big]))
    expect(await screen.findByRole('alert')).toHaveTextContent(/larger than 5 MB/)
    fireEvent.paste(box, pasteEvent([new File(['x'], 'a.tiff', { type: 'image/tiff' })]))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent(/not supported/))
    expect(screen.queryAllByRole('img')).toHaveLength(0)
  })

  it('ignores image pastes when the host does not take images (Code Cloud)', () => {
    render(<Harness onSubmit={vi.fn()} withImages={false} />)
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    fireEvent.paste(box, pasteEvent([new File(['x'], 'a.png', { type: 'image/png' })]))
    expect(screen.queryByLabelText('Pasted images')).toBeNull()
  })
})
