# OAuth Authorization Architecture

## Purpose

Astonish needs a standards-based authorization boundary for machine clients, MCP hosts, delegated agents, and other relying parties without coupling execution security to any one human-login provider. The built-in OAuth authorization server issues Astonish credentials whose tenant, client, user, delegation, resource, and scope semantics Astonish controls. Those credentials are translated into the same canonical `execution.Principal` used by Studio, linked channels, A2A, code mode, and future transports.

This architecture deliberately separates two concerns:

1. **Upstream authentication** proves who a human is. Built-in email/password, SAP Cloud Identity Services (IAS), Keycloak, OIDC, and future SAML adapters belong here.
2. **Downstream authorization** grants an application or workload constrained access to Astonish. The built-in OAuth server belongs here and always issues Astonish-signed access tokens.

An external identity provider does not become an implicit Astonish token issuer. Astonish first validates the upstream login, resolves the user and tenant memberships, and then issues its own narrowly scoped credential. This prevents external claim vocabulary, key rotation, token lifetimes, and provider-specific policy from leaking into every execution surface.

## Upstream SSO device authorization

The `/api/auth/sso/*` login adapter is distinct from downstream OAuth grants. CLI initiation returns independent values: a high-entropy `device_code` used only for polling, a twelve-character hexadecimal `user_code` displayed in the terminal, and a verification URL containing an opaque session locator. Neither code appears in the verification URL or approval page. GET renders a warning and an empty code-entry form; it never starts CLI IdP authentication. The user must enter the code from their own terminal and submit a browser-cookie-bound CSRF token. One incorrect code invalidates that attempt, bounding online guessing. Cancellation leaves the flow unauthenticated until expiry.

Browser (`client_type: web`) initiation instead sets a per-session HttpOnly, SameSite=Lax, `Path=/` cookie. On HTTPS (direct TLS or `X-Forwarded-Proto: https`), the cookie uses the `__Host-` prefix (`__Host-astonish_sso_<hash>`) with `Secure` and no `Domain` attribute so sibling subdomains cannot plant a binding cookie; plain-HTTP unprefixed cookies (`astonish_sso_<hash>`) are accepted only on loopback hosts (`localhost`, `127.0.0.1`, `::1`), and ambiguous duplicate binding cookies are rejected. Both verification and callback require that initiating browser cookie. Browser sessions cannot return credentials through polling. Studio's existing same-origin initiation and navigation remain unchanged, including validated OAuth continuation.

Verification atomically rotates the public locator into a fresh OIDC state after approval, recording the approving browser binding. Callback requires this approval, the matching cookie, and an atomic state claim before exchanging an authorization code; an upstream IdP error (`error=access_denied`) from the authorized browser likewise claims the state and marks the session failed so the CLI stops polling immediately, while foreign error callbacks cannot invalidate a pending login. The upstream PKCE verifier is independently generated and never shared with the CLI or embedded in the URL. ID-token signature, issuer, audience and nonce checks remain unchanged. Successful CLI completion conditionally updates the pending, non-expired row matching the claimed state only after refresh-session persistence succeeds; redemption conditionally deletes the completed row so only one caller can receive it. Web completion consumes the row before setting authentication cookies. Failures never publish credentials. Device sessions expire after ten minutes.

Security metadata uses the existing platform device-session `result_data` JSON field, so no schema migration is required. Memory and SQL implementations provide the same atomic claim/consume contract; SQL conditional updates/deletes coordinate across replicas. API failure status maps to the existing database `error` enum. Pending sessions created before this change lack required metadata and fail closed; users must restart login. Deploy all API replicas together—mixed old/new servers are unsupported. Update CLI clients together with the server: new clients reject responses lacking `user_code`, and old clients cannot display the code required by the hardened server. Previously issued access/refresh tokens are not automatically revoked by this protocol change; operators investigating exploitation must revoke affected login sessions separately.

Human code entry and explicit device authorization mitigate remote phishing; they cannot protect a user who enters an attacker-supplied code despite the warning. See RFC 8628 sections 3.3 and 5.4.

## System boundary

```mermaid
flowchart LR
    Human[Human user] --> Login[Platform login/session]
    IdP[Built-in auth / IAS / Keycloak / future SAML] --> Login
    Login --> SessionValidator[OAuth session validator]

    Admin[Organization admin or owner] --> AdminAPI[OAuth administration API]
    AdminAPI --> OAuthStore[(Platform OAuth store)]

    Client[OAuth client / MCP host / agent] --> Protocol[OAuth protocol endpoints]
    SessionValidator --> Protocol
    Protocol --> OAuthStore
    Protocol --> Signer[Astonish signing key]
    Signer --> AccessToken[Astonish access token]

    AccessToken --> Validator[Strict bearer validator]
    Validator --> Principal[execution.Principal]
    Principal --> Authorizer[Capability authorizer]
    Authorizer --> Tenant[Scoped tenant services]
    Tenant --> MCP[/api/mcp]
```

### Owned components

