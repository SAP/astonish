/**
 * API client for Agent Plugins (pkg/api/plugins_handlers.go).
 */

import { teamFetch } from './teamContext'

const API_BASE = '/api/plugins'

// --- Types ---

/** `unsupported`: the plugin only has components Astonish cannot run (e.g. a hosted ChatGPT app). */
export type PluginState = 'available' | 'enabled' | 'needs_setup' | 'disabled_by_admin' | 'unsupported'
export type PluginScope = 'platform' | 'org'
export type PluginAvailability = 'blocked' | 'available'
export type PluginStatus = 'ok' | 'invalid' | 'removed_upstream'
export type PluginMCPStatus =
  | 'ok'
  | 'requires_sandbox'
  | 'needs_sign_in'
  | 'connected'
  | 'sign_in_unavailable'
  | 'needs_oauth'
  | 'unsupported_headers'

/** needs_setup reason of an enabled plugin whose OAuth MCP servers are not all connected. */
export const REASON_SIGN_IN_REQUIRED = 'sign_in_required'

export interface PluginComponents {
  skills: number
  mcp: number
  runs_code: boolean
  unsupported?: string[]
  /** Remote MCP servers need OAuth sign-in. */
  sign_in?: boolean
}

export interface PluginCard {
  key: string
  name: string
  display_name: string
  short_description?: string
  category?: string
  icon_data_uri?: string
  brand_color?: string
  scope: PluginScope
  marketplace: string
  state: PluginState
  reason?: string
  components: PluginComponents
  /** The user has an enablement row (also when the plugin cannot run). */
  user_enabled?: boolean
}

export interface PluginListResponse {
  plugins: PluginCard[]
  categories: string[]
  can_manage_platform: boolean
  can_manage_org: boolean
}

export interface PluginSkillInfo {
  name: string
  description?: string
}

export interface PluginMCPServer {
  name: string
  kind: 'remote' | 'sandbox'
  host?: string
  status: PluginMCPStatus
  /** True when the user can sign in to this server (POST …/oauth/start). */
  connectable?: boolean
}

/** Enable / sign-in response: the plugin's state and the OAuth servers still to connect. */
export interface EnableResult {
  key: string
  state: PluginState
  reason?: string
  sign_in?: string[]
}

export interface PluginOAuthStartResult {
  authorize_url: string
  state: string
  server: string
}

export type PluginOAuthMode = 'dynamic' | 'static'

export interface PluginOAuthServerConfig {
  server: string
  resource?: string
  url: string
  declared_scopes: string[]
  mode: PluginOAuthMode
  client_id: string
  has_secret: boolean
  authorize_url: string
  token_url: string
  scopes: string[]
  updated_by?: string
  updated_at?: string
}

export interface PluginOAuthConfig {
  scope?: PluginScope
  plugin_key?: string
  redirect_uri: string
  servers: PluginOAuthServerConfig[]
}

/** PUT body. Omit client_secret to keep the stored one; clear_secret removes it. */
export interface PluginOAuthConfigInput {
  mode: PluginOAuthMode
  client_id: string
  client_secret?: string
  clear_secret?: boolean
  authorize_url?: string
  token_url?: string
  scopes?: string[]
}

/** Thrown by startPluginOAuth when no OAuth client is available (409 oauth_client_required). */
export class PluginOAuthClientRequiredError extends Error {
  constructor(message?: string) {
    super(message || "Sign-in isn't configured for this plugin. Ask your administrator.")
    this.name = 'PluginOAuthClientRequiredError'
  }
}

export interface PluginVariable {
  name: string
  set: boolean
}

export interface PluginSource {
  marketplace: string
  repo?: string
  sha?: string
  version?: string
  license?: string
  homepage?: string
  privacy_url?: string
  terms_url?: string
}

export interface PluginDetail extends PluginCard {
  long_description?: string
  default_prompts?: string[]
  developer?: string
  capabilities?: string[]
  skills: PluginSkillInfo[]
  mcp_servers: PluginMCPServer[]
  variables: PluginVariable[]
  source: PluginSource
}

export interface PluginSkillListItem {
  name: string
  skill: string
  description?: string
  plugin_key: string
  plugin: string
  plugin_display_name: string
}

export interface MarketplaceDTO {
  name: string
  display_name: string
  repo: string
  ref?: string
  content_ref?: string
  path?: string
  builtin: boolean
  enabled: boolean
  format?: string
  resolved_sha?: string
  last_sync_at?: string
  last_error?: string
  plugin_count: number
}

export interface CreateMarketplaceInput {
  name: string
  display_name: string
  repo: string
  ref: string
  path: string
}

export interface UpdateMarketplaceInput {
  enabled?: boolean
  ref?: string
  path?: string
  display_name?: string
}

export interface SyncResult {
  sha: string
  skipped?: boolean
  added: number
  updated: number
  pending_review: number
  removed: number
  invalid: number
  warnings?: string[]
}

