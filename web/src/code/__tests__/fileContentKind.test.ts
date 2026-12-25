import { describe, expect, it } from 'vitest'

import { codeLanguage, fileContentKind } from '../fileContentKind'

describe('fileContentKind', () => {
  it('picks the viewer from the file name', () => {
    expect(fileContentKind('outputs/gpt-ada/review.md')).toBe('markdown')
    expect(fileContentKind('a/b.MARKDOWN')).toBe('markdown')
    expect(fileContentKind('outputs/x.narration-qc.json')).toBe('code')
    expect(fileContentKind('scripts/validate.py')).toBe('code')
    expect(fileContentKind('Dockerfile')).toBe('code')
    expect(fileContentKind('outputs/gpt-ada.narration.txt')).toBe('text')
    expect(fileContentKind('README')).toBe('text')
  })
  it('names the language for highlighting', () => {
    expect(codeLanguage('a.py')).toBe('python')
    expect(codeLanguage('a.tsx')).toBe('typescript')
    expect(codeLanguage('notes.txt')).toBe('')
  })
})
