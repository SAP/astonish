# pkg/plugins — Agent Plugins client library

Client side of the Agent Plugins spec (agent-plugins.org 1.0.0/1.1.0), plus the
Codex, Copilot and Claude marketplace/manifest formats. Everything is
normalised into the types in `types.go`.

## Layout

| Package | Responsibility |
|---|---|
| `plugins` (`types.go`) | Shared model: `CatalogEntry`, `SourceRef`, `Plugin`, `Interface`, `SkillInfo`, `MCPServerSpec`, format/transport constants, `PluginKey`. No logic that touches the filesystem. |
| `spec` | Hand-coded closed-schema validation (`ValidateAgentManifest`, `ValidName`), MCP parsing for both formats (`ParseMCP`), `ExpandPlaceholders`, `ContainedPath`. Bundled schemas live in `spec/schemas/` (go:embed). |
| `catalog` | Marketplace detection (`Detect`: Codex > Copilot > Claude) and parsing into `CatalogEntry`s. |
| `manifest` | `Load(pluginRoot)`: manifest lookup (`plugin.json` > `.codex-plugin/plugin.json` > `.claude-plugin/plugin.json`, first found wins, no merge), skills, MCP, icons, unsupported components, `ExecFingerprint`. |
| `fetch` | GitHub `ResolveRef` (ref → 40-hex SHA) and `DownloadTarball` over HTTPS with a host allowlist. |
| `pkgarchive` | Safe tar.gz `Extract`, deterministic `Pack`/`Digest`, `Unpack`. |

Subpackages import `plugins`, never the reverse. `fetch` depends on
`pkgarchive`; `manifest` depends on `spec` and `pkg/skills`.

## Invariants (do not break)

- **No repository code runs during sync.** No git binary, hooks, npm/pip
  scripts or plugin commands. Only HTTP tarball downloads from
  `api.github.com`, `codeload.github.com` and `github.com` (plus explicitly
  configured base hosts in tests). Manifest loading only reads files. The one
  other outbound request during sync is the sign-in probe
  (`service.DetectSignIns`): an unauthenticated MCP `initialize` POST to a
  declared remote server URL through the SSRF-guarded `oauthclient` client
  (https only, no private addresses), used only to detect a 401 Bearer
  challenge.
- **Schemas are never fetched at runtime.** Validation is hand-coded; the
  embedded JSON schemas are reference only.
- **Policy never comes from repository catalogs.** `policy`, `installation`
  and `authentication` fields are discarded; availability is decided by admins.
- **Stdio MCP servers run only in the sandbox.** This library only describes
  them; callers must never start them on the host.
- **OAuth servers are mounted only with the requesting user's own connected
  credential.** A `NeedsOAuth` remote server is mounted only when the user's
  enablement records a personal credential under `service.OAuthVariable(server)`,
  and only as an `Authorization: Bearer {{CREDENTIAL:<cred>:token}}`
  placeholder (expanded in the sandbox node, never on the daemon). Users who
  have not connected get no server.
- **Servers with other declared headers (`HasHeaders`) are still not mounted.**
- **Tokens never go into plugin metadata or logs.** OAuth tokens live only in
  the user's personal credential store as `oauth_authorization_code`.
- **Every path goes through containment checks.** Use `spec.ContainedPath`
  for manifest/component/icon paths and `pkgarchive.Extract` for archives
  (rejects absolute and `..` entries, drops escaping symlinks, hardlinks and
  device files, clamps modes to 0644/0755, enforces size/count/depth limits).
  A failing manifest path rejects the plugin; a failing component path only
  disables that component (with a warning).
- **Icons:** only PNG/JPEG/WebP up to 256 KB, as data URIs. SVG is never used.
- **`ExecFingerprint`** covers stdio specs and every non-`*.md` file outside
  `skills/`, `assets/` and manifest files, so skill text edits never require
  re-approval but executable changes do.
- `Pack` output must stay byte-deterministic (sorted paths, zero
  mtime/uid/gid, clamped modes); the digest is the storage key.

## Tests

- All tests live in `plugins_test.go` (`package plugins_test`, external so it
  can import every subpackage). Fixtures are under `testdata/`.
- Git may not preserve symlinks: create symlinks at runtime in `t.TempDir()`.
- Network tests use `httptest` with `fetch.Client{APIBase, CodeloadBase}`
  pointed at the test server; never hit real GitHub.
- Tests that mutate a fixture copy it to a temp dir first.
- Verify: `go test ./pkg/plugins/... -count=1 && go vet ./pkg/plugins/...`.
