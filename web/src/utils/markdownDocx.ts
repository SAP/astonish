import { unified } from 'unified'
import remarkParse from 'remark-parse'
import remarkGfm from 'remark-gfm'

/** Replace a file name's extension (or append one) with `ext` (e.g. ".docx"). */
export function withExtension(fileName: string, ext: string): string {
  return fileName.replace(/\.[^.]+$/, '') + ext
}

/**
 * Convert markdown to a DOCX Blob. Shared by every DOCX download so a library
 * change (such as @m2d/remark-docx 2.x switching its default output to
 * Uint8Array) only needs one fix.
 */
export async function markdownToDocxBlob(markdown: string): Promise<Blob> {
  const { remarkDocx } = await import('@m2d/remark-docx')
  const processor = unified().use(remarkParse).use(remarkGfm).use(remarkDocx, 'blob')
  const result = await processor.process(markdown)
  const blob = await result.result
  if (!(blob instanceof Blob)) {
    throw new Error('DOCX conversion did not produce a file')
  }
  return blob
}

/** Convert markdown to DOCX and save it as `<fileName without ext>.docx`. */
export async function downloadMarkdownAsDocx(markdown: string, fileName: string): Promise<void> {
  const blob = await markdownToDocxBlob(markdown)
  const { saveAs } = await import('file-saver')
  saveAs(blob, withExtension(fileName, '.docx'))
}
