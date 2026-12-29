# Agent Plugins

Status: **Implemented.** This is the authoritative description of the Plugins subsystem. It replaces the former MCP Store and the earlier design proposal.

## Overview

Astonish is a client of the [Agent Plugins](https://agent-plugins.org) standard. It accepts spec versions 1.0.0 and 1.1.0. A plugin is a portable package of skills, MCP servers and other components. Plugins are distributed through git-hosted **marketplaces**.

There are three layers, and each is stored separately:

1. **Sources.** Admins choose which marketplaces are synced. There are platform marketplaces and org marketplaces.
2. **Policy.** Admins set each plugin's availability (`blocked` or `available`). Org admins can also hide a platform plugin inside their org.
3. **User state.** Each user enables the available plugins they want.

Plugins are never written into the MCP server or skill tables. At chat time, the requesting user's enabled plugins are turned into a read-only skill tier and a set of `plg_*` MCP servers.

```
admin: Settings ▸ Platform|Org ▸ Plugins ── enable/sync ──▶ pkg/plugins/service Syncer
   (platform: superadmin | org: org owner/admin)           │ GitHub tarball @SHA → validate → package(sha256)
                                                           ▼
          platform_* / org_* plugin tables (marketplaces, plugins, packages, overrides)
user: Settings ▸ Personal ▸ Plugins ▸ Enable (+ sign-in) ─▶ personal plugin_enablements
                                                           ▼
chat request ─▶ service.BuildContributions = enabled ∩ available ∩ not hidden
     ├─▶ SkillStores.Plugin ─▶ skill index + skill_lookup (files from the local package cache)
     └─▶ MCP config plg_* ─▶ remote: streamableHTTP/sse (OAuth: Bearer {{CREDENTIAL:c:token}}) │ stdio: sandbox Connect → push+untar → PLUGIN_ROOT
```

## Package layout

| Package | Responsibility |
|---|---|
| `pkg/plugins` (`types.go`) | The shared normalised model: `CatalogEntry`, `SourceRef`, `Plugin`, `Interface`, `SkillInfo`, `MCPServerSpec`, format and transport constants, and `PluginKey` (`name@marketplace`). |
| `pkg/plugins/spec` | Hand-coded closed-schema validation (`ValidateAgentManifest`, `ValidName`), MCP parsing for both formats (`ParseMCP`), `ExpandPlaceholders` and `ContainedPath`. The reference JSON schemas are embedded in `spec/schemas/`. |
| `pkg/plugins/catalog` | Marketplace format detection (`Detect`) and catalog parsing. |
| `pkg/plugins/manifest` | `Load(pluginRoot)`: manifest lookup, skills, MCP, icons, unsupported components and `ExecFingerprint`. |
| `pkg/plugins/fetch` | GitHub `ResolveRef` (ref → 40-hex SHA) and `DownloadTarball` over HTTPS with a host allowlist. |
| `pkg/plugins/pkgarchive` | Safe tar.gz `Extract`, plus deterministic `Pack`, `Digest` and `Unpack`. |
| `pkg/plugins/service` | Marketplace sync, built-in seeding, availability and enablement resolution, the local package cache, the daily background sync, and runtime contributions. |
| `pkg/plugins/oauthclient` | Minimal OAuth 2.1 client for remote plugin MCP servers: discovery (RFC 9728, RFC 8414 / OIDC), dynamic client registration (RFC 7591), PKCE (RFC 7636), the code exchange with resource indicators (RFC 8707), and a guarded outbound HTTP client. `oauthtest` is a fake provider for tests. |
| `pkg/api/plugins_handlers.go` | The REST API, with scope authorization and audit. |
| `pkg/api/plugins_oauth_admin.go`, `pkg/api/plugins_oauth_connect.go` | Admin sign-in client settings, and the per-user sign-in flow (start, callback relay, complete, disconnect). |
| `pkg/sandbox/plugin_bundle.go` | Puts a plugin package inside the sandbox before a stdio server starts. |

See `pkg/plugins/AGENTS.md` for the invariants that contributors must keep.

## Supported formats

### Marketplace catalogs

`catalog.Detect` checks the formats in this order and uses the first one found:

| Format | Catalog file | Typical plugin manifest |
|---|---|---|
| Codex | `.agents/plugins/marketplace.json` | `plugins/<n>/.codex-plugin/plugin.json` |
| Copilot | `.github/plugin/marketplace.json` | `plugins/<n>/plugin.json` (Agent Plugins, at the plugin root) |
| Claude | `.claude-plugin/marketplace.json` | `plugins/<n>/.claude-plugin/plugin.json` |

Catalog `source` values are normalised into one `SourceRef` shape:
- Codex: `{source:"local",path}`, `{source:"url",url}`, `{source:"git-subdir",url,path}`
- Copilot: a plain path string, or `{source:"github",repo,path?,ref?,sha?}`

### Manifest lookup order

`manifest.Load` looks in this order. The first file found wins, and the files are **not** merged:

1. `plugin.json` (Agent Plugins, authoritative)
2. `.codex-plugin/plugin.json`
3. `.claude-plugin/plugin.json`

Display metadata comes from Codex `interface.*` (display name, short and long descriptions, category, brand colour, logo, capabilities, default prompts), from the Agent Plugins `displayName` and `assets/icon.png`, or from the Copilot `extensions["com.github.copilot"].logo`. If none of these is present, the UI shows the plain `name` and `description` with a monogram tile.

### MCP formats

Agent Plugins `mcp.json` requires `type` to be `stdio`, `streamable-http` or `sse`. Codex and Claude `.mcp.json` files have no `type`, and they use `"http"`, `env_vars` and `oauth_resource`. `spec.ParseMCP` converts both into `plugins.MCPServerSpec`. Servers that declare headers or OAuth are flagged with `HasHeaders` or `NeedsOAuth`. The parser keeps the declared OAuth hints: `oauth_resource` (`OAuthResource`) and scopes from an `oauth` object (`{"scopes":[…]}` or `{"scope":"a b"}`, `OAuthScopes`). Remote OAuth servers without other headers are mounted once the user signs in (see [Sign-in](#sign-in)). Servers that declare any other headers are listed but never mounted.

## Fetch and packaging security

- **GitHub tarballs only, at a resolved SHA.** The ref is resolved to a 40-hex commit SHA first, and the tarball is downloaded for that exact SHA. Only `api.github.com`, `codeload.github.com` and `github.com` are allowed. Tests can point `fetch.Client{APIBase, CodeloadBase}` at an `httptest` server.
- **No repository code runs.** Sync never calls a git binary, git hooks, npm or pip scripts, or plugin commands. Loading a manifest only reads files.
- **Schemas are embedded.** Validation is hand-coded, and the JSON schemas are never fetched at runtime.
- **Caps.** Archives are limited by `pkgarchive.DefaultLimits`: 200 MiB total, 20 MiB per file, 20,000 files and a path depth of 32. A packed plugin may be at most 50 MiB (`MaxPackageBytes`). Exceeding a limit fails with `ErrLimit`.
- **Containment.** `pkgarchive.Extract` rejects absolute and `..` entries. It drops symlinks that point outside the plugin, hardlinks and device files, and it clamps file modes to 0644 or 0755. Every manifest, component and icon path goes through `spec.ContainedPath`. A bad manifest path rejects the whole plugin. A bad component path disables only that component and records a warning.
- **Icons.** Only PNG, JPEG or WebP icons up to 256 KB are accepted, and they are stored as data URIs. SVG is never rendered.
- **Deterministic packages.** Each plugin directory is repacked into a byte-deterministic tar.gz: paths are sorted, mtime, uid and gid are zero, and modes are clamped. The package's `sha256:<hex>` digest is its storage key. Packages are stored in the database (`*_plugin_packages`), so every pod in a multi-pod Kubernetes deployment can read them.
- **Per-pod cache.** `service.PackageCache` (`<config dir>/plugins/packages/<hex>/`, with a `.ready` marker) unpacks packages on demand from the database. It is content-addressed and guarded by singleflight. It serves skill files and cached plugin roots.
- **GitHub token.** A platform marketplace can name a platform secret (`token_secret`) to use as a GitHub token. Org marketplaces never use a token.

## Data model

All of this lives in Ent schemas under `ent/<scope>/schema`. The Go types and interfaces are in `pkg/store/plugins.go`. The stores are exposed through optional provider interfaces (`PlatformPluginProvider`, `OrgPluginProvider`, `PersonalPluginProvider`), so the core `PlatformBackend`, `OrgDataStore` and `PersonalDataStore` interfaces did not change.

| Scope | Table | Purpose |
|---|---|---|
| platform | `platform_plugin_marketplaces` | name (unique), display_name, repo, ref, content_ref, path, builtin, enabled, token_secret, format, resolved_sha, last_sync_at, last_error, plugin_count, created_by |
| platform | `platform_plugins` | plugin_key (`name@marketplace`, unique), marketplace, name, version, digest, pending_digest, pending_reason, exec_fingerprint, pending_exec_fingerprint, status, status_error, availability, metadata (the normalised plugin JSON), cached_tools, updated_by |
| platform | `platform_plugin_packages` | digest (unique), size, data (the tar.gz bytes) |
| org | `org_plugin_marketplaces` | Same as the platform table, but without `token_secret` |
| org | `org_plugins` | Same as `platform_plugins` |
| org | `org_plugin_packages` | Same as `platform_plugin_packages` |
| org | `org_plugin_overrides` | plugin_key (unique), hidden, updated_by: an org admin hiding a platform plugin |
| platform | `platform_plugin_oauth_clients` | plugin_key + server_name (unique), mode (`dynamic`/`static`), client_id, encrypted client secret (platform master key), authorize_url, token_url, scopes, updated_by |
| org | `org_plugin_oauth_clients` | Same as the platform table; the secret is encrypted with the org data encryption key |
| personal | `plugin_enablements` | user_id + plugin_key (unique), scope (`platform`/`org`), enabled, variables (variable name → personal credential name; a connected OAuth server is recorded as `oauth:<server>` → credential name, `service.OAuthVariable`), cached_tools (tool lists of the user's signed-in servers) |

In personal SQLite mode the same tables live in the local database, and the single local user is both superadmin and org owner.

## Curation and enablement

- **Platform scope.** Superadmins manage platform marketplaces, availability and update approval. Platform plugins are offered to every org and team.
- **Org scope.** Org owners and admins manage the org's own marketplaces and plugins, which only that org can see. Marketplace names are unique across scopes in both directions: an org marketplace cannot take a platform name, and a new platform marketplace cannot take a name any organization uses. Org admins can also hide platform plugins offered to their org (`org_plugin_overrides.hidden`); hiding a plugin that is blocked or in a disabled marketplace is refused (404), un-hiding is always allowed. Org admins never see or manage platform marketplaces.
- **Availability** is `blocked` (the default for every new plugin) or `available`. The `policy`, `installation` and `authentication` fields in a repository catalog are ignored. Only admins decide availability, as in ChatGPT.
- **Per-user enablement.** A user enables or disables an available plugin. If a plugin declares variables (Codex `env_vars`), the user enters each value in the detail sheet. The server saves the value in the user's **personal credential store** under a generated name (`PluginCredentialName(key, variable)`), and the enablement row keeps only the variable → credential-name mapping. At runtime the stdio server's environment gets `{{CREDENTIAL:<name>:value}}`. There is no admin force-enable and no default-on or required mode.
- A user's effective set is: enabled by the user ∩ marketplace enabled ∩ availability `available` ∩ status not `invalid` ∩ has a served digest ∩ not hidden in the user's org.
- Every admin mutation (marketplace create, update, delete and sync, availability, approve-update, override) and every enable or disable is audit-logged.

## State machines

### Catalog entry (per plugin record)

| Status | Meaning | Entered when |
|---|---|---|
| `ok` | Valid; `digest` is the package being served | The sync loads, validates and packs it successfully |
| `invalid` | Manifest or packaging failed (`status_error` says why). Never offered to users. | A sync fails for this entry. If an earlier digest exists it is kept, but the plugin is not offered while it is invalid. |
| `removed_upstream` | The plugin is no longer in the source catalog ("No longer in source"). The record and its served package are kept. | A sync no longer finds the key |
| *pending review* (`ok` + `pending_digest`) | An update changes executable content. The last approved `digest` stays live. | The new `ExecFingerprint` differs from the approved one (`pending_reason` = exec) |

Transitions:
- New entry → `ok` (with `blocked` availability), or `invalid`.
- `ok` → same entry, new digest, same exec fingerprint → the update applies on sync. This covers skill-only and documentation changes.
- `ok` → exec fingerprint changes → pending review. An admin's `approve-update` (`service.ApproveUpdate`) moves `pending_digest` into `digest`.
- Any state → missing upstream → `removed_upstream`. If it reappears → `ok`.
- Any state → load error → `invalid`. When it loads again → `ok`.

`ExecFingerprint` covers the stdio server specs, the remote server endpoints (name, transport, URL, OAuth resource, headers flag) and every non-`*.md` file outside `skills/`, `assets/` and manifest files. Editing skill text therefore never needs re-approval, but changing executables does, and so does moving a remote server to another URL, because users' bearer tokens are sent there.

Marketplace sync is throttled to at most once every 60 seconds (`MinSyncInterval`) unless it is forced. "Sync now" forces a sync.

### User state (per effective plugin, `service.PluginState`)

| State | Meaning | Card control |
|---|---|---|
| `available` | Offered and not enabled | `+` Enable |
| `enabled` | Enabled, and every declared variable has a credential | ✓ (hover: Disable) |
| `needs_setup` | Enabled, but at least one variable has no stored credential, or at least one OAuth MCP server is not connected (`reason` = `sign_in_required`, `sign_in` lists the servers) | Finish setup / **Connect** |
| `disabled_by_admin` | The user enabled it, but it is no longer offered (blocked, hidden, invalid, or its marketplace is disabled). It contributes nothing. | Shown in the catalog as "Disabled by admin" |
| `unsupported` | Offered, but the plugin has no skills and no MCP server (`service.Usable` is false), for example a Codex plugin that only points at a hosted ChatGPT app connector (`.app.json`). `reason` names what it provides. Enable returns 409; an older enablement is kept (`user_enabled`) only so it can be disabled, and never reaches the runtime. | "Not available in Astonish" |

Enabling or disabling a plugin resets the user's chat agent, so the next message uses the change.

## Runtime seams

`service.BuildContributions(ctx, svc, RuntimeOptions)` computes what the requesting user's enabled plugins add to a chat runtime. A plugin that fails to materialise is logged and skipped. The contributions are attached to the context with `service.WithContributions`.

- **Skills.** `store.SkillStores.Plugin` is a read-only fourth tier next to Platform, Org and Team (`pkg/store/context.go`). Skills are named `<plugin>:<skill>`. The store feeds the skill index (`pkg/chatruntime`, `pkg/channels`) and `skill_lookup` (`pkg/tools/skill_lookup.go`), including auxiliary files. Files are read from the local package cache after a containment check and are capped at 1 MiB. Every mutating method returns `ErrPluginSkillReadOnly`. They are not listed in Settings ▸ Skills (the merged `GET /api/skills` excludes them); the plugin detail panel shows a plugin's skills, and `GET /api/skills?scope=plugin` returns them read-only.
- **MCP servers.** Each plugin server is merged in as `plg_<plugin>_<server>`, sanitised to `[a-z0-9_]` and at most 64 characters, with a hash suffix if names collide. `MergeMCP` never overrides an existing server name. Plugin servers are never written to the MCP tables.
  - Remote `streamable-http` servers use the `streamableHTTP` transport, and `sse` servers use `sse`. A connected OAuth server is mounted with `Env["Authorization"] = "Bearer {{CREDENTIAL:<cred>:token}}"` referencing the requesting user's own credential (`oauthServerConfig`). An OAuth server the user has not connected, and any server that declares other headers, is not mounted.
  - **Stdio servers run only in the sandbox.** If the sandbox is disabled they are left out, and the UI marks them "Requires sandbox". The runtime config carries a non-persisted `config.MCPServerConfig.Bundle` (`config.PluginBundle{Digest, Root, DataDir, Cwd, Load}`). Before the server starts, `backendMCPTransport.Connect` calls `sandbox.MaterializePluginBundle`. That function pushes the package to `/tmp`, unpacks it atomically to `/opt/astonish/plugins/<hex>` (with a `.ready` marker), and creates the per-user data directory `/var/lib/astonish/plugin-data/<hash>`. It only does this once per session and digest. `PLUGIN_ROOT` and `PLUGIN_DATA`, and the format-specific placeholders, are expanded in args and env. A `./` command and `cwd` are resolved against the plugin root.
  - `opt/astonish/plugins` is in `sandbox.DefaultSnapshotExcludes`, so plugin packages never end up in environment snapshots.
- **Cached tools.** Discovered tool schemas let later sessions know the tools without starting the server. Servers without sign-in store them on the catalog entry (`cached_tools`, through `PluginCatalogStore.SetCachedTools`). Signed-in (OAuth) servers are discovered with the user's own token and may return personalised lists (workspace, project or account names), so their tools are stored in that user's enablement (`plugin_enablements.cached_tools`) and never on the shared record (`service.cachedToolsFor`, `pluginUserToolCacheStore`). A new sign-in or a disconnect clears them, and a discovery finishing after the user disconnected or switched credential is dropped.
- **Who gets plugins.** Only interactive executions for a user get them: Studio chat, channels and progressive skill APIs. Team-owned runtimes (team bots, scheduled jobs, fleets) get no plugins, because enablement is per user. Local Code-mode TUI sessions without the daemon have no plugins.

## REST API

These routes are registered in `pkg/api/plugins_handlers.go`. Admin routes take `?scope=platform|org`. Platform scope needs a superadmin, and org scope needs an org owner or admin.

| Method | Route | Purpose |
|---|---|---|
| GET | `/api/plugins` | The caller's effective catalog, with state and reason |
| GET | `/api/plugins/skills` | Skills from the caller's enabled plugins |
| GET | `/api/plugins/{key}` | Plugin detail, including components and source |
| POST | `/api/plugins/{key}/enable` | Enable, with optional variable → credential mapping |
| POST | `/api/plugins/{key}/disable` | Disable |
| GET | `/api/plugins/admin/marketplaces` | List marketplaces in a scope |
| POST | `/api/plugins/admin/marketplaces` | Add a marketplace (`owner/repo`, optional ref and path) |
| PATCH | `/api/plugins/admin/marketplaces/{name}` | Update or enable/disable a marketplace. Enabling triggers a sync. |
| DELETE | `/api/plugins/admin/marketplaces/{name}` | Remove a marketplace and its plugins |
| POST | `/api/plugins/admin/marketplaces/{name}/sync` | Sync now (forced) |
| GET | `/api/plugins/admin/catalog` | All catalog entries in a scope, with status and availability |
| PUT | `/api/plugins/admin/catalog/{key}/availability` | Set `blocked` or `available` |
| POST | `/api/plugins/admin/catalog/{key}/approve-update` | Approve a pending executable update |
| GET | `/api/plugins/admin/overrides` | The org's overrides of platform plugins |
| PUT | `/api/plugins/admin/overrides/{key}` | Hide or unhide a platform plugin in the org |
| GET | `/api/plugins/admin/catalog/{key}/oauth` | Sign-in settings of a plugin's OAuth MCP servers, plus the redirect URI to register with the provider. Secrets are reported only as `has_secret`. |
| PUT | `/api/plugins/admin/catalog/{key}/oauth/{server}` | Save sign-in settings: `mode` (`dynamic`/`static`), `client_id`, write-only `client_secret` (or `clear_secret`), optional `authorize_url`/`token_url` (https, or loopback http), `scopes` |
| DELETE | `/api/plugins/admin/catalog/{key}/oauth/{server}` | Remove sign-in settings |
| POST | `/api/plugins/{key}/oauth/start` | Start sign-in for one server (`{server?}`, defaults to the first unconnected one) → `{authorize_url, state, server}`; 409 `oauth_client_required` when no client is available |
| GET | `/api/plugins/oauth/callback` | Public relay page the provider redirects to |
| POST | `/api/plugins/{key}/oauth/complete` | `{state, code}` or `{state, error}` → the plugin state |
| DELETE | `/api/plugins/{key}/oauth/{server}` | Disconnect: remove the user's tokens for that server |

## Built-in marketplaces and background sync

`service.SeedBuiltins` inserts any missing built-in marketplace at startup, with `builtin=true` and `enabled=false`. It never modifies existing rows.

| Name | Display name | Repo | Notes |
|---|---|---|---|
| `openai-curated` | OpenAI Plugins | `openai/plugins` | ref `main` |
| `openai-community` | OpenAI Community Plugins | `openai/community-plugins` | ref `main` |
| `awesome-copilot` | Awesome Copilot | `github/awesome-copilot` | catalog on `main`, content from the `marketplace` branch (`content_ref`) |

`service.StartBackgroundSync` (started by the daemon) syncs every enabled platform marketplace and every enabled org marketplace once a day. The first run happens after a 2-minute delay, and each marketplace sync has a 10-minute timeout.

## Where plugins appear

Plugins live in Settings. There is no top-bar entry. Legacy `#/plugins`, `#/plugins/skills`, `#/plugins/manage` and `#/plugins/p/<key>` links are parsed only so they can redirect to `#/settings/plugins[/<key>]`.

| Settings view | Who | Content |
|---|---|---|
| **Personal ▸ Plugins** (`plugins`) | Every user | The catalog only (`PluginsView`, settings-embedded): debounced search, category sections of compact cards, and a detail sheet with Includes, Source, variables, per-server sign-in status (Connected + Disconnect, or "Sign-in required" + Connect) and Enable/Disable. No management controls; admins get a link to their management view in the empty state. |
| **Organization ▸ Plugins** (`org-plugins`) | Org owners and admins | `OrgPluginsAdmin`: org marketplaces, the org plugin table (availability, Review update, Sign-in settings), and **Inherited from platform** (`InheritedPlatformPlugins`), which lists each platform plugin read-only with a "Hide in this organization" switch backed by the overrides API. No platform controls. |
| **Platform ▸ Plugins** (`platform-plugins`) | Superadmins | `PlatformPluginsAdmin`: platform marketplaces and the platform plugin table (availability, Review update, Sign-in settings). |

**Sign-in settings** (`PluginOAuthSettingsDialog`) let an admin choose automatic registration or a specific client, enter the client ID, a write-only secret, optional URLs and scopes, and copy the redirect URL to register with the provider. Skills from enabled plugins are shown read-only in Settings ▸ Skills. In personal SQLite mode the single local user sees all three views.

The components are in `web/src/components/plugins/`.

## Sign-in

Remote plugin MCP servers that need OAuth (`service.IsOAuthServer`: `NeedsOAuth`, no other headers, `streamable-http` or `sse`) are connected per user. The authenticated Studio tab brokers the flow, so it works across pods without shared session state.

```
Enable ─▶ needs_setup (sign_in_required, sign_in: [servers])
popup ─▶ POST /api/plugins/{key}/oauth/start ─▶ discovery ─▶ admin client | cached / dynamic registration
      ─▶ provider consent ─▶ GET /api/plugins/oauth/callback (relay) ─postMessage─▶ opener
opener ─▶ POST /api/plugins/{key}/oauth/complete ─▶ PKCE exchange ─▶ personal credential (oauth_authorization_code)
```

- **Which servers need sign-in.** A server needs sign-in when its manifest declares OAuth (`oauth`, `oauth_resource`), or when it is *detected*: many manifests (for example Cloudflare's `{"type":"http","url":"https://mcp.cloudflare.com/mcp"}`) declare nothing. `oauthclient.RequiresSignIn` sends an unauthenticated MCP initialize; a `401` with a `Bearer` `WWW-Authenticate` challenge marks the server `NeedsOAuth` and `SignInDetected` (`service.DetectSignIns`). Probes use the SSRF-guarded client, are bounded (8 s each, 8 in parallel) and run during every sync (`Syncer.Probe`; a detection on an unchanged server is carried over without probing) and again on Enable (`service.RefreshSignIns`, persisted on the catalog record), so a server that starts requiring OAuth after the last sync still opens the sign-in. A probe error leaves the server unchanged.
- **Discovery** (`oauthclient.Discover`):
  1. An unauthenticated MCP initialize POST, whose 401 `WWW-Authenticate` may name `resource_metadata`.
  2. Otherwise `<origin>/.well-known/oauth-protected-resource<path>`, then the same without the path (RFC 9728).
  3. The first `authorization_servers` entry (or the server origin) is the issuer. Its RFC 8414 metadata (path-insert form), then its OpenID configuration, supply the endpoints. Authorization and token endpoints are required, and S256 PKCE must be supported.

   Discovery rejects mix-ups: a protected-resource `resource` must be the server's origin or a path prefix of its URL (RFC 9728 §3.3), and the metadata `issuer` must equal the issuer it was fetched for (RFC 8414 §3.3). The issuer and every discovered endpoint must be https (http only on loopback), so a `javascript:` or `data:` authorize URL never reaches the browser; the Studio hook checks the scheme again before navigating the popup, and accepts relay messages only from its own popup.

  If discovery fails, a static admin client that sets both URLs is still usable.
- **Client choice**, per plugin server:
  1. Admin static config (`mode=static`). Its URLs override the discovered endpoints.
  2. A cached dynamically registered client (`mode=dynamic` with a client ID).
  3. RFC 7591 dynamic registration, when the server advertises a registration endpoint. The client is cached in the scope's client table.
  4. Otherwise 409 `oauth_client_required` ("Sign-in isn't configured for this plugin. Ask your administrator.").

  **Redirect URI.** When `storage.auth.oauth_server.issuer` (the public URL; set by the Helm chart) is configured, the redirect URI is always `<issuer origin>/api/plugins/oauth/callback` and the request `Host` is ignored (`api.SetPluginOAuthPublicOrigin`). Without it (local Studio), the redirect URI is derived from the request, and a dynamic registration is cached in the shared platform/org row only for loopback hosts; a non-loopback, caller-controlled `Host` gets a registration for that attempt only, so a member cannot overwrite the shared client.

  `oauth_server.issuer` is therefore required in production; the daemon logs a warning at startup in platform mode when it is missing.

  A cached dynamic client is reused only for the redirect URI it was registered with (`registered_redirect_uri`); opening a local Studio on another loopback origin (`localhost` vs `127.0.0.1`) registers again, because providers reject unregistered redirect URIs.

  Requested scopes: admin scopes, else the manifest's (`oauth.scopes`/`oauth.scope`, or Codex top-level `scopes`), else the `scope` of the server's 401 challenge. `offline_access` is added when the authorization server advertises it, so a refresh token is issued (`oauthclient.RequestScopes`).
- **Client config storage.** `platform_plugin_oauth_clients` and `org_plugin_oauth_clients`, behind the optional `store.PluginOAuthClientStore` providers. Platform secrets are encrypted with the master key, and org secrets with the org DEK. The API never returns a secret, only `has_secret`.
- **Start** generates `state` and a PKCE verifier. It saves the pending attempt (client, token URL, verifier, redirect URI, resource, scopes, 10-minute expiry) as an internal personal credential, `store.InternalCredentialPrefix + "plugin-oauth-pending-<state>"`. Internal credentials are never served by the credential API or agent tools, and never synced into the sandbox vault. The response carries only the authorize URL, the state and the server.
- **Callback** (`PluginOAuthCallbackHandler`) is public and does no work. It is a static page with a strict CSP (`default-src 'none'`, nonce script), `X-Frame-Options: DENY` and `Referrer-Policy: no-referrer`. Its script reads `location.search` and `postMessage`s `{type: "astonish-plugin-oauth", code, state}` to its opener at `window.location.origin` only. Query values are never rendered into HTML, and no cookie is read.
- **Complete** requires authentication. The state must belong to the calling user and be unexpired (otherwise "Sign-in expired. Try again."), and it is single-use. The code is exchanged with the server-side verifier; confidential clients authenticate with HTTP Basic. The tokens are saved as an `oauth_authorization_code` personal credential named `PluginOAuthCredentialName(key, server)`, i.e. `plugin-<name>-<marketplace>-oauth-<server>`. It also records the server URL it was granted for (`plugin_server_url`). A client secret (admin static client or confidential registration) is shared by every user, so it is **not** stored in that user-visible credential, which the credentials API serves and the sandbox vault contains: it goes to an internal record `store.PluginOAuthClientRecordName(<credential>)` (`astonish-internal:plugin-oauth-client-<credential>`) holding the client ID, secret and token URL, which only the daemon reads when it refreshes. The user-visible credential is owner-editable, so it decides nothing about where the secret goes: the record name is derived from the credential name (a `client_secret_ref` pointing anywhere else is ignored), and the refresh uses the record's client ID and token URL, never the credential's. Such refreshes always use the SSRF-guarded client. The credentials API (`SaveCredentialHandler`) and the agent `save_credential` tool refuse to set `client_secret_ref` / `plugin_server_url` or to overwrite a credential that carries them; users disconnect and reconnect instead. The enablement row stores the credential name and the bound server URL (`oauth-url:<server>`); if a plugin update moves the server elsewhere, or the sign-in has no URL binding, the connection counts as missing (`service.OAuthConnected`), the token is not mounted and the user signs in again. A provider error drops the attempt and leaves the plugin `needs_setup`.
- **Abandoned attempts.** Each start also removes the user's expired pending attempts, so abandoned sign-ins (which hold the client secret) do not linger.
- **Disconnect** (`DELETE …/oauth/{server}`) and **Disable** delete the credential and its client-secret record. Connects, disconnects and admin settings changes are audit-logged (`plugin.oauth_connect`, `plugin.oauth_disconnect`, `plugin.oauth_config`).
- **Outbound requests** go through `oauthclient.NewHTTPClient`: https only, no private, loopback, link-local, unspecified, CGNAT, IETF-assignment (`192.0.0.0/24`), benchmarking (`198.18.0.0/15`) or NAT64 (`64:ff9b::/96`) addresses (checked at dial time), every redirect re-checked (at most 5), bodies capped at 1 MB. Only tests allow loopback http.
- **Tool discovery.** After a sign-in (and on enable), `discoverPluginTools` lists the server's tools through the sandbox node, the same path tool calls use (`discoverRemoteMCPTools` in `pkg/api/mcp_remote_discovery.go`): a disposable session gets the requester's credential vault (OAuth tokens refreshed first), and the node expands the Authorization placeholder and talks only to the server's origin. Each discovery uses its own random session ID (`mcp-discover-<server>-<nonce>`): server and credential names are the same for every user, so a shared ID would let concurrent discoveries destroy each other's session or push one user's vault into another user's session. The tools are cached as described under Cached tools; without them the chat agent has nothing to offer. Without a sandbox, remote servers whose headers carry credential placeholders are not discovered (the daemon never expands them).
- **Runtime.** A connected server is mounted with `Authorization: Bearer {{CREDENTIAL:<cred>:token}}`. The placeholder stays symbolic on the daemon and is expanded only inside the sandbox node. Before each remote call, `runRemoteInSandbox` (`pkg/agent/lazy_mcp_toolset.go`) calls `refreshPlaceholderCredentials`, which resolves the referenced credentials through the request's credential store. An expired `oauth_authorization_code` token is refreshed with `credentials.RefreshAuthCodeTokenWithClient` (confidential clients use Basic auth with the referenced secret; public clients send `client_id` in the body); plugin credentials refresh through the SSRF-guarded client. Concurrent refreshes of one credential are single-flighted, because rotating refresh tokens are single-use. The rotated tokens are written back to the personal store before the credential vault is synced to the sandbox, but only if the credential still exists with the refresh token the refresh started from, so a disconnect during a refresh is not undone and a newer rotation is not overwritten. Users who have not connected get no server.
- **In chat.** Plugin servers are request-scoped MCP groups (`mcp:plg_…`, described as "Agent Plugin <key>"). They have no row in the MCP tables, so the platform MCP access gate (`isMCPServerAccessible`) admits a `plg_` server only when it is in the current request's MCP groups, which are built from the caller's own enablements. In managed Studio Chat compute the request toolsets are routed to the turn's admitted pool (through the `SanitizedToolset` wrapper), and the credential vault push is bound to the run (`sandbox.ClientRunContext`), because the Docker backend rejects operations without the run's dispatch token. A tool called without arguments is sent with `arguments: {}`; MCP servers reject `null`.
- **Sandbox vault.** Plugin sign-ins are refreshed only on the daemon, so `sessioncreds.Serialize` writes them with the access token only: refresh token, client ID, client secret, token URL and the managed binding fields are stripped. Third-party stdio plugin code in the same sandbox can therefore never take another plugin's refresh token. User-managed OAuth credentials are unchanged.
- **Code Cloud reuses a GitHub plugin's admin sign-in client.** When an offered plugin's OAuth MCP server has an admin static client with a secret that signs in at Code Cloud's GitHub host (`<GitHub>/login/oauth/authorize` as the admin authorize URL, or found by discovery), Code Cloud offers "Sign in with GitHub" and runs its own GitHub OAuth flow with that client, scopes `repo read:org` and PKCE, through the same callback page (`/api/code/github/oauth/start|complete`, [code-cloud.md](code-cloud.md)). Its token is separate and daemon-only (`astonish-internal:code-cloud-github`); the plugin's per-user credential is never read for Code Cloud and the client secret is never copied anywhere. Changing or removing the plugin's sign-in settings turns Code Cloud sign-in off (an attempt in progress gets `409`); existing Code Cloud connections stay.
- **Errors.** Plugin handlers log internal and upstream errors (store failures, discovery errors with probed URLs) and return a generic message with a `code` (`internal_error`, `upstream_error`).
- **Still unsupported:** servers that declare other headers, and sign-in for team-owned runtimes.

## Not supported

These are shown as "Not supported" in the detail sheet and never run:
- Hooks (`hooks.json`).
- Codex `.app.json` ChatGPT apps.
- Copilot agents and canvas extensions.
- Remote MCP servers that declare headers. They are listed but not mounted. (OAuth servers are supported; see [Sign-in](#sign-in).)
- Admin force-enable, `default_on` and `required` modes.
- Team-owned runtimes (team bots, scheduled jobs, fleets).

## Breaking changes (MCP Store removal)

- Plugin sign-ins are now bound to the server URL they were granted for. Sign-ins made before the binding existed count as not connected, so every user who connected a plugin signs in once more.
- `storage.auth.oauth_server.issuer` must be set to the public URL in production (the daemon warns when it is missing in platform mode).

- Adding remote server endpoints to `ExecFingerprint` changes the fingerprint of every plugin with remote MCP servers. Their next upstream update is held for review once, even when only text changed.

- `/api/mcp-store*` endpoints, `pkg/mcpstore`, `MCPStoreModal` and the `astonish tools store` CLI subcommands are removed. `GET /api/mcp-store` returns 404.
- Flow `mcp_dependencies` with `source: store` or `source: tap` are no longer installed automatically. The dependency panel says "Install this server manually in Settings ▸ Team ▸ MCP Servers". `inline` dependencies still work.
- The `mcps:` section in tap manifests is ignored, and a warning is logged once per tap. Taps still provide flows.
- No data migration is needed. MCP servers previously installed from the store are ordinary MCP server rows and keep working.

## Tests

- `go test ./pkg/plugins/... -count=1` covers the adapters, validation, containment, packaging and sync, using fixtures and a fake GitHub server.
- `go test ./pkg/api -run TestPluginsAcceptanceJourney -count=1` runs the controlled HTTP + SQLite + fake GitHub journey: superadmin and org curation, org isolation, per-user runtime contributions, and the 404 from the removed store.
- `go test ./pkg/api -run TestPluginsOAuthAcceptanceJourney -count=1` runs the controlled sign-in journey against the `oauthtest` fake provider without dynamic registration. It covers the superadmin's static client config; enable → `sign_in_required` → start → complete → `enabled`; the `plg_*` server mounted with the user's bearer placeholder; isolation from another user; and disconnect.
- `go test ./pkg/api -run TestPluginsOAuth -count=1` also covers dynamic registration, the 409 `oauth_client_required`, foreign and expired state, and the callback headers.
