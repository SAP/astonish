import { describe, expect, it } from 'vitest'

import { toolFields, toolTitle, toolTitleText, toolView } from '../toolPresentation'

describe('toolTitle', () => {
  it.each([
    ['shell_command', { command: 'git status --short' }, 'past', 'Ran git status --short'],
    ['shell_command', { command: 'ls' }, 'running', 'Running ls'],
    ['shell_command', { command: 'ls' }, 'request', 'Run a command ls'],
    ['read_file', { path: 'pkg/api/code_git.go' }, 'past', 'Read pkg/api/code_git.go'],
    ['edit_file', { path: 'a.go' }, 'past', 'Edited a.go'],
    ['write_file', { path: 'b.go' }, 'request', 'Write a file b.go'],
    ['grep_search', { pattern: 'errCodeBranchNotFound' }, 'past', 'Searched for “errCodeBranchNotFound”'],
    ['web_fetch', { url: 'https://example.com' }, 'past', 'Fetched https://example.com'],
    ['find_files', { pattern: '*.go' }, 'past', 'Listed *.go'],
    ['browser_navigate', { url: 'http://localhost:9494' }, 'running', 'Opening http://localhost:9494'],
  ] as const)('%s %j (%s) → %s', (tool, args, tense, want) => {
    expect(toolTitleText(toolTitle(tool, args, tense))).toBe(want)
  })

  it('turns an unknown tool name into words, and asks to use it in an approval', () => {
    expect(toolTitleText(toolTitle('save_credential', { name: 'x' }, 'past'))).toBe('Save credential')
    expect(toolTitleText(toolTitle('save_credential', {}, 'request'))).toBe('Use save credential')
  })

  it('titles process_write as input to a process, not a command', () => {
    expect(toolTitleText(toolTitle('process_write', { session_id: 's', input: 'y\n' }, 'past'))).toBe('Sent input y')
    expect(toolView('process_write', { session_id: 's', input: 'y' }, 'ok').kind).toBe('fields')
  })

  it('collapses a long command to one line', () => {
    const t = toolTitle('shell_command', { command: `echo a\n${'x'.repeat(200)}` }, 'past')
    expect(t.detail).not.toContain('\n')
    expect(t.detail.length).toBeLessThanOrEqual(90)
    expect(t.mono).toBe(true)
  })
})

describe('toolView', () => {
  it('shows a command with its output and a non-zero exit code', () => {
    const v = toolView('shell_command', { command: 'make test', working_dir: '/repo' }, { exit_code: 2, stdout: 'FAIL x', stderr: 'boom' })
    expect(v).toEqual({ kind: 'command', command: 'make test', cwd: '/repo', output: 'FAIL x\nboom', exitCode: 2, running: false })
  })

  it('reads a JSON string result', () => {
    const v = toolView('shell_command', { command: 'ls' }, '{"exit_code":0,"stdout":"a\\nb"}')
    expect(v).toMatchObject({ kind: 'command', output: 'a\nb', exitCode: 0 })
  })

  it('shows a file read with its content and range', () => {
    expect(toolView('read_file', { path: 'a.go', offset: 10, limit: 20 }, { content: 'package a', range: 'lines 10-30' }))
      .toEqual({ kind: 'file', path: 'a.go', content: 'package a', range: 'lines 10-30' })
  })

  it('lists search matches', () => {
    const v = toolView('grep_search', { pattern: 'foo' }, { matches: [{ file: 'a.go', line_number: 3, content: 'foo()' }], total: 1, search_in: '/repo' })
    expect(v).toEqual({ kind: 'search', query: 'foo', where: '/repo', matches: [{ file: 'a.go', line: 3, text: 'foo()' }], total: 1 })
  })

  it('falls back to fields and pretty JSON for other tools', () => {
    const v = toolView('http_request', { url: 'https://x', method: 'GET' }, { status: 200 })
    expect(v.kind).toBe('fields')
    if (v.kind !== 'fields') return
    expect(v.fields.map(f => `${f.key}=${f.value}`)).toEqual(['url=https://x', 'method=GET'])
    expect(v.result).toBe('{\n  "status": 200\n}')
  })

  it('leaves the file body of write_file and edit_file to the diff preview', () => {
    const v = toolView('edit_file', { path: 'a.go', old_string: 'a', new_string: 'b' }, { diff: '-a\n+b' })
    expect(v.kind === 'fields' && v.fields.map(f => f.key)).toEqual(['path'])
  })

  it('toolFields marks long or multi-line values', () => {
    expect(toolFields({ a: 'short', b: 'x\ny', c: { n: 1 } }).map(f => [f.key, f.multiline])).toEqual([['a', false], ['b', true], ['c', true]])
  })
})
