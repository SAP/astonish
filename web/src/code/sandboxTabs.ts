/** Sandbox panel tab ids (shared so callers can focus a tab). */
export const SandboxTab = { Plan: 'plan', Process: 'process', Preview: 'preview', Services: 'services', Terminal: 'terminal', Files: 'files', Git: 'git', Compute: 'compute' } as const
export type SandboxTabId = typeof SandboxTab[keyof typeof SandboxTab]

/** Agent tools that drive the session's container browser (shown in Compute). */
export function isBrowserTool(name: unknown): boolean {
  return typeof name === 'string' && name.startsWith('browser_')
}