| Concern | Implementation boundary |
|---|---|
| Protocol semantics and token issuance | `pkg/oauthserver` |
| OAuth persistence contract | `pkg/store/oauth_server.go` |
| Ent-backed platform persistence | `pkg/store/entstore/oauth_server.go`, `ent/platform/schema/oauth_*.go` |
| Public protocol route registration | `pkg/api/oauth_server_routes.go` |
| Superadmin administration routes | `pkg/api/oauth_admin_handlers.go` |
| Existing-session validation | `pkg/api/oauth_session.go` |
| Canonical identity and capability checks | `pkg/execution` |
| Protected MCP transport | `pkg/api/mcp_routes.go` |
| Daemon composition and configuration | `pkg/daemon/run.go`, `pkg/config/app_config.go` |
| Studio administration UI | `web/src/components/platformAdmin/OAuthTab.tsx` |

`pkg/oauthserver` must not import provider-specific authentication logic. It receives a `SessionValidator` and an `OAuthServerStore`, keeping upstream identity and persistence replaceable at the composition root.

### OAuth client administration

OAuth clients bind a machine credential to a specific organization and team. Creating a client that can grant `chat`, `tool:execute`, or `a2a` is therefore an organization-administration operation: only an organization `owner` or `admin` who is also a member of the target team may create a client. Client ownership and the organization/team binding are immutable after creation; the owner may update or delete only their own client. Ordinary members can use OAuth applications that have been issued to their team but cannot mint new tenant-capable credentials.

## Trust model

### Trusted issuers

The built-in bearer validator trusts only the configured Astonish issuer and only keys owned by that Astonish installation. A token is accepted only when all of the following hold:

- The HTTP credential uses Bearer syntax.
- The JWT algorithm is exactly RS256.
- The JWT has a non-empty `kid`.
- `kid` selects the current in-memory signing key or an active, non-expired persisted Astonish signing key.
- The signature verifies with that key.
- `iss` exactly matches the configured Astonish issuer.
- `aud` contains the intended resource.
- `exp` exists and is valid.
- `nbf`, when present, is not in the future.
- `iat` exists and is not in the future.
- Required scopes are present.
- User or service identity claims form a valid tenant principal.

Unknown algorithms, missing or unknown key IDs, external issuers, malformed JWKs, invalid signatures, missing expiration, invalid time windows, resource mismatch, and incomplete tenant claims fail closed.

External IdP tokens are not accepted by this validator. A separate protocol adapter may validate an external token for an upstream login or a specifically configured inbound integration, but it must resolve that identity into Astonish policy before execution. It must not silently add external keys to the built-in OAuth trust set.

### Canonical principals

Successful validation produces `execution.Principal`, never an unstructured claims map. The principal records:

- `Kind`: user or service.
- `Authentication`: OAuth.
- `Surface`: MCP, A2A, code, Studio, or another explicit transport.
- `Subject`: effective user for user grants.
- `Actor`: delegated workload from `act.sub`, when present.
- `ClientID`: OAuth client identity.
- `Issuer`: Astonish issuer.
- `OrgSlug` and `TeamSlug`: tenant selection.
- `Scopes`: granted capabilities.
- `Authenticated`: explicit trust marker.

A user principal requires a subject. A service principal requires a client ID and has no user subject. Every non-local principal requires complete organization and team identity. The actor never replaces the subject: delegation means “actor acting for subject,” not a second way to bypass user policy.

### Capabilities

Protocol scopes are mapped to typed `execution.Capability` values at the adapter boundary. Tools and agents consume authorization decisions, not raw OAuth strings. `execution.CapabilityAuthorizer` validates the principal and requires an exact scope for OAuth-authenticated requests. Service principals cannot access personal memory even if a future client configuration mistakenly grants a memory scope.

Tenant routing occurs only after validation and authorization. The principal’s organization, team, and user identity select scoped stores; request parameters cannot override the authenticated tenant.

## Protocol surface

The server publishes OAuth authorization-server metadata and protected-resource metadata, plus the following endpoints:

