/**
 * Code Cloud API client.
 *
 * A Code Cloud session is a Studio chat session (app `astonish_cloud`) plus
 * an isolated sandbox container. These wrappers cover the session lifecycle,
 * preview port discovery and the session-scoped terminal WebSocket.
 */
import type { AgentExternalRef } from '@/agents/types'
import { getActiveTeam, teamFetch } from './teamContext'

/** Studio chat app name used for every Code Cloud turn and history fetch. */
export const CODE_CLOUD_APP = 'astonish_cloud'

const CODE_API = '/api/code/sessions'

export type CodeSessionStatus = 'starting' | 'running' | 'paused' | 'error' | 'gone'

export interface CodeSession {
  id: string
  title: string
  status: CodeSessionStatus
  createdAt: string
  updatedAt: string
  container?: string
  workspace?: string
  isRunning?: boolean
  error?: string
  /** Set when the session belongs to a Project (origin or env-booted). */
  projectId?: string
  /** Env version the session booted from; absent/0 for the origin session. */
  envVersion?: number
  role?: CodeSessionRole
  /** Present while the session has a non-terminal process run. */
  process?: { status: CodeProcessRunStatus; open: number; done: number; total: number; reason?: string; gates?: number } | null
  /** Background startup progress (absent once forgotten, e.g. after a daemon restart). */
  startup?: CodeStartup
  /** Set when the daemon paused the session after inactivity. */
  pausedReason?: 'idle'
  /** When the idle pause happened (RFC 3339). */
  pausedAt?: string
  /** The inactivity limit that applied, in minutes. */
  idleLimitMinutes?: number
}

export type CodeStartupStepId = 'container' | 'code' | 'secrets' | 'docker' | 'ready'
export type CodeStartupStepStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped'

export interface CodeStartupStep {
  id: CodeStartupStepId
  label: string
  status: CodeStartupStepStatus
}

export interface CodeStartup {
  steps: CodeStartupStep[]
  current?: CodeStartupStepId
  error?: string
  failedStep?: CodeStartupStepId
  done: boolean
}

export type CodeSessionRole = 'origin' | 'project'

export interface CodeResumeResponse {
  session: CodeSession
  status: string
  /** What resume started besides the container: Docker, or nothing. */
  bootstrap: 'docker' | 'none' | 'failed'
}

export interface CodePort {
  port: number
  url: string
  previewUrl: string
}

export interface CodePortsResponse {
  status: string
  ports: CodePort[]
}

function sessionPath(id: string, suffix = ''): string {
  return `${CODE_API}/${encodeURIComponent(id)}${suffix}`
}

/** Error from a Code API call, carrying the HTTP status. */
export class CodeApiError extends Error {
  status: number
  /** Required project secrets the caller is missing (412). */
  missingSecrets?: string[]
  constructor(message: string, status: number, missingSecrets?: string[]) {
    super(message)
    this.name = 'CodeApiError'
    this.status = status
    if (missingSecrets?.length) this.missingSecrets = missingSecrets
  }
}

async function errorFrom(response: Response): Promise<Error> {
  let message = ''
  let missing: string[] | undefined
  try {
    const text = await response.text()
    if (text) {
      try {
        const parsed = JSON.parse(text) as { error?: unknown; missingSecrets?: unknown }
        message = typeof parsed.error === 'string' ? parsed.error : text
        if (Array.isArray(parsed.missingSecrets)) missing = parsed.missingSecrets.filter((x): x is string => typeof x === 'string')
      } catch {
        message = text
      }
    }
  } catch {
    // Body unreadable — fall back to the status text.
  }
  return new CodeApiError(message || response.statusText || `HTTP ${response.status}`, response.status, missing)
}

async function json<T>(response: Response): Promise<T> {
  if (!response.ok) throw await errorFrom(response)
  return response.json() as Promise<T>
}

export async function listCodeSessions(): Promise<CodeSession[]> {
  const sessions = await json<CodeSession[] | null>(await teamFetch(CODE_API))
  return Array.isArray(sessions) ? sessions : []
}

export async function getCodeSession(id: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(sessionPath(id)))
}

export async function createCodeSession(title?: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(CODE_API, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(title ? { title } : {}),
  }))
}

export async function pauseCodeSession(id: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(sessionPath(id, '/pause'), { method: 'POST' }))
}

export async function resumeCodeSession(id: string): Promise<CodeResumeResponse> {
  return json<CodeResumeResponse>(await teamFetch(sessionPath(id, '/resume'), { method: 'POST' }))
}

