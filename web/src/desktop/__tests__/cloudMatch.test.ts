import { describe, expect, it } from 'vitest'

import type { CodeProject } from '@/api/code'
import { handoffBranchName, matchCloudProject, parseRepoRemote, projectRepo } from '../cloudMatch'
import type { Repository } from '../localEngine'

function repo(remote: string, isGit = true): Repository {
  return { id: 'r1', name: 'rocket', path: '/r', branch: 'main', remote, isGit, missing: false, addedAt: '' }
}

function project(over: Partial<CodeProject> = {}): CodeProject {
  return {
    id: 'p1', slug: 'rocket', name: 'rocket', repoOwner: 'Acme', repoName: 'Rocket', repoUrl: 'https://github.com/Acme/Rocket',
    cloneUrl: 'https://github.com/Acme/Rocket.git', defaultBranch: 'main', private: true, currentEnv: 1, status: 'ready',
    steps: [], sessions: [], createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-02T00:00:00Z', ...over,
  }
}

describe('parseRepoRemote', () => {
  const want = { host: 'github.com', owner: 'acme', repo: 'rocket' }
  it.each([
    'git@github.com:acme/rocket.git',
    'git@github.com:Acme/Rocket',
    'ssh://git@github.com/acme/rocket.git',
    'ssh://git@github.com:22/acme/rocket',
    'ssh://github.com/acme/rocket/',
    'https://github.com/acme/rocket.git',
    'https://github.com/ACME/rocket/',
    'https://user@github.com/acme/rocket',
  ])('parses %s', url => {
    expect(parseRepoRemote(url)).toEqual(want)
  })

  it.each(['', 'not a url', '/local/path/repo', 'file:///tmp/repo.git', 'https://github.com/acme', 'https://github.com/a/b/c', 'https://github.com/acme/rocket%zz'])('rejects %s', url => {
    expect(parseRepoRemote(url)).toBeNull()
  })

  it('keeps an enterprise host', () => {
    expect(parseRepoRemote('git@ghe.corp.example:team/app.git')).toEqual({ host: 'ghe.corp.example', owner: 'team', repo: 'app' })
  })
})

describe('projectRepo', () => {
  it('uses gitHost, then the repoUrl host, then github.com', () => {
    expect(projectRepo(project({ gitHost: 'https://GHE.corp.example' })).host).toBe('ghe.corp.example')
    expect(projectRepo(project({ repoUrl: 'https://ghe.corp.example/acme/rocket' })).host).toBe('ghe.corp.example')
    expect(projectRepo(project({ repoUrl: '' }))).toEqual({ host: 'github.com', owner: 'acme', repo: 'rocket' })
  })
})

describe('matchCloudProject', () => {
  it('matches ssh, https and .git forms case-insensitively', () => {
    for (const url of ['git@github.com:acme/rocket.git', 'https://github.com/ACME/ROCKET', 'ssh://git@github.com/acme/rocket.git']) {
      expect(matchCloudProject(repo(url), [project()])?.id).toBe('p1')
    }
  })

  it('refuses a host, owner or repo mismatch', () => {
    expect(matchCloudProject(repo('git@gitlab.com:acme/rocket.git'), [project()])).toBeNull()
    expect(matchCloudProject(repo('git@github.com:other/rocket.git'), [project()])).toBeNull()
    expect(matchCloudProject(repo('git@github.com:acme/rocket2.git'), [project()])).toBeNull()
    expect(matchCloudProject(repo('git@ghe.corp.example:acme/rocket.git'), [project()])).toBeNull()
  })

  it('needs a git repository with a remote', () => {
    expect(matchCloudProject(repo(''), [project()])).toBeNull()
    expect(matchCloudProject(repo('git@github.com:acme/rocket.git', false), [project()])).toBeNull()
  })

  it('skips projects that cannot start sessions', () => {
    expect(matchCloudProject(repo('git@github.com:acme/rocket.git'), [project({ cloneUrl: '' })])).toBeNull()
    expect(matchCloudProject(repo('git@github.com:acme/rocket.git'), [project({ cloneUrl: undefined })])).toBeNull()
    expect(matchCloudProject(repo('git@github.com:acme/rocket.git'), [project({ status: 'failed' })])).toBeNull()
  })

  it('picks the most recently updated match', () => {
    const list = [
      project({ id: 'old', updatedAt: '2026-01-01T00:00:00Z' }),
      project({ id: 'new', updatedAt: '2026-03-01T00:00:00Z' }),
      project({ id: 'mid', updatedAt: '2026-02-01T00:00:00Z' }),
      project({ id: 'other', repoName: 'x', updatedAt: '2027-01-01T00:00:00Z' }),
    ]
    expect(matchCloudProject(repo('git@github.com:acme/rocket.git'), list)?.id).toBe('new')
  })
})

describe('handoffBranchName', () => {
  const engineRe = /^astonish\/[a-z0-9][a-z0-9._-]{0,80}$/
  it('slugs the title and appends the id', () => {
    expect(handoffBranchName('Fix the Login bug!', 'ABCDEF12-3456')).toBe('astonish/fix-the-login-bug-abcdef12')
  })

  it('falls back to session for empty or symbol-only titles', () => {
    expect(handoffBranchName('', 'abcdef123')).toBe('astonish/session-abcdef12')
    expect(handoffBranchName('¿¡—!!', 'abcdef123')).toBe('astonish/session-abcdef12')
  })

  it('caps the slug at 40 characters without a trailing dash', () => {
    const name = handoffBranchName('a'.repeat(39) + ' bcd', '12345678')
    expect(name).toBe(`astonish/${'a'.repeat(39)}-12345678`)
    expect(name.split('/')[1].length).toBeLessThanOrEqual(49)
  })

  it('always matches the engine rule', () => {
    for (const t of ['', 'x', '..', 'a/b', 'émoji 🚀 test', 'x'.repeat(200), '-lead', 'trail.lock']) {
      const n = handoffBranchName(t, 'f00dbabe-0000')
      expect(n).toMatch(engineRe)
      expect(n).not.toMatch(/\.\.|\/\.|\.$|\.lock$/)
    }
  })
})
