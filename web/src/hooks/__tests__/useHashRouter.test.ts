import { describe, it, expect } from 'vitest'
import { buildPath, parseHash } from '../../hooks/useHashRouter'

// Note: parseHash is not exported, but we can test it indirectly through the hook
// or test buildPath which is the exported function

describe('buildPath', () => {
  it('builds agent path', () => {
    expect(buildPath('agent', { agentName: 'my-agent' })).toBe('/agent/my-agent')
  })

  it('encodes special characters in agent name', () => {
    expect(buildPath('agent', { agentName: 'hello world' })).toBe('/agent/hello%20world')
  })

  it('builds settings path with default section', () => {
    expect(buildPath('settings')).toBe('/settings/chat')
  })

  it('builds settings path with specific section', () => {
    expect(buildPath('settings', { section: 'credentials' })).toBe('/settings/credentials')
  })

  it('builds chat path without session', () => {
    expect(buildPath('chat')).toBe('/chat')
  })

  it('builds chat path with session', () => {
    expect(buildPath('chat', { sessionId: 'abc-123' })).toBe('/chat/abc-123')
  })

  it('builds canvas path', () => {
    expect(buildPath('canvas')).toBe('/canvas')
  })

  it('builds fleet path', () => {
    expect(buildPath('fleet')).toBe('/fleet')
  })

  it('builds fleet path with subview and key', () => {
    expect(buildPath('fleet', { subView: 'session', subKey: 's1' })).toBe('/fleet/session/s1')
  })

  it('builds drill path', () => {
    expect(buildPath('drill')).toBe('/drill')
  })

  it('builds drill path with suite', () => {
    expect(buildPath('drill', { subView: 'suite', subKey: 'my-suite' })).toBe('/drill/suite/my-suite')
  })

  it('builds drill path with drill detail', () => {
    expect(buildPath('drill', { subView: 'drill', subKey: 'suite1', subKey2: 'drill1' }))
      .toBe('/drill/drill/suite1/drill1')
  })

  it('defaults to /chat for unknown view', () => {
    expect(buildPath('unknown')).toBe('/chat')
  })

  it('builds slides path', () => {
    expect(buildPath('slides')).toBe('/slides')
  })

  it('builds slides path with deck slug', () => {
    expect(buildPath('slides', { subKey: 'my-deck' })).toBe('/slides/my-deck')
  })

  it('encodes special characters in slides deck slug', () => {
    expect(buildPath('slides', { subKey: 'q3 review' })).toBe('/slides/q3%20review')
  })
})

describe('parseHash', () => {
  it('parses #/slides to slides view with empty deckSlug', () => {
    expect(parseHash('#/slides')).toEqual({ view: 'slides', params: { deckSlug: '' } })
  })

  it('parses #/slides/my-deck to slides view with deckSlug', () => {
    expect(parseHash('#/slides/my-deck')).toEqual({ view: 'slides', params: { deckSlug: 'my-deck' } })
  })

  it('decodes encoded deckSlug', () => {
    expect(parseHash('#/slides/q3%20review')).toEqual({ view: 'slides', params: { deckSlug: 'q3 review' } })
  })
})

describe('code routes', () => {
  it('parses #/code to the code home', () => {
    expect(parseHash('#/code')).toEqual({ view: 'code', params: { sessionId: '' } })
  })

  it('parses #/code/s/:id to a code session', () => {
    expect(parseHash('#/code/s/abc-123')).toEqual({ view: 'code', params: { sessionId: 'abc-123' } })
  })

  it('decodes the code session id', () => {
    expect(parseHash('#/code/s/a%2Fb')).toEqual({ view: 'code', params: { sessionId: 'a/b' } })
  })

  it('falls back to an empty session id on malformed encoding', () => {
    expect(parseHash('#/code/s/%E0%A4%A')).toEqual({ view: 'code', params: { sessionId: '' } })
  })

  it('treats #/code/s without an id as home', () => {
    expect(parseHash('#/code/s')).toEqual({ view: 'code', params: { sessionId: '' } })
  })

  it('builds code paths', () => {
    expect(buildPath('code')).toBe('/code')
    expect(buildPath('code', { sessionId: 'a/b' })).toBe('/code/s/a%2Fb')
  })

  it('round-trips a session path', () => {
    expect(parseHash(`#${buildPath('code', { sessionId: 'x y' })}`)).toEqual({ view: 'code', params: { sessionId: 'x y' } })
  })

  it('parses and builds #/code/p/:projectId', () => {
    expect(buildPath('code', { projectId: 'p/1' })).toBe('/code/p/p%2F1')
    expect(parseHash('#/code/p/p%2F1')).toEqual({ view: 'code', params: { sessionId: '', projectId: 'p/1' } })
    expect(parseHash('#/code/p')).toEqual({ view: 'code', params: { sessionId: '' } })
  })

  it('parses and builds #/code/import', () => {
    expect(parseHash('#/code/import')).toEqual({ view: 'code', params: { sessionId: '', subView: 'import' } })
    expect(buildPath('code', { subView: 'import' })).toBe('/code/import')
    expect(parseHash(`#${buildPath('code', { subView: 'import' })}`)).toEqual({ view: 'code', params: { sessionId: '', subView: 'import' } })
  })

  it('parses and builds #/code/processes[/:id]', () => {
    expect(parseHash('#/code/processes')).toEqual({ view: 'code', params: { sessionId: '', subView: 'processes', subKey: '' } })
    expect(parseHash('#/code/processes/my-copy')).toEqual({ view: 'code', params: { sessionId: '', subView: 'processes', subKey: 'my-copy' } })
    expect(buildPath('code', { subView: 'processes' })).toBe('/code/processes')
    expect(buildPath('code', { subView: 'processes', subKey: 'my-copy' })).toBe('/code/processes/my-copy')
  })
})

describe('bots routes', () => {
  it('parses #/bots to the bots home', () => {
    expect(parseHash('#/bots')).toEqual({ view: 'bots', params: {} })
  })

  it.each(['personal', 'team'] as const)('parses #/bots/%s/:id', scope => {
    expect(parseHash(`#/bots/${scope}/bot%2F1`)).toEqual({ view: 'bots', params: { botScope: scope, botId: 'bot/1' } })
  })

  it('ignores unknown scopes', () => {
    expect(parseHash('#/bots/other/x')).toEqual({ view: 'bots', params: {} })
  })

  it('no longer routes legacy #/chat/bots links to a Bot', () => {
    expect(parseHash('#/chat/bots/personal/x').params.botId).toBeUndefined()
  })
})