export async function deleteCodeSession(id: string): Promise<void> {
  const response = await teamFetch(sessionPath(id), { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

export async function fetchCodePorts(id: string): Promise<CodePortsResponse> {
  const data = await json<CodePortsResponse>(await teamFetch(sessionPath(id, '/ports')))
  return { status: data?.status ?? '', ports: Array.isArray(data?.ports) ? data.ports : [] }
}

/** WebSocket URL for the session PTY (WebSocket cannot carry team headers). */
export function codeTerminalWsUrl(id: string): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  const team = getActiveTeam()
  const query = team ? `?${new URLSearchParams({ team }).toString()}` : ''
  return `${proto}//${window.location.host}${sessionPath(id, '/terminal')}${query}`
}

/**
 * Where the Code Cloud terminal connects. The web connects to the same host
 * (codeTerminalWsUrl); the desktop app installs a resolver that asks its local
 * engine for a ticketed tunnel URL. Resolved on every connect (and Reconnect),
 * so a ticket is never reused.
 */
export type CodeTerminalResolver = (sessionId: string) => Promise<string>

let terminalResolver: CodeTerminalResolver | null = null

/** Override (or, with null, restore) how the terminal WebSocket URL is resolved. */
export function setCodeTerminalResolver(r: CodeTerminalResolver | null): void {
  terminalResolver = r
}

/**
 * Whether a terminal resolver is installed (the desktop app). The web has
 * none and connects synchronously to codeTerminalWsUrl.
 */
export function hasCodeTerminalResolver(): boolean {
  return terminalResolver !== null
}

/**
 * The terminal WebSocket URL for a session: the installed resolver's answer,
 * or the same-host URL when none is installed. A resolver failure (or empty
 * answer) rejects; there is no same-host fallback where a resolver is set.
 */
export async function resolveCodeTerminalWsUrl(id: string): Promise<string> {
  if (!terminalResolver) return codeTerminalWsUrl(id)
  const url = await terminalResolver(id)
  if (!url) throw new Error('no terminal URL')
  return url
}

export interface CodeFileEntry {
  name: string
  path: string
  dir: boolean
  size: number
}

export interface CodeFileListing {
  path: string
  entries: CodeFileEntry[]
}

/** Lists one directory of the live container workspace ('' = workspace root). */
export async function listCodeFiles(id: string, path = ''): Promise<CodeFileListing> {
  const query = new URLSearchParams({ path }).toString()
  const data = await json<CodeFileListing>(await teamFetch(`${sessionPath(id, '/files')}?${query}`))
  return { path: data?.path ?? path, entries: Array.isArray(data?.entries) ? data.entries : [] }
}

/** Reads a workspace file as text (server caps the size). */
export async function readCodeFile(id: string, path: string): Promise<string> {
  return (await readCodeFileContent(id, path)).content
}

/** Reads a workspace file as text; `truncated` when only the start was sent. */
export async function readCodeFileContent(id: string, path: string): Promise<{ content: string; truncated: boolean }> {
  const query = new URLSearchParams({ path }).toString()
  const response = await teamFetch(`${sessionPath(id, '/files/content')}?${query}`)
  if (!response.ok) throw await errorFrom(response)
  return { content: await response.text(), truncated: response.headers.get('X-Astonish-Truncated') === '1' }
}

/** Downloads a workspace file (any type) and saves it in the browser. */
export async function downloadCodeFile(id: string, path: string): Promise<void> {
  const query = new URLSearchParams({ path }).toString()
  const response = await teamFetch(`${sessionPath(id, '/files/download')}?${query}`)
  if (!response.ok) throw await errorFrom(response)
  await saveWorkspaceBlob(await response.blob(), path)
}

/** Saves a downloaded workspace file under its base name. */
export async function saveWorkspaceBlob(blob: Blob, path: string): Promise<void> {
  const { saveAs } = await import('file-saver')
  saveAs(blob, path.split('/').pop() || 'download')
}

// ── GitHub connection ───────────────────────────────────────────────

const GITHUB_API = '/api/code/github'

export interface CodeGitHubStatus {
  /** GitHub sign-in through the GitHub plugin's OAuth app is available (default host only). */
  configured: boolean
  /** Name of the plugin whose sign-in is used. */
  signInPlugin?: string
  /** Why a configured plugin sign-in cannot be used here (e.g. no public origin). */
  signInUnavailable?: string
  connected: boolean
  login?: string
  avatarUrl?: string
  error?: string
  /** Normalized web URL of the host, e.g. "https://github.com". */
  host?: string
  /** Host name shown to users. */
  label?: string
  /** Whether host is the server's default GitHub host. */
  default?: boolean
  /** How the connection was made. */
  kind?: CodeGitHubKind
}

export type CodeGitHubKind = 'oauth' | 'pat'

/** One stored GitHub connection (never the token). */
export interface CodeGitHubConnection {
  host: string
  label: string
  apiUrl: string
  kind: CodeGitHubKind
  login?: string
  avatarUrl?: string
  default: boolean
}

export interface CodeGitHubConnections {
  defaultHost: string
  defaultLabel: string
  /** GitHub sign-in through the GitHub plugin's OAuth app is available (default host only). */
  oauth: boolean
  /** Name of the plugin whose sign-in is used. */
  signInPlugin?: string
  /** Why a configured plugin sign-in cannot be used here (e.g. no public origin). */
  signInUnavailable?: string
  connections: CodeGitHubConnection[]
}

function hostQuery(host?: string): string {
  return host ? `?${new URLSearchParams({ host }).toString()}` : ''
}

export interface CodeGitHubSignInStart {
  authorizeUrl: string
  state: string
}

export interface CodeOwner {
  login: string
  type: 'user' | 'org'
  avatarUrl?: string
}

export async function fetchGitHubStatus(host?: string): Promise<CodeGitHubStatus> {
  return json<CodeGitHubStatus>(await teamFetch(`${GITHUB_API}/status${hostQuery(host)}`))
}

export async function fetchGitHubConnections(): Promise<CodeGitHubConnections> {
  const data = await json<CodeGitHubConnections>(await teamFetch(`${GITHUB_API}/connections`))
  return { ...data, connections: data.connections ?? [] }
}

/** Connects a GitHub host with a personal access token (checked by the server). Empty url = the default host. */
export async function connectGitHubToken(token: string, url?: string): Promise<CodeGitHubConnection> {
  return json<CodeGitHubConnection>(await teamFetch(`${GITHUB_API}/connections`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token, ...(url ? { url } : {}) }),
  }))
}

export async function startGitHubSignIn(): Promise<CodeGitHubSignInStart> {
  return json<CodeGitHubSignInStart>(await teamFetch(`${GITHUB_API}/oauth/start`, { method: 'POST' }))
}

/** Completes the popup sign-in with the relayed code (or reports the provider's error). */
export async function completeGitHubSignIn(
  state: string, code: string, error?: string, errorDescription?: string,
): Promise<{ status: 'connected'; login?: string }> {
  return json<{ status: 'connected'; login?: string }>(await teamFetch(`${GITHUB_API}/oauth/complete`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ state, code, ...(error ? { error } : {}), ...(errorDescription ? { errorDescription } : {}) }),
  }))
}

