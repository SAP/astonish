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
  return ((await (await engineFetch(`${API}/providers`)).json()).providers ?? []) as ProviderEntry[]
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