| Endpoint | Role | Authentication |
|---|---|---|
| `/.well-known/oauth-authorization-server` | Authorization-server discovery | Public |
| `/.well-known/oauth-protected-resource` | Protected-resource metadata | Public |
| `/oauth/authorize` | Authorization Code request | Active Astonish platform session |
| `/oauth/token` | Code, refresh, or client-credentials exchange | Client rules depend on grant and client type |
| `/oauth/jwks` | Current public signing key set | Public |
| `/oauth/revoke` | Refresh-token-family revocation | Authenticated client |
| `/oauth/introspect` | Token state inspection | Authenticated client |
| `/api/oauth/*` | Personal client management and discovery view | Authenticated owner; server enforces owner and tenant membership |
| `/api/studio/*` | Studio chat, sessions, and extension-facing APIs | Cookie/platform JWT, or a valid Astonish OAuth bearer with exact `chat`. The first-party CLI (`astonish login`) and Chrome extension obtain this bearer through Authorization Code + PKCE. `/api/studio/bots*` needs `bots` instead, and Code Cloud sessions (app `astonish_cloud`) need `code` as well (see "OAuth route table"). |
| `/api/code/*` | Code Cloud projects and sessions | Cookie/platform JWT, or a valid Astonish OAuth bearer with exact `code` and a user principal. GitHub sign-in, token connect, disconnect, secret requirement declarations and secret value writes stay session-only. |
| `/api/browser/vnc/*` | A browser container's KasmVNC viewer (HTTP and WebSocket) | Cookie/platform JWT, VNC handoff token, or a valid Astonish OAuth bearer with `bots` or `code` that may open only the computers of the user's own Bots (with `bots`) and own Code Cloud sessions (with `code`). |
| `/api/apps`, `/api/apps/*` | Saved Apps and their data, action, AI and state proxies | Cookie/platform JWT, or a valid Astonish OAuth bearer with exact `apps` (see "OAuth route table"). `/api/apps/org*` and `/api/apps/promote` refuse OAuth bearers. |
| `/api/mcp` | Protected Streamable HTTP MCP server; four-tool client-owned loop (`get_agent_context`, `search_tools`, `describe_tools`, `execute_tool`) | Valid Astonish bearer token with exact `tool:execute`; this does not grant `chat`, and `chat:tools` does not grant it |
| `/api/a2a` | Protected inbound A2A JSON-RPC server | Valid Astonish bearer token with exact `a2a` |
| `/.well-known/agent-card.json` | Inbound A2A Agent Card discovery | Public |

Protocol routes are mounted outside the SPA fallback and remain subject to global HTTP security and rate-limiting middleware. The authorization endpoint independently validates the existing platform session; public route registration does not make authorization anonymous.

## Client model

OAuth clients are user-owned platform records bound to an organization and optionally a team. Each client defines:

- Stable `client_id` and display name.
- Public or confidential client type.
- Secret hash for confidential clients; plaintext secrets are never persisted.
- Exact redirect URI allowlist. The first-party CLI client (`astonish-cli`) is an exception: it is a public native client and may use an RFC 8252 loopback redirect of the form `http://127.0.0.1|localhost|::1:<ephemeral-port>/oauth/callback`. The first-party Chrome extension remains pinned to its packaged extension redirect URI.
- First-party scopes. The Chrome extension may hold `chat` and `tool:execute` (its page tools use the tool endpoint). The CLI client (`astonish login`, remote `astonish chat` and the Astonish desktop app) may hold `chat`, `chat:tools`, `apps`, `bots` and `code`, and is refused `tool:execute`. `code` (`execution.CapabilityCode`, catalog label "Code Cloud access": "Lets the client use your Code Cloud projects and sessions, including a shell in their containers where the project's secrets are available. GitHub connections and secrets are managed in the browser only.") covers `/api/code/*`, Code Cloud sessions (app `astonish_cloud`) on the generic Studio session routes and Code Cloud chat turns. It is not read-only: a Code Cloud session's terminal and chat turns run commands in a container where the project's declared secrets are present, which is why declaring secrets and entering their values are browser-only. The Chrome extension does not get it. The requested set depends on the caller (`client.OAuthLoginOptions.OptionalScopes`): the desktop app requests `code` (`client.DesktopOptionalScopes`: `chat chat:tools apps bots code`) when `astonish_cli_scopes` lists it; `astonish login` and the CLI's platform-session exchange never request it (`client.CLIOptionalScopes`: `chat chat:tools apps bots`), because the CLI does not use Code Cloud. The first-party client may still hold `code`, since the desktop app signs in with the same client id. **Breaking change (Desktop P6a):** before `code` existed, any `chat` bearer could read Code Cloud transcripts, attach to their streams, stop runs, approve network grants and send Code Cloud turns (which run tools in the container) through `/api/studio/*`; a chat-only client (the Chrome extension, or a CLI or desktop sign-in made before the server offered `code`) now gets 403 `insufficient_scope` (`scope="code"`) on every Code Cloud session and on `/api/code/*`, and must sign in again to use Code Cloud. Chat, Apps and Bots keep working. `bots` (`execution.CapabilityBots`, catalog label "Bots access": create and run your Bots, their computer and routines) covers `/api/studio/bots*`, the Bot computer's viewer on `/api/browser/vnc/*` and Bot chat turns (`code` covers the viewer of the user's own Code Cloud sessions on the same route); the Chrome extension does not get it. The CLI and the desktop app request `bots` only when `astonish_cli_scopes` lists it, so the full first-party request is `chat chat:tools apps bots`. **Breaking change (Desktop P5d):** before `bots` existed, any `chat` bearer could manage Bots; a chat-only client (the Chrome extension, a CLI or desktop sign-in made before the server offered `bots`) now gets 403 `insufficient_scope` on Bots and must sign in again (`astonish bots` prints "your sign-in does not include Bots; run 'astonish login' again"). Chat keeps working. `apps` (`execution.CapabilityApps`) lets the client list, run, edit and share the user's saved Apps on `/api/apps`; the Chrome extension does not get it. The CLI and the desktop app request `apps` only when `astonish_cli_scopes` lists it. A sign-in made before the server offered `apps` keeps its scopes through refreshes and must sign in again to use Apps (chat keeps working). `chat:tools` lets the agent of a chat turn run its tools for the caller (`execution.CapabilityAuthorizer.AuthorizeAgentToolUse`: `tool:execute` or, on any surface except MCP, `chat:tools`). It grants no access to `/api/mcp`, which keeps requiring exact `tool:execute`, so the CLI's long-lived refresh tokens on user machines cannot drive the MCP tool endpoint. Without either scope, `/api/studio/*` still admits a `chat` bearer, but the agent refuses every tool call (`authorization_denied`). The scopes stay separate for registered clients, so an administrator can still issue a chat-only client. Authorization server metadata lists the CLI client's scopes in `astonish_cli_scopes`; the CLI and the desktop app request `chat:tools` only when it is listed there, because an older server answers `invalid_scope` to it. A failed metadata read is retried once and then reported (the CLI prints a note, the desktop engine logs it) before the sign-in falls back to chat only. A sign-in made before a server granted `chat:tools` keeps its scopes through refreshes (a refresh can only narrow them) and must sign in again; the desktop app shows a "Tools are turned off" notice for such a sign-in.
- Allowed grant types.
- Allowed protected resources.
- Allowed scopes.
- Active state.

Redirect URIs use exact matching. Authorization requests cannot introduce a redirect, resource, scope, or grant absent from client registration. Deactivating a client prevents new grants. Secret creation and rotation responses may expose a new plaintext secret once; list and normal update responses must never return it.

Platform administrators manage clients through the OAuth tab in Settings. The UI is an administration client of the protected API, not a separate source of truth. All authorization rules remain server-side.

## Grant flows

### Authorization Code with PKCE

Authorization Code is the human-delegated flow for public or confidential relying parties.

```mermaid
sequenceDiagram
    participant C as OAuth client
    participant B as User agent
    participant A as Astonish OAuth server
    participant S as Platform session validator
    participant DB as OAuth store

    C->>B: Open /oauth/authorize with state and S256 challenge
    B->>A: Authorization request + Astonish session
    A->>DB: Load active client
    A->>A: Validate redirect, grant, scopes, resources, PKCE
    A->>S: Resolve active user and tenant
    S-->>A: Subject, org, team, optional actor
    A->>DB: Store hashed, short-lived, single-use code
    A-->>B: 302 exact registered redirect + code + state
    B-->>C: Authorization response
    C->>A: /oauth/token with code and verifier
    A->>DB: Atomically consume code
    A->>A: Verify client, redirect, and PKCE
    A->>DB: Persist refresh-token family when granted
    A-->>C: RS256 access token + optional refresh token
```

S256 PKCE is mandatory. Authorization codes are random, stored only as hashes, short-lived, bound to client and redirect URI, and consumed atomically. Reuse fails. Requested scopes and resources are intersected with the client allowlists. The resulting token carries resolved Astonish tenant identity, not arbitrary tenant values supplied by the client.

### Refresh Token

Refresh tokens are opaque random handles stored as hashes. Every successful refresh consumes the old handle and rotates to a new handle in the same family. The family carries client, subject/service identity, actor, tenant, scopes, and resources.

Replay of a consumed refresh token is a credential-compromise signal. The family is revoked so a stolen predecessor cannot race indefinitely with the legitimate client. Expired, revoked, foreign-client, malformed, or replayed handles do not produce access tokens.

### Client Credentials

Client Credentials represents a workload, not a human. It is available only to an active confidential client registered for that grant and authenticated with its secret. The resulting `execution.Principal` is a service principal:

- `Subject` is empty.
- `ClientID` identifies the workload.
- Organization and team remain mandatory for tenant-scoped execution.
- Granted scopes and resources remain bounded by registration.
- Personal-memory capabilities remain prohibited.

A service token must never be upgraded into a user token merely because a request supplies a user identifier.

## Token format and key lifecycle

Access tokens are short-lived RS256 JWTs. Registered claims include issuer, audience/resource, expiration, issued-at, and optional not-before. Astonish claims carry client, tenant, scopes, effective subject, and delegated actor as applicable.

Signing keys are platform-scoped records containing:

- Unique key ID.
- Algorithm.
- Public JWK.
- Encrypted private key material.
- Lifecycle status.
- Creation and optional retirement time.

At startup, the server loads or creates the active signing key. JWKS publishes public material only. Validators may accept a persisted predecessor while it is active and not expired, allowing access tokens issued before rotation to finish their bounded lifetime. Revoked, expired, malformed, non-RSA, or non-RS256 key records are not trusted.

Private signing material must be encrypted with deployment-stable secret material. Backups must redact or correctly protect credentials according to the platform backup contract. Key rotation must preserve old public keys only for the minimum validation window required by outstanding access tokens.

## Persistence and atomicity

OAuth state is platform-scoped because issuer keys and client identifiers belong to one Astonish installation. Organization binding narrows a client; it does not move the record into an organization database.

The persistence boundary explicitly models:

- OAuth clients.
- Authorization codes.
- Refresh/access token metadata and token families.
- User consent grants.
- Signing keys.

Authorization-code consumption and refresh-token consumption must be atomic compare-and-set operations. Concurrent requests may produce at most one successful consumer. Token handles and authorization codes are stored as one-way hashes. Confidential client secrets are stored as password hashes. Access-token JWTs are not persisted as bearer strings.

Tenant isolation remains the platform invariant: OAuth persistence proves grant state, while request execution still routes through organization/team/personal scoped stores selected from the validated principal.

## Revocation and introspection

Revocation follows the non-disclosure behavior of RFC 7009: an unknown token returns success rather than revealing whether a handle exists. A client may revoke only a token family it owns.

Introspection reports inactive for unknown, expired, consumed, revoked, replay-detected, or foreign-client credentials. It must not turn JWT parsing without signature and claim validation into an authorization decision. Execution surfaces validate access tokens directly through the strict bearer validator and apply live capability/tenant policy afterward.

Access-token validation intentionally does not query organization or team membership on every request. A user removed from a tenant can therefore use an already issued access token until its bounded `AccessTokenTTL` expires; if that grant includes `offline_access`, operational de-provisioning must also revoke its refresh-token family so no replacement access token can be minted. This bounded revocation-latency trade-off keeps protected protocol requests independent of a token-store lookup. Administrators requiring immediate containment must revoke the affected token family or client and, where necessary, retire the signing key; removal from a team alone does not invalidate an already signed access token.

Client deactivation blocks new issuance. Whether already issued short-lived access tokens remain valid until expiry is governed by validator and operational policy; emergency invalidation requiring immediate effect must use key/client/token-family controls rather than relying on UI state alone.

## Configuration and startup

`storage.auth.oauth_server` configures the built-in server:

```yaml
storage:
  auth:
    oauth_server:
      enabled: true
      issuer: https://astonish.example.com
      resource: https://astonish.example.com/api/mcp
      access_token_ttl_minutes: 15
      refresh_token_ttl_days: 30
```

The server is enabled when `enabled` is omitted. `enabled: false` is an explicit opt-out and removes protocol and administration route registration. When `issuer` or `resource` are omitted, the daemon applies the same loopback defaults used by local Studio (`EffectiveIssuer` / `EffectiveResource`) so startup does not fail closed on an empty Kubernetes ConfigMap:

- Issuer: `http://127.0.0.1:<port>`
- Resource: `<issuer>/api/mcp`

The Helm chart writes `storage.auth.oauth_server` into the ConfigMap. If `config.auth.oauthServer.issuer` is empty and ingress is enabled, it derives `http(s)://<first ingress host>` (HTTPS when `ingress.tls` is set) and sets resource to `<issuer>/api/mcp`.

Loopback HTTP is a development convenience only. Production deployments require a stable public HTTPS issuer. Issuer identity must not change across routine restarts or replicas. Reverse proxies must preserve the externally registered scheme and host semantics.

The daemon creates the OAuth server only after platform storage and authentication are available. On PostgreSQL, `NewPlatformServices` auto-migrates only a scoped table list (full `Schema.Create` would try to recast existing columns). That list must include the OAuth tables (`oauth_signing_keys`, `oauth_clients`, `oauth_authorizations`, `oauth_tokens`, `oauth_consents`); omitting them makes daemon startup fail with `relation "oauth_signing_keys" does not exist` on existing platform databases. SQLite still runs full `Schema.Create`.

It passes the server into `launcher.NewStudioServer`, which registers discovery, protocol, administration, and MCP routes together. HTTP serving begins before optional chat/model pre-warming so control-plane and authorization endpoints are not blocked by embedding or LLM initialization.

## External identity providers

### Required composition

External IdPs are upstream authenticators. A successful external login must:

1. Validate the provider response using the provider-specific protocol.
2. Resolve or provision an Astonish platform user according to explicit linking policy.
3. Resolve active organization and team membership in Astonish storage.
4. Create or resume an Astonish platform session.
5. Let the built-in authorization endpoint issue an Astonish code/token under normal client, scope, resource, and tenant policy.

Provider claims such as IAS `xs.groups`, Keycloak roles/groups, or SAML attributes may inform provisioning and team mapping, but the resulting Astonish membership is authoritative for execution. Mapping rules must be explicit, tenant-scoped, and auditable.

### Prohibited coupling

- Do not forward an upstream IdP access token to Astonish tools as an Astonish credential.
- Do not trust arbitrary external JWKS in `pkg/oauthserver.ValidateBearer`.
- Do not infer organization/team access solely from an unpersisted external group claim at execution time.
- Do not encode provider-specific claims into the canonical principal contract.
- Do not make OAuth client administration depend on which upstream login provider is active.
- Do not conflate OAuth client secrets with OIDC/SAML application credentials used to connect Astonish to an IdP.

No protected execution transport accepts an external bearer token directly. Inbound A2A is protected by an Astonish-issued OAuth token carrying exact `a2a`; it does not use a trusted-issuer registry, external JWKS configuration, or `UserChannel(a2a, ...)` identity links.

## Studio team override and aliases

The desktop app's Chat section reaches Studio only through `/api/studio/` with the user's OAuth `chat` token (`OAuthStudioBearerMiddleware`). Two additions make Studio's own chat UI work there without widening what an OAuth token may reach.

**Team override.** A token's team is fixed when it is issued (the user's default team for first-party clients). A user principal may pick another team for one request with `X-Astonish-Team: <team slug>`:

- The middleware asks the org store `IsTeamMember(user, team)` (wired in `pkg/launcher/studio.go`). A member gets that team in the principal, the tenant context and the platform user. A non-member gets `403 {"error":"user is not a member of this team"}` (the text the web client already treats as a rejected team). A failed check answers 500.
- There is no owner/admin bypass for OAuth tokens, unlike cookie sessions in `PlatformAuthMiddleware`: an admin's token still only reaches teams the admin belongs to.
- The organization never changes, an empty header or the token's own team skips the check, and service principals ignore the header.
- Whatever the decision, a request that carried the header reaches the handlers with it set to the principal's team, so a handler that reads `X-Astonish-Team` directly never sees an unchecked (ignored, padded or refused) value.

**Read-only aliases** (OAuth `chat`, GET only):

| Route | Answer |
|---|---|
| `/api/studio/providers/effective` | `{"providers":{<name>:{"type":<type>}}}`, names and types only, never keys or settings |
| `/api/studio/providers/{providerId}/models-metadata` | the models-metadata body of the web route (the model picker's list), see below |
| `/api/studio/teams` | `{"teams":[{"slug","name"}],"current":<slug>}`, only the teams the user is a member of, and the request's team |
| `/api/studio/channels` | `{"channels":[{"channel_type","enabled","verified"}]}`, the caller's linked channels for Bot routine notify choices (`StudioChannelsHandler`): only the fields the Bots routine panel reads, without external IDs, display names (an email address or @username), tokens or other secrets. Narrower than `/api/user/channels`, which the desktop app never reaches. It serves Bots only, so an OAuth token also needs `bots` (403 `insufficient_scope`, `scope="bots"` otherwise). |

The Bots family adds one read-only route of its own, `GET /api/studio/bots/{id}/browser` (OAuth `bots`): the Computer pane's browser status for the caller's own Bot (`BotBrowserStatusHandler`, the same answer as `GET /api/sessions/{id}/browser` for the Bot's session, owner-checked through `botFromRequest`; it never starts the browser). The web Bots UI uses it too, so no Bot client needs `/api/sessions/*`.

The models alias (`StudioProviderModelsHandler`) makes a live call to the provider's list-models API with the server-held key, so it is narrower than the web route: it answers only for a provider in the caller's effective config (404 `provider not found` otherwise, with no upstream call), caches a successful answer for 60 s per org, team and provider, and answers a generic `502 {"error":"could not list the models of this provider"}` on failure (the upstream detail is logged, not returned). The web route `/api/providers/{providerId}/models-metadata` is unchanged.

## OAuth route table

`OAuthStudioBearerMiddleware` accepts Astonish OAuth bearers on a fixed table of route families (`oauthBearerRoutes`), matched in order (the Bots family precedes the generic `/api/studio/` entry); every other path ignores the bearer and goes to `PlatformAuthMiddleware` as before. There is no owner/admin bypass on any family. Two fields of `oauthRoute` describe the differences: `userOnly` refuses service (`client_credentials`) principals with 403 `{"error":"<Feature> needs a user sign-in"}`, and `legacyFallthrough` passes a bearer that is not an Astonish OAuth token (a legacy platform JWT) on to `PlatformAuthMiddleware` instead of answering 401 `invalid_token`.

| Routes | Required scope | Behaviour |
|---|---|---|
| `/api/studio/bots`, `/api/studio/bots/*` | `bots` | User principals only (`Bots needs a user sign-in`). A valid token without `bots` (a chat-only sign-in) gets 403 `{"error":"insufficient_scope","scope":"bots"}` with `WWW-Authenticate: Bearer error="insufficient_scope", scope="bots"`. Any bearer that is not a valid Astonish OAuth token gets 401 `invalid_token`, as on the rest of `/api/studio/` (no legacy fall-through: a legacy JWT keeps getting 401 here). |
| `/api/browser/vnc/*` | `bots` or `code` (`anyCapability`) | User principals only. A token with neither gets 403 `{"error":"insufficient_scope","scope":"bots"}` with `WWW-Authenticate: Bearer error="insufficient_scope", scope="bots code"`. A legacy platform JWT passes on unchanged (legacy fall-through), so cookie, legacy and VNC handoff-token access is unchanged. Under OAuth the handler then checks the session kind (`vncOAuthSessionGate`, `pkg/api/browser_vnc_handler.go`): the main session of a Bot the caller owns (`vncBotSession`, `botTeamForSession`) needs `bots`; a Code Cloud session the caller owns (`vncCodeSession`: owner-enforcing lookup, app `astonish_cloud`, recorded owner equal to the caller; no platform-admin bypass for OAuth principals) needs `code`; the missing one gets 403 `insufficient_scope` for that scope. Every other session (another user's, a plain Studio or sandbox session) gets 403 `this sign-in may open only its own Bot and Code Cloud computers`, and a failed Code Cloud lookup fails closed (the same 403). Added in Desktop P6b; before, the route needed `bots` and opened Bot computers only. |
| `/api/studio/` | `chat` | Unchanged: an invalid token gets 401 `invalid_token`, a token without `chat` the same 401. A Bot chat turn needs `bots` too (below), and so does every generic session route that reaches a Bot session (below). |
| `/api/apps`, `/api/apps/` | `apps` | A valid token without `apps` gets 403 `{"error":"insufficient_scope","scope":"apps"}` with `WWW-Authenticate: Bearer error="insufficient_scope", scope="apps"`. An Astonish OAuth token that fails validation (expired) gets 401 `invalid_token`, so clients refresh. A bearer that is not an Astonish OAuth token (a legacy platform JWT) passes to `PlatformAuthMiddleware` unchanged. The token must carry a user principal: a service (`client_credentials`) principal gets 403 `{"error":"Apps needs a user sign-in"}`, since it would otherwise act on team apps and team app-state SQL with no personal store. |
| `/api/code`, `/api/code/*` | `code` | User principals only (`Code needs a user sign-in`). A valid token without `code` gets 403 `{"error":"insufficient_scope","scope":"code"}` with `WWW-Authenticate: Bearer error="insufficient_scope", scope="code"`; an expired Astonish OAuth token gets 401 `invalid_token`; a legacy platform JWT passes to `PlatformAuthMiddleware` unchanged (legacy fall-through), and cookie sessions are untouched. |
| `POST /api/code/github/oauth/*`, `POST /api/code/github/connections`, `DELETE /api/code/github`, `PUT /api/code/projects/{id}/secrets`, `PUT /api/code/projects/{id}/secrets/{name}/value` | none (session only) | Code Cloud credential routes (`codeBrowserOnly`, method-aware `sessionOnlyMethods`): GitHub sign-in start and complete, personal access token connect, disconnect, secret requirement declarations and secret value writes. An Astonish OAuth bearer gets 403 `{"error":"this route needs a Studio session"}` even with `code`, so a token stored on a laptop cannot grant itself repository credentials, write secret values, or declare a secret (a declaration names a stored credential of the user, which is then pushed into the project's containers, where a `code` token's shell could read it). Matched after `path.Clean`. Everything else on `/api/code/*` stays open to `code`, including publish and import (which use the stored GitHub token on the server without returning it), the GitHub status, connections, owners and repos reads (never tokens) and the secret statuses (`GET /api/code/projects/{id}/secrets`, never values). |
| `/api/apps/org`, `/api/apps/org/*`, `/api/apps/promote` | none (session only) | Org-level app administration: an Astonish OAuth bearer gets 403 `{"error":"this route needs a Studio session"}`. Paths are matched after cleaning (`path.Clean`), so `/api/apps//org`, `/api/apps/./promote` and `/api/apps/org/` are refused too. |

Every family shares one principal install (`installOAuthPrincipal`): tenant resolution, the team override (membership checked, header normalised) and the context.

The route table matches the raw path. Unclean variants of the Bots prefix (`/api/studio//bots`, `/api/studio/./bots`, `/api/studio/x/../bots`) fall under the `chat` entry, but the router answers them with a redirect to the cleaned path (which the `bots` entry guards) without running a handler, and route matching is case-sensitive, so `/api/studio/Bots` is a 404 (`TestOAuthBotsPathVariants`).

**Bot and Code Cloud sessions on the generic session routes.** A Bot's sessions (app `astonish_bot`) and Code Cloud sessions (app `astonish_cloud`) are ordinary sessions, so the `chat`-scoped generic routes would reach them by id. A per-app scope table (`scopedApps` in `pkg/api/bot_scope.go`: `astonish_bot` → `bots`, `astonish_cloud` → `code`; `appScope` and the fail-closed set `scopedAppScopes` both derive from it) names the extra scope. For an OAuth principal without it, every such route refuses the session with 403 `{"error":"insufficient_scope","scope":"<scope>"}` (`appAllowed`, `requireAppAllowed`, `appScopeError`): `requireSessionIDOwner` (stream, stop, status, model, network grants and denials, subtask events, artifacts and every other caller) checks the session's app after the owner check, the session detail, trace and file routes (`resolveSessionFileStore`) check it in their own lookups, `GET /api/studio/sessions?app=astonish_bot|astonish_cloud` and `DELETE /api/studio/sessions/{id}?app=…` are refused (the Code Cloud delete is checked before it is handed to `CodeSessionDeleteHandler`), and a listing never includes such a session. The chat-turn gate (`missingTurnScope`, `scopedTurnScopes`) fails closed for an OAuth principal: when the session lookup is inconclusive (no store, an error, no record) the turn needs every scoped app scope (`bots` and `code`) and is refused without them. Cookie sessions and legacy bearers carry no OAuth principal and are unaffected.

App data sources that run integrations for the caller (`mcp:` and `a2a:` sources, written directly or through a saved app's data sources) also need tool permission for an OAuth caller: `CapabilityAuthorizer.AuthorizeAgentToolUse` (`chat:tools` or `tool:execute`), the same rule as chat turns. Refused calls answer the in-band data error `this sign-in may not run tools`. An `http:` source that attaches a stored credential (`@name`, including a saved `http_api` data source) also needs tool permission, since sending a vault secret to a URL is tool-like egress; refused calls answer `this sign-in may not use stored credentials`. `static:` sources and plain `http:` sources without a credential (the SSRF-protected proxy) need only `apps`.

## Security invariants

1. **Fail closed:** parsing is never validation; unknown issuer, key, algorithm, tenant, scope, resource, client, or grant fails.
2. **Astonish-issued downstream tokens:** upstream IdPs authenticate users but do not implicitly authorize Astonish execution.
3. **Exact redirect matching:** no prefix, wildcard, or client-supplied redirect expansion.
4. **PKCE required:** Authorization Code requires S256.
5. **Single-use credentials:** authorization codes and rotated refresh handles are atomically consumed.
6. **No plaintext persistence:** client secrets, authorization codes, refresh handles, and private signing material are hashed or encrypted as appropriate.
7. **Tenant from trusted identity:** org/team context comes from validated grant state and Astonish membership. The only request override is the Studio team header (see "Studio team override and aliases"), and it is honoured only after a membership check, never to another organization.
8. **Scopes at execution boundary:** OAuth-authenticated execution requires the exact typed capability. OAuth bearers are accepted only on the route families of the OAuth route table, each with its own capability (`chat` for `/api/studio/`, `apps` for `/api/apps`, `bots` for `/api/studio/bots*`, `bots` or `code` for `/api/browser/vnc/*`, `code` for `/api/code/*`); org-level app routes never accept them (matched after path cleaning), `/api/apps`, `/api/code` and both Bots families need a user principal (service principals are refused), an Apps data source that runs tools or attaches a stored credential also needs tool permission, a Bot chat turn needs `bots` and a Code Cloud turn `code` as well as `chat` (and so does every generic session route that reaches such a session, failing closed when the session's app is unknown), the Code Cloud credential routes (GitHub sign-in, token connect, disconnect, secret declarations, secret value writes) never accept OAuth bearers, and an OAuth bearer on the VNC route opens only the caller's own Bot computers (with `bots`) and own Code Cloud session computers (with `code`), never another user's or any other session (lookup errors fail closed). `chat` alone never reaches Bots or Code Cloud, and the Chrome extension is never granted `apps`, `bots` or `code`.
9. **Service/user separation:** service grants cannot impersonate users or access personal memory.
10. **Delegation is explicit:** `act.sub` identifies an actor acting for a subject and does not erase either identity.
11. **Secrets are one-time responses:** administration list/read endpoints never disclose client secrets.
12. **Public metadata contains no secrets:** discovery and JWKS expose only protocol metadata and public keys.
13. **Stable issuer:** production issuer and key protection survive restarts and replica changes.
14. **Route parity:** if the superadmin OAuth destination is available, its administration backend must be registered; explicit disablement must be represented consistently by product behavior.
15. **Startup independence:** OAuth/control-plane availability must not wait on LLM, embedding, MCP discovery, or channel bootstrap.

## Verification contract

Changes to this architecture require tests at the narrowest owning boundary and an end-to-end protocol scenario.

### Library and storage tests

- Client validation and secret hashing.
- Authorization Code + S256 PKCE success and rejection cases.
- Atomic code consumption and replay rejection.
- Refresh rotation, family revocation, expiry, and replay behavior.
- Client Credentials user/service separation.
- Revocation non-disclosure and client ownership.
- Signing-key creation, persistence, rotation window, and malformed-key rejection.
- Strict bearer validation and principal mapping.
- SQLite and PostgreSQL persistence parity where integration infrastructure is available.

### HTTP and execution tests

- Discovery, protected-resource metadata, and JWKS shape.
- Superadmin-only administration routes and one-time secret disclosure.
- Middleware handling for missing, invalid, insufficiently scoped, wrong-resource, expired, and revoked credentials.
- The Code Cloud family (`pkg/api/code_scope_test.go`): `code` admitted, chat-only and service principals refused, legacy JWTs passed on, the credential routes refused to OAuth bearers with the scope (and their unclean path variants); Code Cloud sessions on the generic session routes and chat turns refused without `code` (`TestCodeSessionRoutesNeedCodeScope`, `TestStudioChatCodeTurnNeedsCodeScope`).
- MCP initialization and tool invocation with the authenticated tenant principal.
- Tenant isolation across organizations and teams.
- Daemon readiness while chat pre-warming is still running.

### External IdP acceptance tests

Each future IAS, Keycloak, OIDC, or SAML integration must prove:

- Provider response validation.
- Account-linking and group/team mapping policy.
- Astonish membership resolution.
- Authorization Code issuance through the same built-in OAuth server.
- Astonish-signed downstream access token.
- Rejection of the raw upstream token at the built-in OAuth bearer boundary.

These are architectural acceptance criteria, not a record of project completion. Temporary status, gap, or remaining-work documents must not replace this contract.
are architectural acceptance criteria, not a record of project completion. Temporary status, gap, or remaining-work documents must not replace this contract.