export async function disconnectGitHub(host?: string): Promise<void> {
  const response = await teamFetch(`${GITHUB_API}${hostQuery(host)}`, { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

export async function fetchGitHubOwners(host?: string): Promise<CodeOwner[]> {
  const owners = await json<CodeOwner[] | null>(await teamFetch(`${GITHUB_API}/owners${hostQuery(host)}`))
  return Array.isArray(owners) ? owners : []
}

// ── Projects ────────────────────────────────────────────────────────

const PROJECTS_API = '/api/code/projects'

export type CodeStepId =
  | 'create_repo' | 'push'
  | 'fetch' | 'sync'
  | 'snapshot'
  | 'codify' | 'build' | 'capture' | 'prove'
  | 'publish'
export type CodeStepStatus = 'pending' | 'running' | 'waiting' | 'done' | 'failed'
export type CodeProjectStatus = 'publishing' | 'ready' | 'failed'
export type CodePipelineKind = 'publish' | 'rebuild' | 'environment'
export type CodeProjectSource = 'publish' | 'import'

/** UI label for every pipeline step id. */
export const CODE_STEP_LABELS: Record<CodeStepId, string> = {
  create_repo: 'Create repository',
  push: 'Commit and push',
  fetch: 'Fetch latest commit (legacy)',
  sync: 'Push session branch (legacy)',
  snapshot: 'Snapshot the session',
  codify: 'Codify environment (legacy)',
  build: 'Build template (legacy)',
  capture: 'Capture (legacy)',
  prove: 'Prove in a fresh container',
  publish: 'Publish',
}

/** Step order of each pipeline kind (the server's order is authoritative). */
export const CODE_PIPELINE_STEPS: Record<CodePipelineKind, readonly CodeStepId[]> = {
  publish: ['create_repo', 'push', 'snapshot', 'prove', 'publish'],
  /** Legacy: rebuilds were removed; kept to render older runs. */
  rebuild: ['fetch', 'codify', 'build', 'capture', 'prove', 'publish'],
  environment: ['snapshot', 'prove', 'publish'],
}

/** Publish pipeline steps in execution order with their UI labels. */
export const CODE_PUBLISH_STEPS: ReadonlyArray<{ id: CodeStepId; label: string }> =
  CODE_PIPELINE_STEPS.publish.map(id => ({ id, label: CODE_STEP_LABELS[id] }))

/** Label for a step id, tolerating ids this build does not know yet. */
export function codeStepLabel(id: string): string {
  return (CODE_STEP_LABELS as Record<string, string>)[id] ?? id.replace(/_/g, ' ')
}

export interface CodeProjectStep {
  id: CodeStepId
  status: CodeStepStatus
  startedAt?: string
  finishedAt?: string
  log?: string
  error?: string
}

export interface CodeProjectEnv {
  version: number
  sizeBytes: number
  provenAt?: string
  commitSha?: string
}

export type CodeEnvVersionStatus = 'building' | 'proven' | 'failed' | 'superseded'

/** One environment version (Env vN) of a project; `envs` lists them newest first. */
export interface CodeEnvVersion {
  version: number
  status: CodeEnvVersionStatus
  commitSha?: string
  sizeBytes: number
  reason?: string
  provenAt?: string
  createdAt: string
  /** Log of the fresh-container proof (start script, ports, warnings). */
  proofLog?: string
}

export type CodeSetupStepId = 'understand' | 'environment' | 'preview' | 'checks' | 'refresh'
export type CodeSetupStatus = 'pending' | 'in_progress' | 'done'
export type CodeSetupAdvice = 'recommended' | 'optional' | 'not_needed' | 'after_environment'

export interface CodeRepoManifest {
  path: string
  kind: string
}

/** Static summary of a repository, computed at import without running it. */
export interface CodeRepoMap {
  fileCount: number
  shape: 'docs' | 'single' | 'multi' | ''
  manifests?: CodeRepoManifest[]
  workspaces?: string[]
  composeServices?: string[]
  ciFiles?: string[]
  hasAgentsMd: boolean
  hasRecipe: boolean
  hasStartScript: boolean
  languages?: string[]
  webHints?: string[]
  dockerHints?: string[]
  error?: string
  computedAt?: string
  commitSha?: string
}

/** One optional, redoable setup step of a project. */
export interface CodeSetupStep {
  id: CodeSetupStepId
  title: string
  status: CodeSetupStatus
  advice: CodeSetupAdvice
  reason: string
  sessionId?: string
  startedAt?: string
  completedAt?: string
  note?: string
  /** The step session's own branch. */
  branch?: string
  /** Pull request opened by Save for that branch. */
  prNumber?: number
  prUrl?: string
}

export interface CodeProjectSetup {
  repoMap?: CodeRepoMap
  steps: CodeSetupStep[]
}

export interface CodeProject {
  id: string
  slug: string
  name: string
  repoOwner: string
  repoName: string
  repoUrl: string
  cloneUrl?: string
  defaultBranch: string
  private: boolean
  currentEnv: number
  status: CodeProjectStatus
  steps: CodeProjectStep[]
  originSessionId?: string
  sessions: string[]
  env?: CodeProjectEnv
  /** How the project was created; absent on older servers (publish). */
  source?: CodeProjectSource
  /** Kind of the current/last pipeline run. */
  pipeline?: CodePipelineKind
  /** Environment versions, newest first. */
  envs?: CodeEnvVersion[]
  remoteSha?: string
  /** The default branch moved since the current environment's commit. */
  behind?: boolean
  checkedAt?: string
  /** Why the current pipeline run started (e.g. "lockfile changed"). */
  reason?: string
  /** Why the last environment save could not push its branch. */
  pushError?: string
  /** Repo map and optional setup steps; absent on older servers. */
  setup?: CodeProjectSetup
  /** Session memory/CPU sizing; absent on older servers. */
  resources?: CodeProjectResources
  /** Factory process settings; absent on older servers. */
  process?: CodeProjectProcessSettings
  /** Makefile targets pinned as header buttons. */
  pinnedTargets?: string[]
  /** GitHub host of the repository (normalized web URL). */
  gitHost?: string
  createdAt: string
  updatedAt: string
}

/** Project session sizing. memoryMiB/cpus 0 = use the default. Max 0 = unknown host. */
export interface CodeProjectResources {
  memoryMiB: number
  cpus: number
  defaultMemoryMiB: number
  defaultCpus: number
  maxMemoryMiB: number
  maxCpus: number
  liveResize: boolean
}

export interface CodeProjectResourcesResult {
  project: CodeProject
  /** Running sessions resized in place. */
  applied: number
  failed: number
  liveResize: boolean
}

export interface CodeGitHubRepo {
  fullName: string
  name: string
  owner: string
  private: boolean
  defaultBranch: string
  htmlUrl: string
}

export interface CodeImportRequest {
  owner: string
  name: string
  branch?: string
  /** GitHub host (normalized web URL); default: the server's default host. */
  host?: string
}

export interface CodePublishRequest {
  owner: string
  ownerType: 'user' | 'org'
  name: string
  private: boolean
  /** GitHub host to publish to; default: the server's default host. */
  host?: string
}

function projectPath(id: string, suffix = ''): string {
  return `${PROJECTS_API}/${encodeURIComponent(id)}${suffix}`
}

export async function publishCodeSession(id: string, request: CodePublishRequest): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(sessionPath(id, '/publish'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(request),
  }))
}

/** Lists team projects; a server without a team store (503) has none. */
export async function listCodeProjects(): Promise<CodeProject[]> {
  const response = await teamFetch(PROJECTS_API)
  if (response.status === 503) return []
  const projects = await json<CodeProject[] | null>(response)
  return Array.isArray(projects) ? projects : []
}

export async function getCodeProject(id: string): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(projectPath(id)))
}

export async function retryCodeProject(id: string): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(projectPath(id, '/retry'), { method: 'POST' }))
}

export async function cancelCodeProject(id: string): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(projectPath(id, '/cancel'), { method: 'POST' }))
}

/** A project's Factory process settings. */
export interface CodeProjectProcessSettings {
  /** Configured documents folder; empty means the default. */
  artifactsBase: string
  /** Folder runs actually write documents under. */
  effectiveBase: string
  /** Folder used when none is configured. */
  defaultBase: string
  /** Processes the project offers (empty = all). */
  packIds?: string[]
  /** Configured default process ('' = the built-in default). */
  packId?: string
  /** Process runs use when none is chosen. */
  effectivePackId?: string
}

/** A change to a project's Factory settings; omitted fields stay unchanged. */
export interface CodeProjectProcessUpdate {
  artifactsBase?: string
  packIds?: string[]
  packId?: string
}

/** Sets the folder Factory runs write their documents under and the processes the project offers. */
export async function updateProjectProcess(id: string, settings: CodeProjectProcessUpdate): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(projectPath(id, '/process'), {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(settings),
  }))
}

export async function updateProjectResources(id: string, resources: { memoryMiB: number; cpus: number }): Promise<CodeProjectResourcesResult> {
  return json<CodeProjectResourcesResult>(await teamFetch(projectPath(id, '/resources'), {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(resources),
  }))
}

/** Checks the default branch now (projects with an environment). */
export async function checkCodeProject(id: string): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(projectPath(id, '/check'), { method: 'POST' }))
}

/** Imports an existing GitHub repository as a project; ready at once (201). */
export async function importCodeProject(request: CodeImportRequest): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(`${PROJECTS_API}/import`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(request),
  }))
}

export interface CodeSetupStartResult {
  session: CodeSession
  /** First message to send in the step session. */
  kickoff: string
}

/** Starts (or redoes) a setup step in a new personal session (201). */
export async function startSetupStep(projectId: string, step: CodeSetupStepId): Promise<CodeSetupStartResult> {
  return json<CodeSetupStartResult>(await teamFetch(projectPath(projectId, `/setup/${encodeURIComponent(step)}`), { method: 'POST' }))
}

