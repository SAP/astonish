import type { CodeLibraryDetail, CodeLibraryPack, CodePackDoc } from '@/api/code'

/** The shape of the built-in software-dev pack (instructions shortened). */
export function softwareDev(): CodePackDoc {
  return {
    schema: 1, id: 'software-dev', name: 'Software development', version: '2',
    roles: [
      { id: 'po', name: 'Product Owner', instructions: 'po', ownsDocs: ['requirements.md'] },
      { id: 'architect', name: 'Architect', instructions: 'arch', ownsDocs: ['architecture.md'] },
      { id: 'ux', name: 'UX Designer', instructions: 'ux', ownsDocs: ['ux-design.md'] },
      { id: 'dev', name: 'Developer', instructions: 'dev', capabilities: ['writes_code'] },
      { id: 'qa', name: 'QA Engineer', instructions: 'qa', capabilities: ['writes_code'], ownsDocs: ['qa-report.md'] },
    ],
    kinds: [
      { id: 'REQ', label: 'Requirements', prefix: 'REQ', owner: 'po', produces: 'requirements.md' },
      { id: 'ARCH', label: 'Architecture', prefix: 'ARCH', owner: 'architect', produces: 'architecture.md' },
      { id: 'UX', label: 'UX design', prefix: 'UX', owner: 'ux', produces: 'ux-design.md' },
      { id: 'CODE', label: 'Implementation', prefix: 'CODE', owner: 'dev', work: true },
      { id: 'BUG', label: 'Bug fix', prefix: 'BUG', owner: 'dev', work: true },
      { id: 'REV', label: 'QA review', prefix: 'REV', owner: 'qa', review: true, produces: 'qa-report.md' },
      { id: 'CLAR', label: 'Clarification', prefix: 'CLAR', clarification: true },
    ],
    findingsKind: 'BUG', blockedKind: 'CLAR',
    flags: [{ id: 'touches_ui', description: 'UI' }],
    tracks: [{ id: 'feature', description: '' }, { id: 'bug', description: '' }],
    rules: [
      { type: 'requires', kind: 'CODE', needs: ['REQ'], satisfiedByPrior: true },
      { type: 'requires', kind: 'CODE', needs: ['UX'], whenFlag: 'touches_ui', satisfiedByPrior: true },
      { type: 'requires', kind: 'BUG', needs: ['REQ'], satisfiedByPrior: true },
      { type: 'owner' },
      { type: 'blocked_parent' },
      { type: 'exclusive', capability: 'writes_code' },
      { type: 'loop_limit', kind: 'CODE' },
      { type: 'interrupt_limit', max: 2 },
      { type: 'deliver_requires', allDone: ['CODE', 'BUG'], atLeastOne: ['CODE', 'BUG'], noBlocked: true, reviewAfterWork: true },
    ],
    gates: [
      { id: 'requirements', kind: 'REQ', approver: 'requester', blocks: ['ARCH', 'UX', 'CODE', 'BUG', 'REV'] },
      { id: 'architecture', kind: 'ARCH', riskAtLeast: 'medium', approver: 'tech-lead', blocks: ['CODE', 'BUG', 'REV'] },
    ],
    playbook: 'Run the team. {{roles}}',
  }
}

export function libraryView(p: CodePackDoc, over: Partial<CodeLibraryPack> = {}): CodeLibraryPack {
  return {
    id: p.id, name: p.name, version: p.version, digest: `d-${p.id}-${p.version}`, builtin: false, editable: true,
    tracks: p.tracks, roles: p.roles.length, kinds: p.kinds.length, gates: p.gates?.length ?? 0,
    availableIn: [], defaultIn: [], ...over,
  }
}

export function detailOf(p: CodePackDoc, over: Partial<CodeLibraryPack> = {}): CodeLibraryDetail {
  return { pack: p, yaml: `id: ${p.id}\n`, view: libraryView(p, over), rules: '' }
}
