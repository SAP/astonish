// Client for the local engine's settings routes: providers, the default model
// and provider sign-in. Secret values are write-only: responses report only
// which secrets are set (secretsSet).
import { engineFetch } from './localEngine'
import type { ConfigSummary } from './localEngine'

const API = '/local/v1'

export const ProviderAuth = {
  ApiKey: 'api_key',
  DeviceCode: 'device_code',
  None: 'none',
} as const
export type ProviderAuthKind = typeof ProviderAuth[keyof typeof ProviderAuth]

export const AuthFlowStatus = {
  Pending: 'pending',
  Done: 'done',
  Failed: 'failed',
  Expired: 'expired',
  Cancelled: 'cancelled',
} as const
export type AuthFlowStatusId = typeof AuthFlowStatus[keyof typeof AuthFlowStatus]

export const DeviceAuthKind = {
  Copilot: 'copilot',
  XAI: 'xai',
} as const
export type DeviceAuthKindId = typeof DeviceAuthKind[keyof typeof DeviceAuthKind]

/** The device sign-in kind of a provider type, if it uses one. */
export function deviceAuthKindFor(typeId: string): DeviceAuthKindId | null {
  if (typeId === 'copilot_oauth') return DeviceAuthKind.Copilot
  if (typeId === 'xai_oauth') return DeviceAuthKind.XAI
  return null
}

export interface ProviderField {
  key: string
  label: string
  default?: string
  secret?: boolean
  optional?: boolean
}

export interface ProviderType {
  id: string
  displayName: string
  auth: ProviderAuthKind
  fields: ProviderField[]
  recommended?: boolean
}

export interface ProviderEntry {
  name: string
  type: string
  displayName: string
  /** Non-secret field values only. */
  fields: Record<string, string>
  /** Which secret fields have a stored value. */
  secretsSet: Record<string, boolean>
  isDefault: boolean
}

export interface ProviderTestResult {
  ok: boolean
  message: string
}

export interface LocalModel {
  id: string
  name?: string
  context_length?: number
}

export interface ProviderAuthStart {
  flowId: string
  userCode: string
  verificationUrl: string
  expiresIn: number
  /** False when the browser could not be opened; show the link instead. */
  opened: boolean
}

export interface ProviderAuthState {
  status: AuthFlowStatusId
  error?: string
  provider?: string
}

const enc = encodeURIComponent

export async function providerTypes(): Promise<ProviderType[]> {
  return ((await (await engineFetch(`${API}/providers/types`)).json()).types ?? []) as ProviderType[]
}

export async function listProviders(): Promise<ProviderEntry[]> {
  return (await listProvidersWithStatus()).providers
}

export interface ProvidersListing {
  providers: ProviderEntry[]
  /** Set when the encrypted credential store cannot be opened (saved keys unreadable). */
  credentialStoreError?: string
}

/** Providers plus the credential store status shown in Settings. */
export async function listProvidersWithStatus(): Promise<ProvidersListing> {
  const body = await (await engineFetch(`${API}/providers`)).json()
  return { providers: (body.providers ?? []) as ProviderEntry[], credentialStoreError: body.credentialStoreError || undefined }
}

export async function createProvider(name: string, type: string, fields: Record<string, string>): Promise<ProviderEntry> {
  const res = await engineFetch(`${API}/providers`, { method: 'POST', body: JSON.stringify({ name, type, fields }) })
  return (await res.json()).provider
}

/** Updates a provider; an empty secret field keeps the stored value. */
export async function updateProvider(name: string, fields: Record<string, string>): Promise<ProviderEntry> {
  const res = await engineFetch(`${API}/providers/${enc(name)}`, { method: 'PUT', body: JSON.stringify({ fields }) })
  return (await res.json()).provider
}

export async function deleteProvider(name: string): Promise<void> {
  await engineFetch(`${API}/providers/${enc(name)}`, { method: 'DELETE' })
}

/** Tests a saved provider ({name}) or an unsaved draft ({type, fields}). */
export async function testProvider(target: { name: string } | { name?: string; type: string; fields: Record<string, string> }): Promise<ProviderTestResult> {
  return (await engineFetch(`${API}/providers/test`, { method: 'POST', body: JSON.stringify(target) })).json()
}