export interface CodeSetupCompleteResult {
  done: boolean
  message: string
  project: CodeProject
}

/** Runs the completion check of a setup step for one of its sessions. */
export async function completeSetupStep(projectId: string, step: CodeSetupStepId, sessionId: string): Promise<CodeSetupCompleteResult> {
  return json<CodeSetupCompleteResult>(await teamFetch(projectPath(projectId, `/setup/${encodeURIComponent(step)}/complete`), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ sessionId }),
  }))
}

/** Snapshots one of the caller's project sessions as the next env version, proves it in a fresh container and publishes it (202). */
export async function saveEnvironment(projectId: string, sessionId: string, note?: string): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(projectPath(projectId, '/environment'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(note ? { sessionId, note } : { sessionId }),
  }))
}

/** What Save as environment would capture from a session. */
export interface CodeEnvironmentPreview {
  supported: boolean
  message?: string
  sizeBytes: number
  excludes: string[]
  trackedChanges: string[]
  totalTrackedChanges: number
  services: string[]
  branch?: string
}

export async function getEnvironmentPreview(projectId: string, sessionId: string): Promise<CodeEnvironmentPreview> {
  const q = new URLSearchParams({ sessionId }).toString()
  const d = await json<CodeEnvironmentPreview>(await teamFetch(projectPath(projectId, `/environment/preview?${q}`)))
  return {
    ...d,
    excludes: Array.isArray(d?.excludes) ? d.excludes : [],
    trackedChanges: Array.isArray(d?.trackedChanges) ? d.trackedChanges : [],
    services: Array.isArray(d?.services) ? d.services : [],
  }
}

/** Repositories the caller's GitHub sign-in can access; 428 when not connected. */
export async function listGitHubRepos(owner?: string, host?: string): Promise<CodeGitHubRepo[]> {
  const params = new URLSearchParams()
  if (owner) params.set('owner', owner)
  if (host) params.set('host', host)
  const query = params.toString() ? `?${params.toString()}` : ''
  const repos = await json<CodeGitHubRepo[] | null>(await teamFetch(`${GITHUB_API}/repos${query}`))
  return Array.isArray(repos) ? repos : []
}

/** Re-runs a failed session startup (202 with the session view). */
export async function retryCodeSessionStartup(id: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(sessionPath(id, '/startup/retry'), { method: 'POST' }))
}

export async function createProjectSession(projectId: string, title?: string, opts?: { branch?: string }): Promise<CodeSession> {
  const body: { title?: string; branch?: string } = {}
  if (title) body.title = title
  if (typeof opts?.branch === 'string' && opts.branch !== '') body.branch = opts.branch
  return json<CodeSession>(await teamFetch(projectPath(projectId, '/sessions'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  }))
}

// ── Required secrets (values never come back from the server) ─────────────

export type CodeSecretType = 'api_key' | 'bearer' | 'basic' | 'password' | 'oauth_client_credentials' | 'raw_content'
export type CodeSecretStatus = 'personal' | 'team' | 'missing'

export interface CodeSecretEnv { var: string; field: string }
export interface CodeSecretFile { path: string; field: string; mode?: string }

/** A secret the project's code needs and where sessions receive it. */
export interface CodeSecretRequirement {
  name: string
  type: CodeSecretType
  description?: string
  required: boolean
  env?: CodeSecretEnv[]
  files?: CodeSecretFile[]
}

export interface CodeSecretView extends CodeSecretRequirement {
  /** How it resolves for the caller: personal credential, team credential or missing. */
  status: CodeSecretStatus
  /** Credential fields the type stores. */
  fields: string[]
}

export interface CodeProjectSecrets {
  requirements: CodeSecretView[]
  /** Required secrets the caller cannot resolve. */
  missing: string[]
}

/** Fields each credential type stores (mirrors the server). */
export const CODE_SECRET_FIELDS: Record<CodeSecretType, string[]> = {
  api_key: ['value'],
  bearer: ['token'],
  basic: ['username', 'password'],
  password: ['username', 'password'],
  oauth_client_credentials: ['client_id', 'client_secret', 'token_url', 'scope', 'auth_url'],
  raw_content: ['content'],
}

function normalizeSecrets(data: CodeProjectSecrets | null): CodeProjectSecrets {
  return {
    requirements: Array.isArray(data?.requirements) ? data.requirements : [],
    missing: Array.isArray(data?.missing) ? data.missing : [],
  }
}

export async function getProjectSecrets(id: string): Promise<CodeProjectSecrets> {
  return normalizeSecrets(await json<CodeProjectSecrets>(await teamFetch(projectPath(id, '/secrets'))))
}

/** Replaces the project's secret declarations; a 400 carries the validation message. */
export async function saveProjectSecretRequirements(id: string, requirements: CodeSecretRequirement[]): Promise<CodeProjectSecrets> {
  return normalizeSecrets(await json<CodeProjectSecrets>(await teamFetch(projectPath(id, '/secrets'), {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ requirements }),
  })))
}

/** Stores the caller's value for a declared secret as their personal credential. */
export async function provideProjectSecret(id: string, name: string, fields: Record<string, string>): Promise<CodeProjectSecrets> {
  return normalizeSecrets(await json<CodeProjectSecrets>(await teamFetch(projectPath(id, `/secrets/${encodeURIComponent(name)}/value`), {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ fields }),
  })))
}

/** "Provide 2 required secrets: a, b" */
export function missingSecretsReason(missing: string[]): string {
  const n = missing.length
  return `Provide ${n} required secret${n === 1 ? '' : 's'}: ${missing.join(', ')}`
}

