/** Sandbox panel tab ids (shared so callers can focus a tab). */
export const SandboxTab = { Plan: 'plan', Preview: 'preview', Services: 'services', Terminal: 'terminal', Files: 'files', Git: 'git', Browser: 'browser' } as const
export type SandboxTabId = typeof SandboxTab[keyof typeof SandboxTab]