export async function listProviderModels(name: string): Promise<LocalModel[]> {
  return ((await (await engineFetch(`${API}/providers/${enc(name)}/models`)).json()).models ?? []) as LocalModel[]
}

export async function setDefaultModel(provider: string, model: string): Promise<ConfigSummary> {
  return (await engineFetch(`${API}/config/default`, { method: 'PUT', body: JSON.stringify({ provider, model }) })).json()
}

export async function startProviderAuth(kind: DeviceAuthKindId, name: string, clientId?: string): Promise<ProviderAuthStart> {
  const body: Record<string, string> = { kind, name }
  if (clientId) body.clientId = clientId
  return (await engineFetch(`${API}/provider-auth`, { method: 'POST', body: JSON.stringify(body) })).json()
}

export async function providerAuthStatus(flowId: string): Promise<ProviderAuthState> {
  return (await engineFetch(`${API}/provider-auth/${enc(flowId)}`)).json()
}

export async function cancelProviderAuth(flowId: string): Promise<void> {
  await engineFetch(`${API}/provider-auth/${enc(flowId)}`, { method: 'DELETE' })
}

// ---- Extensions: MCP servers, web search, skills, code intelligence, terminal theme ----

export const McpTransport = {
  Stdio: 'stdio',
  SSE: 'sse',
  HTTP: 'http',
} as const
export type McpTransportId = typeof McpTransport[keyof typeof McpTransport]

export const McpTestStatus = {
  Healthy: 'healthy',
  Error: 'error',
} as const
export type McpTestStatusId = typeof McpTestStatus[keyof typeof McpTestStatus]

export const CodegraphStatus = {
  None: 'none',
  Building: 'building',
  Ready: 'ready',
  Failed: 'failed',
  Unavailable: 'unavailable',
} as const
export type CodegraphStatusId = typeof CodegraphStatus[keyof typeof CodegraphStatus]

export const SkillSource = {
  Builtin: 'builtin',
  User: 'user',
  Extra: 'extra',
} as const
export type SkillSourceId = typeof SkillSource[keyof typeof SkillSource]

export const KnownFolder = {
  Skills: 'skills',
  Config: 'config',
  Logs: 'logs',
} as const
export type KnownFolderId = typeof KnownFolder[keyof typeof KnownFolder]

export interface McpServer {
  name: string
  displayName?: string
  transport: McpTransportId
  command?: string
  args: string[]
  url?: string
  /** Names of the stored environment variables; values are never returned. */
  envKeys: string[]
  enabled: boolean
  standard: boolean
}

/** One environment entry; keep=true retains the stored value of key. */
export interface McpEnvInput {
  key: string
  value?: string
  keep?: boolean
}

export interface McpServerInput {
  transport: McpTransportId
  command?: string
  args?: string[]
  url?: string
  env?: McpEnvInput[]
  enabled?: boolean
}

export interface McpTestResult {
  status: McpTestStatusId
  tools: string[]
  error?: string
}

export interface WebSearchProvider {
  id: string
  displayName: string
  description: string
  kind: string
  installed: boolean
  active: boolean
  requiresKey: boolean
}

export interface PerplexityOption {
  provider: string
  models: string[]
}

export interface WebSearchState {
  providers: WebSearchProvider[]
  active: string
  perplexity: PerplexityOption[]
}

export interface SkillInfo {
  name: string
  description: string
  source: SkillSourceId
  eligible: boolean
  missing: string[]
}

export interface SkillsState {
  enabled: boolean
  userDir: string
  skills: SkillInfo[]
}

export interface CodeIntelState {
  builtinTools: boolean
  codegraph: boolean
  npxAvailable: boolean
}

export interface CodegraphState {
  status: CodegraphStatusId
  error?: string
  updatedAt?: string
}

export interface TerminalTheme {
  id: string
  label: string
  default?: boolean
}

export interface ThemeState {
  current: string
  themes: TerminalTheme[]
}

const SETTINGS = `${API}/settings`