export async function deleteCodeProject(id: string): Promise<void> {
  const response = await teamFetch(projectPath(id), { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

export interface CodeBrowserStatus {
  state: string
  view_available: boolean
  proxy_url: string
}

/** Starts (or reuses) the session's container browser for the Browser tab. */
export async function startCodeBrowser(id: string): Promise<CodeBrowserStatus> {
  return json<CodeBrowserStatus>(await teamFetch(`/api/code/sessions/${encodeURIComponent(id)}/browser`, { method: 'POST' }))
}

/** Container browser (KasmVNC) status of a Code Cloud session (owner-checked). */
export async function fetchCodeBrowserStatus(id: string): Promise<CodeBrowserStatus> {
  return json<CodeBrowserStatus>(await teamFetch(`/api/code/sessions/${encodeURIComponent(id)}/browser`))
}

/** Shared git view of a project session (terminal, agent and UI agree). */
export interface CodeGitStatus {
  linked: boolean
  repoUrl?: string
  branch?: string
  head?: string
  ahead: number
  behind: number
  dirty: number
  tracking: boolean
  message?: string
  /** Whether the caller has a stored GitHub sign-in. */
  githubConnected?: boolean
  /** GitHub host of the project (normalized web URL). */
  gitHost?: string
  /** The project's default branch (the usual pull request base). */
  defaultBranch?: string
}

async function gitJSON(response: Response): Promise<CodeGitStatus> {
  // Sync conflicts (diverged, needs pull) come back as 409 with the status
  // and a message, so the header can still show ahead/behind.
  if (response.status === 409) {
    const body = await response.json().catch(() => null) as (CodeGitStatus & { error?: string }) | null
    if (body && typeof body.ahead === 'number') throw Object.assign(new Error(body.message || 'Sync failed'), { status: body })
    throw new Error(body?.error || 'Sync failed')
  }
  return json<CodeGitStatus>(response)
}

export async function fetchCodeGitStatus(id: string): Promise<CodeGitStatus> {
  return json<CodeGitStatus>(await teamFetch(sessionPath(id, '/git')))
}

export async function pushCodeSession(id: string, message?: string): Promise<CodeGitStatus> {
  return gitJSON(await teamFetch(sessionPath(id, '/git/push'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(message ? { message } : {}),
  }))
}

export async function pullCodeSession(id: string): Promise<CodeGitStatus> {
  return gitJSON(await teamFetch(sessionPath(id, '/git/pull'), { method: 'POST' }))
}

/** A GitHub pull request of a session's branch. */
export interface CodeGitPR {
  number: number
  url: string
  title?: string
  state: string
  draft?: boolean
  head: string
  base: string
  /** True when this request opened it (false: it was already open). */
  created: boolean
}

export interface CodeGitPRRequest {
  title?: string
  body?: string
  base?: string
  draft?: boolean
}

/** Open pull request of the session's current branch (null when none). */
export async function fetchCodeSessionPR(id: string): Promise<CodeGitPR | null> {
  const data = await json<{ pr: CodeGitPR | null }>(await teamFetch(sessionPath(id, '/git/pr')))
  return data?.pr ?? null
}

/** Pushes the current branch and opens (or returns the open) pull request. */
export async function createCodeSessionPR(id: string, req: CodeGitPRRequest): Promise<CodeGitPR> {
  const data = await json<{ pr: CodeGitPR }>(await teamFetch(sessionPath(id, '/git/pr'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  }))
  return data.pr
}

// ── Source control (Git tab) ────────────────────────────────────────────────

/** One changed path; index/worktree are porcelain status letters ('?' untracked). */
export interface CodeGitChange {
  path: string
  origPath?: string
  index: string
  worktree: string
}

export interface CodeGitChanges {
  repo: boolean
  branch?: string
  head?: string
  changes: CodeGitChange[]
  truncated?: boolean
}

export interface CodeGitCommit {
  sha: string
  short: string
  subject: string
  author: string
  date: string
  refs?: string
}

export interface CodeGitBranch {
  name: string
  current: boolean
  upstream?: string
}

function gitPath(id: string, op: string, params?: Record<string, string>): string {
  const query = params ? `?${new URLSearchParams(params).toString()}` : ''
  return `${sessionPath(id, `/git/${op}`)}${query}`
}

async function gitText(response: Response): Promise<string> {
  if (!response.ok) throw await errorFrom(response)
  return response.text()
}

async function gitWrite(id: string, op: string, body: Record<string, unknown> = {}): Promise<CodeGitChanges> {
  return json<CodeGitChanges>(await teamFetch(gitPath(id, op), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  }))
}

export async function fetchCodeGitChanges(id: string): Promise<CodeGitChanges> {
  const data = await json<CodeGitChanges>(await teamFetch(gitPath(id, 'changes')))
  return { ...data, changes: Array.isArray(data?.changes) ? data.changes : [] }
}

export async function fetchCodeGitDiff(id: string, path: string, staged: boolean): Promise<string> {
  return gitText(await teamFetch(gitPath(id, 'diff', { path, staged: staged ? '1' : '0' })))
}

export async function fetchCodeGitLog(id: string, limit = 50): Promise<CodeGitCommit[]> {
  const data = await json<CodeGitCommit[] | null>(await teamFetch(gitPath(id, 'log', { limit: String(limit) })))
  return Array.isArray(data) ? data : []
}

export async function fetchCodeGitShow(id: string, rev: string): Promise<string> {
  return gitText(await teamFetch(gitPath(id, 'show', { rev })))
}

export async function fetchCodeGitBranches(id: string): Promise<CodeGitBranch[]> {
  const data = await json<CodeGitBranch[] | null>(await teamFetch(gitPath(id, 'branches')))
  return Array.isArray(data) ? data : []
}

export const stageCodeGit = (id: string, paths: string[] | 'all') =>
  gitWrite(id, 'stage', paths === 'all' ? { all: true } : { paths })
export const unstageCodeGit = (id: string, paths: string[] | 'all') =>
  gitWrite(id, 'unstage', paths === 'all' ? { all: true } : { paths })
export const discardCodeGit = (id: string, paths: string[]) => gitWrite(id, 'discard', { paths })
export const commitCodeGit = (id: string, message: string, opts: { all?: boolean; amend?: boolean } = {}) =>
  gitWrite(id, 'commit', { message, ...opts })
export const checkoutCodeGit = (id: string, branch: string, create = false) => gitWrite(id, 'checkout', { branch, create })
export const initCodeGit = (id: string) => gitWrite(id, 'init')

// ── Services (named long-running processes in a session) ──────────────────

export type CodeServiceStatus = 'running' | 'exited' | 'stopped'
export type CodeServiceAction = 'start' | 'stop' | 'restart'

export interface CodeService {
  name: string
  status: CodeServiceStatus
  command: string
  pid?: number
  port?: number
  /** Unix seconds as a string. */
  startedAt?: string
  exitCode?: number
  /** Unix seconds as a string, when an exited service ended. */
  finishedAt?: string
  /** The Makefile target a make service runs. */
  target?: string
  kind?: 'make'
}

// ── Makefile targets (the session's runnable tasks and services) ──────────

export interface CodeMakeTarget {
  name: string
  description?: string
  pinned: boolean
  /** The last run of this target, if any. */
  service?: CodeService
}

export interface CodeMakeTargets {
  hasMakefile: boolean
  /** False when the environment has no make binary. */
  makeAvailable?: boolean
  file?: string
  targets: CodeMakeTarget[]
}

export async function fetchMakeTargets(sessionId: string): Promise<CodeMakeTargets> {
  const data = await json<CodeMakeTargets>(await teamFetch(sessionPath(sessionId, '/make/targets')))
  return { ...data, targets: data.targets ?? [] }
}

export async function runMakeTarget(sessionId: string, target: string): Promise<CodeService> {
  const data = await json<{ service: CodeService }>(await teamFetch(sessionPath(sessionId, `/make/targets/${encodeURIComponent(target)}/run`), { method: 'POST' }))
  return data.service
}

export async function setPinnedTargets(projectId: string, targets: string[]): Promise<CodeProject> {
  return json<CodeProject>(await teamFetch(`/api/code/projects/${encodeURIComponent(projectId)}/pinned-targets`, {
    method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ targets }),
  }))
}

export async function listCodeServices(id: string): Promise<CodeService[]> {
  const data = await json<{ services: CodeService[] | null }>(await teamFetch(sessionPath(id, '/services')))
  return data.services ?? []
}

export async function startCodeService(id: string, req: { name: string; command: string; cwd?: string; port?: number }): Promise<CodeService> {
  const data = await json<{ service: CodeService }>(await teamFetch(sessionPath(id, '/services'), {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(req),
  }))
  return data.service
}