export interface CatalogPluginDTO {
  key: string
  marketplace: string
  name: string
  version?: string
  digest?: string
  pending_digest?: string
  pending_reason?: string
  status: PluginStatus
  status_error?: string
  availability: PluginAvailability
  scope: PluginScope
  display_name: string
  short_description?: string
  category?: string
  icon_data_uri?: string
  brand_color?: string
  components: PluginComponents
  pending_components?: PluginComponents
  pending_version?: string
  updated_at?: string
  /** Number of remote MCP servers that need sign-in. */
  oauth_servers?: number
}

export interface PluginOverrideDTO {
  key: string
  display_name: string
  marketplace: string
  category?: string
  hidden: boolean
}

// --- Helpers ---

async function readError(res: Response, context: string): Promise<Error> {
  let msg: string
  try {
    const body = (await res.json()) as { error?: string }
    msg = body.error ?? ''
  } catch {
    msg = ''
  }
  return new Error(msg || `${context}: ${res.status} ${res.statusText}`)
}

async function call<T>(url: string, context: string, init?: RequestInit): Promise<T> {
  const res = await teamFetch(url, init)
  if (!res.ok) throw await readError(res, context)
  return (await res.json()) as T
}

function jsonInit(method: string, body?: unknown): RequestInit {
  if (body === undefined) return { method }
  return { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }
}

function scopeQuery(scope: PluginScope, extra?: Record<string, string>): string {
  const qs = new URLSearchParams({ scope, ...(extra ?? {}) })
  return `?${qs.toString()}`
}

const enc = encodeURIComponent

// --- User API ---

export async function listPlugins(q?: string, category?: string): Promise<PluginListResponse> {
  const qs = new URLSearchParams()
  if (q) qs.set('q', q)
  if (category) qs.set('category', category)
  const suffix = qs.toString() ? `?${qs.toString()}` : ''
  const data = await call<PluginListResponse>(`${API_BASE}${suffix}`, 'Failed to list plugins')
  return { ...data, plugins: data.plugins ?? [], categories: data.categories ?? [] }
}

export async function getPlugin(key: string): Promise<PluginDetail> {
  const d = await call<PluginDetail>(`${API_BASE}/${enc(key)}`, 'Failed to load plugin')
  return { ...d, skills: d.skills ?? [], mcp_servers: d.mcp_servers ?? [], variables: d.variables ?? [] }
}

/**
 * Enables a plugin. The returned state is `needs_setup` when required variables are still missing or
 * OAuth MCP servers (listed in `sign_in`) still need to be connected.
 */
export async function enablePlugin(key: string, variables: Record<string, string> = {}): Promise<EnableResult> {
  const data = await call<EnableResult>(`${API_BASE}/${enc(key)}/enable`, 'Failed to enable plugin', jsonInit('POST', { variables }))
  return { ...data, sign_in: data.sign_in ?? [] }
}

// --- User API: sign-in to OAuth MCP servers ---

export async function startPluginOAuth(key: string, server?: string): Promise<PluginOAuthStartResult> {
  const res = await teamFetch(`${API_BASE}/${enc(key)}/oauth/start`, jsonInit('POST', server ? { server } : {}))
  if (res.status === 409) {
    const body = ((await res.json().catch(() => ({}))) ?? {}) as { error?: string; code?: string }
    if (body.code === 'oauth_client_required') throw new PluginOAuthClientRequiredError(body.error)
    throw new Error(body.error || `Failed to start sign-in: ${res.status} ${res.statusText}`)
  }
  if (!res.ok) throw await readError(res, 'Failed to start sign-in')
  return (await res.json()) as PluginOAuthStartResult
}

export async function completePluginOAuth(
  key: string,
  state: string,
  code?: string,
  error?: string,
  errorDescription?: string,
): Promise<EnableResult> {
  const body: Record<string, string> = { state, code: code ?? '' }
  if (error) body.error = error
  if (errorDescription) body.error_description = errorDescription
  const data = await call<EnableResult>(`${API_BASE}/${enc(key)}/oauth/complete`, 'Failed to complete sign-in', jsonInit('POST', body))
  return { ...data, sign_in: data.sign_in ?? [] }
}

export async function disconnectPluginOAuth(key: string, server: string): Promise<EnableResult> {
  const data = await call<EnableResult>(`${API_BASE}/${enc(key)}/oauth/${enc(server)}`, 'Failed to disconnect', jsonInit('DELETE'))
  return { ...data, sign_in: data.sign_in ?? [] }
}

export async function disablePlugin(key: string): Promise<void> {
  await call(`${API_BASE}/${enc(key)}/disable`, 'Failed to disable plugin', jsonInit('POST'))
}