export async function listMcpServers(): Promise<McpServer[]> {
  return ((await (await engineFetch(`${SETTINGS}/mcp`)).json()).servers ?? []) as McpServer[]
}

export async function createMcpServer(name: string, input: McpServerInput): Promise<void> {
  await engineFetch(`${SETTINGS}/mcp`, { method: 'POST', body: JSON.stringify({ name, ...input }) })
}

export async function updateMcpServer(name: string, input: McpServerInput): Promise<void> {
  await engineFetch(`${SETTINGS}/mcp/${enc(name)}`, { method: 'PUT', body: JSON.stringify(input) })
}

export async function deleteMcpServer(name: string): Promise<void> {
  await engineFetch(`${SETTINGS}/mcp/${enc(name)}`, { method: 'DELETE' })
}

export async function setMcpServerEnabled(name: string, enabled: boolean): Promise<void> {
  await engineFetch(`${SETTINGS}/mcp/${enc(name)}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) })
}

export async function testMcpServer(name: string): Promise<McpTestResult> {
  return (await engineFetch(`${SETTINGS}/mcp/${enc(name)}/test`, { method: 'POST' })).json()
}

export async function getWebSearch(): Promise<WebSearchState> {
  return (await engineFetch(`${SETTINGS}/websearch`)).json()
}

/** Selects a key-based web search provider; an empty apiKey reuses the stored key. */
export async function installWebSearch(id: string, apiKey: string): Promise<void> {
  await engineFetch(`${SETTINGS}/websearch/install`, { method: 'POST', body: JSON.stringify({ id, apiKey }) })
}

export async function configurePerplexity(provider: string, model: string): Promise<void> {
  await engineFetch(`${SETTINGS}/websearch/perplexity`, { method: 'POST', body: JSON.stringify({ provider, model }) })
}

export async function clearWebSearch(): Promise<void> {
  await engineFetch(`${SETTINGS}/websearch`, { method: 'DELETE' })
}

export async function getSkills(): Promise<SkillsState> {
  return (await engineFetch(`${SETTINGS}/skills`)).json()
}

export async function getSkillContent(name: string): Promise<string> {
  return (await engineFetch(`${SETTINGS}/skills/${enc(name)}/content`)).text()
}

export async function createSkill(name: string, description: string): Promise<string> {
  return ((await (await engineFetch(`${SETTINGS}/skills`, { method: 'POST', body: JSON.stringify({ name, description }) })).json()).path ?? '') as string
}

export async function deleteSkill(name: string): Promise<void> {
  await engineFetch(`${SETTINGS}/skills/${enc(name)}`, { method: 'DELETE' })
}

export async function setSkillsEnabled(enabled: boolean): Promise<void> {
  await engineFetch(`${SETTINGS}/skills/enabled`, { method: 'PUT', body: JSON.stringify({ enabled }) })
}

export async function getCodeIntel(): Promise<CodeIntelState> {
  return (await engineFetch(`${SETTINGS}/codeintel`)).json()
}

export async function setCodeIntel(patch: Partial<Pick<CodeIntelState, 'builtinTools' | 'codegraph'>>): Promise<CodeIntelState> {
  return (await engineFetch(`${SETTINGS}/codeintel`, { method: 'PUT', body: JSON.stringify(patch) })).json()
}

export async function getCodegraphStatus(repoId: string): Promise<CodegraphState> {
  return (await engineFetch(`${API}/repositories/${enc(repoId)}/codegraph`)).json()
}

export async function buildCodegraph(repoId: string): Promise<void> {
  await engineFetch(`${API}/repositories/${enc(repoId)}/codegraph/build`, { method: 'POST' })
}

export async function getTerminalTheme(): Promise<ThemeState> {
  return (await engineFetch(`${SETTINGS}/terminal-theme`)).json()
}

export async function setTerminalTheme(id: string): Promise<ThemeState> {
  return (await engineFetch(`${SETTINGS}/terminal-theme`, { method: 'PUT', body: JSON.stringify({ id }) })).json()
}

export async function openKnownFolder(target: KnownFolderId): Promise<void> {
  await engineFetch(`${SETTINGS}/open`, { method: 'POST', body: JSON.stringify({ target }) })
}