export async function controlCodeService(id: string, name: string, action: CodeServiceAction): Promise<CodeService> {
  const data = await json<{ service: CodeService }>(await teamFetch(sessionPath(id, `/services/${encodeURIComponent(name)}/${action}`), { method: 'POST' }))
  return data.service
}

export async function fetchCodeServiceLogs(id: string, name: string, tail = 200): Promise<string> {
  const data = await json<{ log: string }>(await teamFetch(sessionPath(id, `/services/${encodeURIComponent(name)}/logs?tail=${tail}`)))
  return data.log ?? ''
}

// --- Process runs (Factory mode) --------------------------------------------
//
// Everything about the team, the work-item kinds and the rules comes from the
// run's frozen process pack (`run.pack`); nothing here names a role or kind.

export const CodeProcessRunStatus = {
  Running: 'running',
  WaitingUser: 'waiting_user',
  Paused: 'paused',
  Interrupted: 'interrupted',
  Failed: 'failed',
  Delivered: 'delivered',
  Cancelled: 'cancelled',
} as const
// eslint-disable-next-line no-redeclare -- const + type pair
export type CodeProcessRunStatus = typeof CodeProcessRunStatus[keyof typeof CodeProcessRunStatus]

export const CodeProcessItemStatus = {
  Open: 'open',
  Assigned: 'assigned',
  Active: 'active',
  Blocked: 'blocked',
  Done: 'done',
  Cancelled: 'cancelled',
} as const
// eslint-disable-next-line no-redeclare -- const + type pair
export type CodeProcessItemStatus = typeof CodeProcessItemStatus[keyof typeof CodeProcessItemStatus]

/** A track id declared by the run's pack ('' = let the server classify). */
export type CodeProcessTrack = string

export interface CodeProcessUsage {
  inputTokens: number
  outputTokens: number
  seconds: number
}

export interface CodeProcessFile {
  path: string
  /** null when the container is not running (unknown). */
  exists: boolean | null
}

export interface CodeProcessRole {
  id: string
  name: string
  description?: string
  /** The agent's brief: what it does and how (Markdown). */
  instructions?: string
  /** The agent's chosen model ('' / absent = Default). */
  provider?: string
  model?: string
}

export interface CodeProcessKind {
  id: string
  label: string
  prefix: string
  owner?: string
  work?: boolean
  review?: boolean
  clarification?: boolean
}

export interface CodeProcessPack {
  id: string
  name: string
  version: string
  digest: string
  roles: CodeProcessRole[]
  kinds: CodeProcessKind[]
  /** The pack's rules as plain sentences. */
  rules: string
  /** Approval gates the pack declares. */
  gates?: CodeProcessPackGate[]
}

export interface CodeProcessPackGate {
  id: string
  kind: string
  documents: string[]
  riskAtLeast?: string
  approver?: string
  blocks: string[]
}

export type CodeProcessGateStatus = 'pending' | 'approved' | 'changes_requested' | 'superseded'

export interface CodeProcessGateDoc {
  path: string
  exists: boolean
  /** An approval exists and this document differs from it. */
  changed?: boolean
  /** Nothing was approved for this gate yet. */
  new?: boolean
  /** The snapshot holds only the start of the document; the approval covers the whole file. */
  truncated?: boolean
}

/** An approval gate: documents the user approves before dependent work starts. */
export interface CodeProcessGate {
  id: string
  spec: string
  kind: string
  kindLabel: string
  item?: string
  status: CodeProcessGateStatus
  reason: string
  approver: string
  blocks: string[]
  documents: CodeProcessGateDoc[]
  raisedAt: string
  decidedAt?: string
  feedback?: string
}

export interface CodeProcessGateDetail {
  gate: CodeProcessGate
  documents: { path: string; exists: boolean; text: string; approvedText: string; truncated?: boolean }[]
}

export interface CodeProcessItem {
  id: string
  kind: string
  title: string
  detail?: string
  owner: string
  status: CodeProcessItemStatus
  parent?: string
  docs: CodeProcessFile[]
  loops: number
  answer?: string
  verdict?: string
  /** How often the Orchestrator interrupted this item's handoffs. */
  interrupts?: number
  /** Bot items handled outside the team (another Bot, a Code Cloud run). */
  external?: AgentExternalRef
  /** Bot work this item belongs to (unset: no work). */
  work?: string
}

export interface CodeProcessRoleState {
  /** Session for tasks with no work (Code Cloud: the role's only session). */
  sessionId?: string
  /** Bot only: session per work. */
  sessions?: Record<string, string>
  /** Bot only: the work the role last ran. */
  work?: string
  status: 'idle' | 'running' | 'failed'
  usage: CodeProcessUsage
  turns: number
}

/** The session to open for a role: its current work's session, else its single session. */
export function roleSessionId(st?: Pick<CodeProcessRoleState, 'sessionId' | 'sessions' | 'work'>): string {
  return (st?.work && st.sessions?.[st.work]) || st?.sessionId || ''
}

export interface CodeProcessHandoff {
  id: string
  role: string
  items: string[]
  /** Bot handoffs: the work they belong to. */
  work?: string
  status: 'pending' | 'running' | 'done' | 'failed'
  attempt: number
  report?: string
  summary?: string
  error?: string
  /** The last attempt was cut off by a server restart; the handoff re-runs. */
  interrupted?: boolean
  /** How many times a server restart cut this handoff off. */
  recoveries?: number
  /** Seconds since a running handoff's turn started. */
  elapsedSeconds?: number
  /** Latest sample of a running turn: recent tool calls and workspace changes. */
  progress?: { actions: string[]; changes?: string; updatedAt: string }
  /** How often the Orchestrator redirected this handoff, and the pending correction. */
  redirects?: number
  redirect?: string
  /** An Orchestrator interrupt that the running turn has not applied yet. */
  stopRequested?: 'redirect' | 'stop'
  /** The Orchestrator's reason for the pending interrupt. */
  stopReason?: string
}

export interface CodeProcessRefusal {
  rule: string
  reason: string
}

export interface CodeProcessRun {
  id: string
  version: number
  pack: CodeProcessPack
  request: string
  track: CodeProcessTrack
  flags: string[]
  feature: string
  featureDir: string
  branch?: string
  status: CodeProcessRunStatus
  waitingUser: boolean
  items: CodeProcessItem[]
  roles: Record<string, CodeProcessRoleState>
  handoffs: CodeProcessHandoff[]
  lastRefusal?: CodeProcessRefusal
  refusals: CodeProcessRefusal[]
  inbox: number
  orchTurns: number
  usage: CodeProcessUsage
  error?: string
  prUrl?: string
  delivered: boolean
  standalone: boolean
  startedAt: string
  updatedAt: string
  finishedAt?: string
  /** Set when the run was continued after a server restart. */
  recoveredAt?: string
  recoveries?: number
  /** Why an interrupted run cannot continue by itself. */
  interruptReason?: string
  /** Raised approval gates, in order. */
  gates?: CodeProcessGate[]
  pendingGates?: number
  /** The highest risk a role reported. */
  risk?: 'low' | 'medium' | 'high'
  /** Bot runs: the works, active first, newest activity first (Code Cloud: absent). */
  works?: CodeProcessWork[]
  /** Bot runs: deleted works whose files are not removed yet. */
  workCleanups?: CodeProcessWorkCleanup[]
  /** Bot runs: the folder agents save into (outputs/<work>/). */
  artifactsDir?: string
  /** Summary of the last delivery (kept when a follow-up reopens the run). */
  dossier?: CodeProcessDossier
  /** The run took over the session's conversation ("Take it from here"). */
  fromConversation?: boolean
}