export async function listPluginSkills(): Promise<PluginSkillListItem[]> {
  const data = await call<{ skills: PluginSkillListItem[] | null }>(`${API_BASE}/skills`, 'Failed to list plugin skills')
  return data.skills ?? []
}

// --- Admin: marketplaces ---

export async function listMarketplaces(scope: PluginScope): Promise<MarketplaceDTO[]> {
  const data = await call<{ marketplaces: MarketplaceDTO[] | null }>(
    `${API_BASE}/admin/marketplaces${scopeQuery(scope)}`,
    'Failed to list marketplaces',
  )
  return data.marketplaces ?? []
}

export async function createMarketplace(scope: PluginScope, input: CreateMarketplaceInput): Promise<MarketplaceDTO> {
  return call<MarketplaceDTO>(`${API_BASE}/admin/marketplaces${scopeQuery(scope)}`, 'Failed to add marketplace', jsonInit('POST', input))
}

export async function updateMarketplace(scope: PluginScope, name: string, patch: UpdateMarketplaceInput): Promise<MarketplaceDTO> {
  return call<MarketplaceDTO>(
    `${API_BASE}/admin/marketplaces/${enc(name)}${scopeQuery(scope)}`,
    'Failed to update marketplace',
    jsonInit('PATCH', patch),
  )
}

export async function deleteMarketplace(scope: PluginScope, name: string): Promise<void> {
  await call(`${API_BASE}/admin/marketplaces/${enc(name)}${scopeQuery(scope)}`, 'Failed to delete marketplace', jsonInit('DELETE'))
}

export async function syncMarketplace(
  scope: PluginScope,
  name: string,
): Promise<{ result: SyncResult; marketplace: MarketplaceDTO | null }> {
  return call(`${API_BASE}/admin/marketplaces/${enc(name)}/sync${scopeQuery(scope)}`, 'Failed to sync marketplace', jsonInit('POST'))
}

// --- Admin: catalog ---

export async function listCatalog(scope: PluginScope, marketplace?: string): Promise<CatalogPluginDTO[]> {
  const extra: Record<string, string> = marketplace ? { marketplace } : {}
  const data = await call<{ plugins: CatalogPluginDTO[] | null }>(
    `${API_BASE}/admin/catalog${scopeQuery(scope, extra)}`,
    'Failed to list catalog',
  )
  return data.plugins ?? []
}

export async function setAvailability(scope: PluginScope, key: string, availability: PluginAvailability): Promise<void> {
  await call(
    `${API_BASE}/admin/catalog/${enc(key)}/availability${scopeQuery(scope)}`,
    'Failed to set availability',
    jsonInit('PUT', { availability }),
  )
}

export async function approveUpdate(scope: PluginScope, key: string): Promise<CatalogPluginDTO> {
  return call<CatalogPluginDTO>(
    `${API_BASE}/admin/catalog/${enc(key)}/approve-update${scopeQuery(scope)}`,
    'Failed to approve update',
    jsonInit('POST'),
  )
}

// --- Admin: sign-in client configuration ---

export async function getPluginOAuthConfig(scope: PluginScope, key: string): Promise<PluginOAuthConfig> {
  const data = await call<PluginOAuthConfig>(
    `${API_BASE}/admin/catalog/${enc(key)}/oauth${scopeQuery(scope)}`,
    'Failed to load sign-in settings',
  )
  return {
    ...data,
    servers: (data.servers ?? []).map(s => ({ ...s, declared_scopes: s.declared_scopes ?? [], scopes: s.scopes ?? [] })),
  }
}

export async function setPluginOAuthConfig(
  scope: PluginScope,
  key: string,
  server: string,
  body: PluginOAuthConfigInput,
): Promise<PluginOAuthServerConfig> {
  return call<PluginOAuthServerConfig>(
    `${API_BASE}/admin/catalog/${enc(key)}/oauth/${enc(server)}${scopeQuery(scope)}`,
    'Failed to save sign-in settings',
    jsonInit('PUT', body),
  )
}

export async function deletePluginOAuthConfig(scope: PluginScope, key: string, server: string): Promise<void> {
  await call(
    `${API_BASE}/admin/catalog/${enc(key)}/oauth/${enc(server)}${scopeQuery(scope)}`,
    'Failed to delete sign-in settings',
    jsonInit('DELETE'),
  )
}

// --- Admin: org overrides of platform plugins ---

export async function listOverrides(): Promise<PluginOverrideDTO[]> {
  const data = await call<{ overrides: PluginOverrideDTO[] | null }>(
    `${API_BASE}/admin/overrides${scopeQuery('org')}`,
    'Failed to list overrides',
  )
  return data.overrides ?? []
}

export async function setOverride(key: string, hidden: boolean): Promise<void> {
  await call(`${API_BASE}/admin/overrides/${enc(key)}${scopeQuery('org')}`, 'Failed to update override', jsonInit('PUT', { hidden }))
}