/** A deleted Bot work whose files are not removed yet. */
export interface CodeProcessWorkCleanup {
  work: string
  attempts?: number
  lastError?: string
  nextAt?: string
  /** Retrying cannot help: waits for the user to fix and dismiss it. */
  blocked?: boolean
}

/** One work of a Bot run; its status comes from its tasks. */
export interface CodeProcessWork {
  id: string
  title: string
  status: 'active' | 'done'
  open: number
  done: number
  total: number
  /** Roles with a conversation in this work. */
  roles: string[]
  createdAt: string
  updatedAt: string
}

export type CodeProcessDossierOutcome = 'pull_request' | 'in_place'

/** The Delivery Dossier: what a delivered run did, by whom, time and tokens. */
export interface CodeProcessDossier {
  delivery: number
  request: string
  track: string
  pack: string
  packVersion: string
  packDigest: string
  outcome: CodeProcessDossierOutcome
  prUrl?: string
  summary?: string
  startedAt: string
  deliveredAt: string
  leadSeconds: number
  usage: CodeProcessUsage
  orchestrator: { turns: number; usage: CodeProcessUsage }
  roles?: { role: string; name: string; turns: number; usage: CodeProcessUsage }[]
  documents?: string[]
  items?: { id: string; kind: string; kindLabel: string; title: string; owner?: string; ownerName?: string; loops?: number; summary?: string; verdict?: string }[]
  itemsOmitted?: number
  cancelled?: number
  gates?: { id: string; kindLabel: string; status: CodeProcessGateStatus; decidedAt?: string; feedback?: string }[]
  risk?: 'low' | 'medium' | 'high'
  refusals?: number
  recoveries?: number
  interrupts?: number
}

export interface CodeProcessHistoryItem {
  id: string
  request: string
  status: CodeProcessRunStatus
  prUrl?: string
  finishedAt?: string
  dossier?: CodeProcessDossier
}

export interface CodeProcessView {
  run: CodeProcessRun | null
  history: CodeProcessHistoryItem[]
}

export interface StartCodeProcessRequest {
  /** Required unless fromConversation (then it defaults to the last user message). */
  request?: string
  /** Take over the session's conversation ("Take it from here (Factory)"). */
  fromConversation?: boolean
  track?: CodeProcessTrack
  packId?: string
  scripted?: boolean
  /** Model for this Factory run (persisted as the session's factory pin). */
  provider?: string
  model?: string
}

function normalizeRun(run: CodeProcessRun | null | undefined): CodeProcessRun | null {
  if (!run) return null
  return {
    ...run,
    pack: { ...run.pack, roles: run.pack?.roles ?? [], kinds: run.pack?.kinds ?? [], rules: run.pack?.rules ?? '' },
    items: (run.items ?? []).map(it => ({ ...it, docs: it.docs ?? [] })),
    roles: run.roles ?? {},
    handoffs: run.handoffs ?? [],
    refusals: run.refusals ?? [],
    flags: run.flags ?? [],
  }
}

function normalizeProcessView(view: CodeProcessView | null): CodeProcessView {
  return { run: normalizeRun(view?.run), history: Array.isArray(view?.history) ? view!.history : [] }
}

export async function startCodeProcess(sessionId: string, req: StartCodeProcessRequest): Promise<CodeProcessView> {
  return normalizeProcessView(await json<CodeProcessView>(await teamFetch(sessionPath(sessionId, '/process'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })))
}

export async function getCodeProcess(sessionId: string): Promise<CodeProcessView> {
  return normalizeProcessView(await json<CodeProcessView>(await teamFetch(sessionPath(sessionId, '/process'))))
}

async function processAction(sessionId: string, action: 'pause' | 'continue' | 'cancel'): Promise<CodeProcessView> {
  return normalizeProcessView(await json<CodeProcessView>(await teamFetch(sessionPath(sessionId, `/process/${action}`), { method: 'POST' })))
}

export const pauseCodeProcess = (sessionId: string) => processAction(sessionId, 'pause')
export const continueCodeProcess = (sessionId: string) => processAction(sessionId, 'continue')
export const cancelCodeProcess = (sessionId: string) => processAction(sessionId, 'cancel')

/** A gate with its documents' snapshot and the currently approved text. */
export async function getCodeProcessGate(sessionId: string, gateId: string): Promise<CodeProcessGateDetail> {
  const d = await json<CodeProcessGateDetail>(await teamFetch(sessionPath(sessionId, `/process/gates/${encodeURIComponent(gateId)}`)))
  return { gate: d.gate, documents: Array.isArray(d.documents) ? d.documents : [] }
}

/** The user's decision on a gate (409 when it was already decided). */
export async function decideCodeProcessGate(
  sessionId: string,
  gateId: string,
  body: { decision: 'approve' | 'request_changes'; feedback?: string },
): Promise<CodeProcessView> {
  return normalizeProcessView(await json<CodeProcessView>(await teamFetch(sessionPath(sessionId, `/process/gates/${encodeURIComponent(gateId)}`), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })))
}

/** Pending approval gates of a run. */
export function pendingGates(run: CodeProcessRun | null | undefined): CodeProcessGate[] {
  return (run?.gates ?? []).filter(g => g.status === 'pending')
}

/** True while the run has not reached a final state. */
export function processActive(status: CodeProcessRunStatus | undefined): boolean {
  return status === 'running' || status === 'waiting_user' || status === 'paused' || status === 'interrupted'
}

/** Display name of a role (the raw id when the pack does not know it). */
export function processRoleName(pack: CodeProcessPack | undefined, id: string): string {
  return pack?.roles.find(r => r.id === id)?.name || id
}

/** Label of an item kind (the raw id when the pack does not know it). */
export function processKindLabel(pack: CodeProcessPack | undefined, id: string): string {
  return pack?.kinds.find(k => k.id === id)?.label || id
}

export interface CodeProcessTrackInfo {
  id: string
  description: string
}

export interface CodeProcessPackInfo {
  id: string
  name: string
  /** Built into Astonish (read-only in Process Studio). */
  builtin?: boolean
  version: string
  description?: string
  digest: string
  tracks: CodeProcessTrackInfo[]
}

export interface CodeProcessPacks {
  packs: CodeProcessPackInfo[]
  defaultPackId: string
}

/** The process packs a run can use (tracks come from the pack); with a project, only those it offers. */
export async function listCodeProcessPacks(projectId?: string): Promise<CodeProcessPacks> {
  const q = projectId ? `?projectId=${encodeURIComponent(projectId)}` : ''
  const v = await json<CodeProcessPacks>(await teamFetch(`/api/code/process/packs${q}`))
  return { packs: (v?.packs ?? []).map(p => ({ ...p, tracks: p.tracks ?? [] })), defaultPackId: v?.defaultPackId ?? '' }
}

// ── Process Studio (team process library) ──────────────────────────

const LIBRARY_API = '/api/code/processes'

export type CodePackRuleType = 'requires' | 'owner' | 'blocked_parent' | 'exclusive' | 'loop_limit' | 'interrupt_limit' | 'deliver_requires'
export type CodePackRisk = 'low' | 'medium' | 'high'

export interface CodePackRole {
  id: string
  name: string
  description?: string
  instructions: string
  /** Provider for `model` ('' / absent = the system default). */
  provider?: string
  model?: string
  capabilities?: string[]
  ownsDocs?: string[]
  toolGroups?: string[]
  memory?: 'session' | 'shared'
}

export interface CodePackKind {
  id: string
  label: string
  prefix: string
  owner?: string
  clarification?: boolean
  anyOwner?: boolean
  produces?: string
  work?: boolean
  review?: boolean
}

export interface CodePackRule {
  type: CodePackRuleType
  kind?: string
  needs?: string[]
  whenFlag?: string
  unlessKind?: string[]
  satisfiedByPrior?: boolean
  capability?: string
  max?: number
  allDone?: string[]
  reviewAfterWork?: boolean
  noBlocked?: boolean
  atLeastOne?: string[]
  reason?: string
}

export interface CodePackGate {
  id: string
  kind: string
  documents?: string[]
  riskAtLeast?: CodePackRisk
  approver?: string
  blocks?: string[]
  reason?: string
}

/** A full process pack (Process Studio's editable document). */
export interface CodePackDoc {
  schema: number
  id: string
  name: string
  version: string
  description?: string
  maxLoops?: number
  roles: CodePackRole[]
  kinds: CodePackKind[]
  findingsKind?: string
  blockedKind?: string
  flags?: { id: string; description: string }[]
  tracks: CodeProcessTrackInfo[]
  rules: CodePackRule[]
  gates?: CodePackGate[]
  playbook: string
  delivery?: string
  artifactsDir?: string
  library?: { forkedFrom?: string; createdBy?: string; updatedBy?: string }
}

export interface CodeLibraryProjectRef { id: string; name: string }

/** A process in the Process Studio library. */
export interface CodeLibraryPack {
  id: string
  name: string
  version: string
  description?: string
  digest: string
  builtin: boolean
  editable: boolean
  forkedFrom?: string
  createdBy?: string
  updatedBy?: string
  tracks: CodeProcessTrackInfo[]
  roles: number
  kinds: number
  gates: number
  availableIn: CodeLibraryProjectRef[]
  defaultIn: CodeLibraryProjectRef[]
}

export interface CodeLibraryDetail {
  pack: CodePackDoc
  yaml: string
  view: CodeLibraryPack
  /** The pack's rules as plain sentences. */
  rules: string
}

function normalizeLibraryPack(p: CodeLibraryPack): CodeLibraryPack {
  return { ...p, tracks: p.tracks ?? [], availableIn: p.availableIn ?? [], defaultIn: p.defaultIn ?? [] }
}

function normalizePackDoc(p: CodePackDoc): CodePackDoc {
  return { ...p, roles: p.roles ?? [], kinds: p.kinds ?? [], rules: p.rules ?? [], gates: p.gates ?? [], flags: p.flags ?? [], tracks: p.tracks ?? [], playbook: p.playbook ?? '' }
}

function normalizeLibraryDetail(d: CodeLibraryDetail): CodeLibraryDetail {
  return { ...d, pack: normalizePackDoc(d.pack), view: normalizeLibraryPack(d.view) }
}

function libraryPath(id: string, suffix = ''): string {
  return `${LIBRARY_API}/${encodeURIComponent(id)}${suffix}`
}

const jsonInit = (method: string, body: unknown): RequestInit => ({
  method,
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body),
})

/** Built-in processes first, then the team's. 503 outside a team workspace. */
export async function listCodeLibrary(): Promise<CodeLibraryPack[]> {
  const v = await json<{ packs: CodeLibraryPack[] | null }>(await teamFetch(LIBRARY_API))
  return (v?.packs ?? []).map(normalizeLibraryPack)
}

export async function getCodeLibraryPack(id: string): Promise<CodeLibraryDetail> {
  return normalizeLibraryDetail(await json<CodeLibraryDetail>(await teamFetch(libraryPath(id))))
}

/** Forks a process ({from}) or imports one ({yaml}) under a new id. */
export async function createCodeLibraryPack(body: { from?: string; yaml?: string; id: string; name?: string; description?: string }): Promise<CodeLibraryDetail> {
  return normalizeLibraryDetail(await json<CodeLibraryDetail>(await teamFetch(LIBRARY_API, jsonInit('POST', body))))
}

/** Saves a process; 409 when it changed since digest, 400 with the field path when invalid. */
export async function updateCodeLibraryPack(id: string, body: { pack?: CodePackDoc; yaml?: string; digest: string }): Promise<CodeLibraryDetail> {
  return normalizeLibraryDetail(await json<CodeLibraryDetail>(await teamFetch(libraryPath(id), jsonInit('PUT', body))))
}

export interface CodeLibraryValidation {
  ok: boolean
  error?: string
  pack?: CodePackDoc
  yaml?: string
  rules?: string
}

/** Parses and validates a pack without saving it. */
export async function validateCodeLibraryPack(body: { pack?: CodePackDoc; yaml?: string }): Promise<CodeLibraryValidation> {
  const v = await json<CodeLibraryValidation>(await teamFetch(`${LIBRARY_API}/_validate`, jsonInit('POST', body)))
  return v.pack ? { ...v, pack: normalizePackDoc(v.pack) } : v
}

export interface CodeLibraryProposal {
  ok: boolean
  error?: string
  summary?: string
  /** One plain sentence per proposed change. */
  changes?: string[]
  /** The draft with the changes applied (validated, not saved). */
  pack?: CodePackDoc
  yaml?: string
}

/** Asks the model to change the draft as described; returns a validated proposal (nothing is saved). */
export async function assistCodeLibraryPack(body: { pack: CodePackDoc; request: string }): Promise<CodeLibraryProposal> {
  const v = await json<CodeLibraryProposal>(await teamFetch(`${LIBRARY_API}/_assist`, jsonInit('POST', body)))
  return v.pack ? { ...v, pack: normalizePackDoc(v.pack) } : v
}

/** Deletes a team process; 409 while projects use it or when it changed. */
export async function deleteCodeLibraryPack(id: string, digest: string): Promise<void> {
  const response = await teamFetch(`${libraryPath(id)}?digest=${encodeURIComponent(digest)}`, { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

export function codeLibraryYamlUrl(id: string): string {
  return libraryPath(id, '/yaml')
}

/** Downloads a process as <id>.yaml. */
export async function downloadCodeLibraryYaml(id: string): Promise<void> {
  const response = await teamFetch(codeLibraryYamlUrl(id))
  if (!response.ok) throw await errorFrom(response)
  await saveWorkspaceBlob(await response.blob(), `${id}.yaml`)
}
