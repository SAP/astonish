# Session Management

## Managed files independent of compute

Conversation persistence and workload files are separate stores. Scoped Ent stores
retain managed Chat metadata/events; the JSONL layout below describes local Code,
not every platform session. New managed Chat admission persists the immutable
server-owned `file_storage_v1` binding **before** runtime construction. Its
`shared_files_v1` identity pins backend, storage instance, organization, user/team,
session UUID and generation UUID; it is storage identity, not authorization.

`SharedSessionFiles` proxies list/stat/preview/download and authorized uploads to
the persistent Linux file service. It does not construct a sandbox backend, exec
into compute, create a helper or refresh compute's idle timer. The public root is:

```text
v1/orgs/<org>/{users,teams}/<owner>/sessions/<session-uuid>/<generation-uuid>/public/
```

Private immutable content, knowledge and receipts are separate from this public
root on the same volume/PVC. Only the selected public subtree is mounted into
managed compute at `/workspace`; neither the shared root nor private state is a
workload mount. Shared-storage Chats advertise this mount as the agent's
persistent working directory. Artifact paths under `/workspace/` are served from
the file service; other absolute paths in a shared-storage session name
disposable compute files and are reconstructed only from the history-authorized
transcript (never compute or host reads). HTTP resolves persisted scope against the authenticated principal
and current membership on each request. Personal-first denial/errors do not fall
through to team storage. **Session files are authorized exactly like session
history:** only the recorded session owner (or a platform administrator) may
list, stat, preview, download or upload, for personal and team-scoped bindings
alike. A team-scoped binding only selects where bytes live (the team subtree);
it grants no other team member access, and team file access additionally
requires `admin`/`member` team membership (viewers are denied reads and writes).
Every authorization failure, including store-level denial, returns the same
404 as an unknown session ID, so status codes do not reveal which IDs exist.
The handlers install the admitted org/team scope from the authenticated
principal before any store call, so the API behaves identically with or without
the tenant router. Reads (list/stat/preview/download) re-check user, org,
membership and session rows without locking them; only the upload commit
barrier takes the durable no-op-UPDATE row locks that serialize with membership
removal, so concurrent reads never contend on the organization row.
Team-wide file sharing, if introduced, needs its own explicit grant. Uploads require the trusted `WithSessionFileCommit` seam holding
binding/current-authority locks through the durable service receipt and closure;
create-only and exact expected-digest replacement remain distinct operations.

Existing bindings are never relabeled. A Chat created before shared storage
(no binding) is bound to `shared_files_v1` for its recorded owner on its next
message, exactly like a new Chat. Only the recorded owner creates that
permanent binding: a foreign caller is denied before any write, and a platform
admin inspecting another user's Chat does not bind it.
The overlay and `/workspace` are complementary: the retained overlay keeps OS
changes made by compute (installed packages, files outside `/workspace`) across
container recreation, while `/workspace` is readable and writable through the
file service with no container. On the next compute start the backend resumes a
usable retained overlay on its own recorded layer chain and mounts `/workspace`
over it, persisting that recipe for later incarnations (Docker
`docker-session.json`, Kubernetes registry recipe). Adoption requires a Chat
spec whose workspace binding names this session; Kubernetes also requires the
registry row to have no Bot home and, for a user workspace, the same creator.

Docker deletes the overlay volume and upper directory only for a proven data
problem, and then continues on a fresh incarnation of the current template with
`/workspace`. Proven data problems are:
- recovery metadata that does not decode, or that is at the current version
  with required fields missing;
- a recorded non-base lower layer that does not exist (`ENOENT`) while `@base`
  is present (an empty or unmounted layers directory, or a missing `@base`, is
  a storage problem);
- an overlay marker naming a different chain or session.

Deletion also requires that the overlay is this user's Chat: stored metadata
and the registry row must not belong to a Bot home or a non-Chat session, and a
recorded user or creator must match the workspace owner.

Everything else fails without deletion: unreadable metadata or layers (I/O,
permissions, unmounted storage), metadata from a newer or unknown version (so a
rollback cannot wipe overlays), Docker errors, lock contention, and a running
container. The marker is read with the current sandbox image and `--pull=never`;
only `cat` reporting the marker path missing counts as a pre-marker overlay.

Kubernetes adopts but does not delete: an evicted Chat whose recorded chain can
no longer mount fails closed and keeps its upper. Bot homes and unbound launches
keep their exact fail-closed recovery.
Existing `legacy_chat_sandbox_v1`/`legacy_local_chat_v1` bindings keep their
recorded recipe. Retention of overlays for Chats that are never resumed is a
separate lifecycle concern. Local Code host workspaces and transcript paths stay
unchanged.

Studio and terminal preserve their file delivery contracts: loading, empty,
error, populated, read-only and deleted states do not grant startup authority;
failed downloads are errors, not saved error bodies. New shared-session artifacts
can use confined service bytes; legacy platform artifacts retain the containment
rules below. See [storage deployment and safe release](sandbox-backends.md) and
[current acceptance boundaries](testing.md#shared-files-and-compute-acceptance--2026-12-09).

## Overview

Sessions persist conversation state across turns, daemon restarts and UI transitions through ADK's `session.Service` interface. Managed platform sessions use scoped Ent stores; local Code uses the file-based JSONL transcript store and JSON metadata index described below. Workload-file storage is independently bound as described above.

Sessions are the backbone of continuity -- they store the full conversation history (user messages, LLM responses, tool calls, tool results) that gets replayed to the LLM on each turn to maintain context.

## Local Code request identity

The Code turn driver binds `store.WithUserID` to `effectiveUserID()` and `store.WithSessionID` to the effective session being driven, after any compaction selection. Delegation therefore validates the persisted parent against the same directory-scoped owner used by the ADK runner, rather than the shared factory's system-user fallback. Parent metadata and scoped session reads remain mandatory ownership checks. Acceptance exercises the public `delegate_tasks` tool through `RunTurn` without overriding manager identity, then loads child details live and after reopening storage and rolls back the delegated turn.

## Ownership at remote boundaries

Session-ID authorization requires a stored session even for platform administrators. A scoped-store miss never falls back to daemon-local session metadata. Team session `Get` enforces any supplied `UserID` before loading events; an empty identity is reserved for trusted internal team/fleet lookups, not HTTP authorization.

For legacy/unbound platform sessions, artifact HTTP requests **do not use generic live sandbox file transfers**: generic `Backend.PullFile` has no authorized-root contract. New `shared_files_v1` sessions instead use the confined service adapter described above. Legacy requests may reconstruct content from the authorized session transcript, but binary/shell-created artifacts absent from that transcript are unavailable (404). This is temporary containment, not completed ART-01/ART-02 remediation; securely restoring live reads requires race-resistant rooted access and live backend verification. The guard runs before backend construction/state/resume and is repeated in the transfer helper for scoped contexts. Trusted local Code-mode host access and local sandbox reads remain unchanged.

For trusted-local sandbox reads, both stream reading and stream closure must succeed before bytes are served. Streaming backends may report remote command/extraction failure only on `Close`; those partial bytes are discarded. This transfer-integrity check does not establish filesystem root confinement.

Artifact downloads use `nosniff` and a restrictive sandbox CSP. HTML, JavaScript, SVG and other documents are attachments; SVG is not treated as passive media merely because its MIME type starts with `image/`. Only allowlisted raster/icon image types and audio/video types are served inline for media playback. The content endpoint serves authorized source bytes as inert `text/plain`, including transcript-backed active documents. These headers do not replace session authorization or filesystem confinement.

Studio artifact cards, embedded reports and the Files panel fetch raw downloads and PDF exports through the team-aware blob transport (`fetchArtifactBlob` / `fetchArtifactPDFBlob`). Requests preserve the live or restored session ID, and sessionless trusted-local requests remain supported. Direct protected-URL navigation and bare PDF `fetch` are not fallback paths: rejected requests show a visible download error and do not save the error body. Media already uses scoped blob fetches with object-URL cleanup. These client transport rules do not establish backend PDF isolation or restore confined sandbox reads.

## Bot retention in scoped Ent stores

Bot home and run sessions carry explicit Bot linkage, purpose and retention fields. Ordinary `List`/`ListSessionMetas` projections exclude those linked sessions rather than relying on display-name prefixes. Personal/team `Delete` and `RemoveSessionMeta` reject Bot-linked or Bot-retained records before deleting transcript events. Age-based cleanup selects only ordinary, unlinked, standard-retention Chats; the complete session-ID inventory still includes Bot sessions so orphan cleanup does not mistake retained history for missing sessions. Local Code's file store is unchanged.

Legacy soft deletion of a Bot is not session deletion. It records a 30-day restore window and durable cleanup intent. Its `PurgeDue` path requires expired retention, confirmed external cleanup, no active-run pointer or lease, and no queued/running/waiting-approval run. Studio permanent deletion uses irreversible owner-authorized intent instead, with an immediate cleanup deadline and no restore window; `PurgeDue` skips those roots, and the worker retries exact-target `PurgeDeleted` after physical verification. Both paths recheck revision/sequence/fence and teardown barriers before a scoped transaction removes owned transcripts, schedules and Bot records. Permanent purge follows persisted parent edges through exclusively owned descendants, removes their memory and retrieval indexes/events/diagnostics, and blocks explicit foreign attribution rather than sweeping unrelated sessions. Unsupported or ambiguous physical cleanup remains pending. The production daemon/home adapters perform external deletion; repository receipts alone are not evidence of physical cleanup. See [Bot-home cleanup and permanent deletion](bots.md#retained-home-and-storage) for the HTTP completion contract and acceptance evidence.

## Bot session read authorization

Scoped Ent metadata projects `botId`, `botRunId`, `purpose` and `retention` for Bot sessions; ordinary sessions omit these additive fields. These are server-owned fields: generic metadata creation rejects Bot linkage, and metadata updates cannot attach/detach linkage or alter a Bot session's owner or parent.

`bot_session_access.go` validates GET access against the same-scope Bot repository, current membership, recorded owner and exact home/run session identity. A team viewer may read the shared home detail without becoming the execution principal: after authorization, the detail handler calls the existing session store with the recorded owner's identity. Ordinary `sessionOwnerAllowed` behavior is unchanged. Private lookup errors and denied records cannot fall through to a same-ID team record. Request-less Bot lookups and generic Chat mutations remain unavailable pending dedicated runtime adapters. Generic session DELETE retains its existing idempotent 204 on inaccessible records but performs no Bot cleanup; use the Bot lifecycle API instead. This is a read/detail integration slice, not full stream/artifact/sandbox acceptance.

Bot artifact content/download access reuses the scoped session resolver and reconstructs bytes from the authorized transcript. It remains available when a sandbox registry row exists, but does not authorize that compute: generic sandbox visibility rejects known Bot linkage before `CreatedBy` fallback, and generic live artifact reading returns before backend construction/resume. PDF export returns 503 until a dedicated Bot-safe render adapter exists. Request context and recorded owner propagate to transcript reads after viewer authorization. Tests cover retained transcript bytes and revoked membership, not retained-volume retrieval or physical run cleanup.

## Bounded Bot learning transcript reads

`store.BoundedTranscriptReader` is an optional learning-specific capability; public full-transcript reads and ordinary Chat history/compaction remain unchanged. Personal/team Ent implementations check the exact app and recorded session owner before selecting event rows; scoped Bot authority and event linkage are additionally validated when Bot event bodies are decoded. Pages use stable SQL event-row cursors (not slice positions), ascending/descending direction, an exclusive `After` and optional inclusive `Through`, event-count and byte limits. Selection and limits precede event-body hydration; a returned page exposes its selected cursor range, `HasMore` and `ByteLimitReached` rather than silently claiming exhaustion.

Bot learning reads the mandatory current run ascending (up to 128 events/128 KiB) and optional recent Home context descending (up to 24 events/32 KiB). When the run uses the Home session, admission's exact `HistoryCursor`/`UserEventID` anchors the current turn and limits prior Home context to before that event. Current overflow or an anchor mismatch leaves the extraction incomplete/Held. Older Home omission is recorded explicitly and does not invalidate complete current-run evidence. Invocation/branch/call identity binds tool pairs; unsupported parts or incomplete pairs are not made complete by projection. No bounded-reader capability means Held learning, not fallback to a full history load.

The versioned selection receipt records ranges/counts, current completeness, Home omission and prior-file full/excerpt paths. Its digest binds the selected evidence; legacy inputs without selection retain their legacy digest. An older binary that cannot interpret these additive records is not a supported rollback target after they are written. Learning context bounds do not remove the existing prior-file snapshot's physical I/O bounds, change retained transcript ownership, or grant execution authority. Background learning discovery and its one-slot lifecycle are described in [Bots](bots.md#bounded-background-work).

## Key Design Decisions

### Why File-Based Instead of a Database

A file-based approach was chosen over SQLite or other databases because:

- **Inspectability**: JSONL transcripts can be read, searched, and debugged with standard Unix tools.
- **Simplicity**: No database driver dependency, no schema migrations, no connection pooling.
- **Portability**: Sessions are plain files in the user's config directory. Easy to back up, move, or delete.
- **Streaming writes**: JSONL is append-only -- each event is one line appended to the file. No transaction overhead.

The tradeoff is that operations like "find all sessions for a user" require scanning the metadata index. Metadata mutations use an instance mutex plus a permanent `index.json.lock` sidecar OS lock across instances/processes. `Add`, `Update`, `Remove` and `RemoveSelected` reload the latest index inside that lock before atomic replacement; `Save` replaces a whole snapshot and does **not** merge stale caller state. Reads see complete old/new files through atomic replacement. This protects metadata updates, not concurrent writers to one transcript or an external filesystem editor.

### Why Three-Tier State

Session state is organized into three scopes mirroring ADK's internal model:

- **App state**: Shared across all sessions for an application.
- **User state**: Shared across all sessions for a user within an app.
- **Session state**: Private to a single session.

This allows flow nodes to communicate via session state (`x["variable"]` in conditions), while persistent preferences can live at the user level.

### Why Orphaned Tool Call Repair

When the daemon crashes mid-turn, a session transcript may contain `FunctionCall` events without corresponding `FunctionResponse` events. When this transcript is replayed to the LLM on the next turn, some providers (notably OpenAI) reject the request with HTTP 400 because the message sequence is invalid.

`repairOrphanedToolCalls` scans loaded events and injects synthetic error responses for any unmatched function calls:

```json
{"error": "Tool execution was interrupted. The result is unknown."}
```

This self-heals the session so it can resume without manual intervention.

### Why Credential Redaction on Persist

Every event is passed through the Redactor before being written to the JSONL file. This ensures that even if credential values somehow appear in tool outputs or LLM text (bypassing the placeholder system), they are caught at the persistence boundary. The `RedactSession()` function provides retroactive full-transcript redaction after a new credential is saved.

### Why Context Compaction

LLMs have finite context windows. As conversations grow, the full history eventually exceeds the limit. The `Compactor` addresses this with a `BeforeModelCallback` that:

1. Estimates token count for the current conversation (heuristic: ~4 chars per token).
2. If above 80% of the context window, splits the history into "old" and "recent" (last N messages preserved).
3. Sends old messages to the LLM with a summarization prompt.
4. Replaces old messages with the compact summary.
5. Ensures role alternation in the compacted history (some providers reject consecutive same-role messages).

Fallback: if summarization fails, truncation removes the oldest messages until under threshold.

## Architecture

### Storage Layout

```
~/.config/astonish/sessions/
  <app-name>/
    <user-id>/
      index.json              # Metadata: session ID, title, creation time, last activity
      <session-id>.jsonl      # Event transcript (one JSON object per line)
      <session-id>.jsonl      # ...
```

### Local Code project/workspace identity

Code uses a separate `session.FileStore` at `<sessionsDir>/code/` and app `astonish_code`; platform stores and remote session authorization are unchanged. Existing Code user identities are preserved: `codeUserIDForDir` hashes the trimmed absolute invocation-directory string with SHA-256 and appends its first eight bytes as 16 hex characters to `local_user_` (empty path falls back to `local_user`). No project-ID rewrite, canonical-path migration or transcript/PLAN.md relocation is performed.

Managed local workspaces add a registry at `GetConfigDir()/code-workspaces/<project-id>/`. Project identity derives from the canonical Git common directory, while each physical detached worktree has a UUID. Registry session bindings keep the actual app/user/session ownership. A separately locked `owners.json` records exact invocation, original-root and canonical aliases, allowing `/sessions` to discover registered project conversations from the original checkout without a global transcript scan. Previously used subdirectory/path aliases are discovered when registered by launching there. Non-Git Current sessions retain directory-only grouping.

Startup remains a fresh conversation unless the user explicitly resumes. Resume validates recorded ownership and the checkout before loading history; cross-workspace resume requests a same-terminal fresh Code process after cleanup, not a live tool-CWD change. Session history and plan restore use existing storage, but process-local tool/full-access grants, browser state and background jobs are not migrated. Only the resumed owner's existing durable broad-folder consent is restored; new sessions do not inherit it. Missing/removed/foreign checkouts report an error rather than reopening the transcript against different files.

Workspace exit retains files and history; explicit safe checkout removal retains registry/session bindings, JSONL/PLAN.md history and named branches. Checkout retention/removal is separate from ordinary explicit conversation deletion and compaction. A retained transcript does not automatically recreate its removed checkout. See [Managed Local Code Workspaces](code-workspaces.md) for writer leases, baseline capture, reviewed apply, explicit journal recovery, cleanup guards, shared resources and unsupported configurations. Windows runtime is unverified.

### Event Lifecycle

```
User sends message
    |
    v
ADK runner calls AppendEvent for each event:
  - User message event
  - LLM response events (text, function calls)
  - Function response events (tool results)
    |
    v
FileStore.AppendEvent():
  1. Redact credential values from event content
  2. Sanitize large blobs (strip base64 images)
  3. Append JSON line to .jsonl file
  4. Update in-memory event list
  5. Update metadata index (last activity timestamp)
```

### Session Loading

```
FileStore.Get()
  |
  v
1. Check in-memory cache
  |
  v
2. If miss: load metadata from index.json
  |
  v
3. Load events from .jsonl file
  |
  v
4. repairOrphanedToolCalls() -- inject synthetic responses for incomplete tool calls
  |
  v
5. sanitizeEventsOnLoad() -- strip base64 image data from historical events
  |
  v
6. Cache in memory, return session
```

### Parent-Child Sessions

Sub-agents (from `delegate_tasks` and fleet) create child sessions linked via `StateKeyParentID`:

- `Delete()` performs cascade deletion: when a parent session is deleted, all child sessions are also removed.
- `List()` returns only top-level sessions (excludes children) for a clean UI.
- Children share the parent's sandbox container via `NodeClientPool.Alias()`.

### Context Compaction Flow

```
BeforeModelCallback fires before each LLM API call
    |
    v
Compactor.ShouldCompact(contents, contextWindow)
    |  No: proceed normally
    v  Yes:
Split contents into old (to summarize) and recent (to preserve)
    |
    v
LLMFunc(summarization prompt + old messages)
    |  Success: replace old with summary
    v  Failure: truncate old messages instead
Ensure role alternation (no consecutive same-role messages)
    |
    v
Return compacted contents to LLM
```

## Oversized transcript lines

A single transcript record can become enormous when a tool response captures a
file that is one huge line (e.g. a generated `.codeintel/index.json`). Without a
guard this makes an entire session unreadable.

- **Reader limit.** `session.MaxTranscriptLineBytes` (10 MB) bounds a single
  JSONL record. `Transcript.ReadEvents` uses a `bufio.Reader` loop, not
  `bufio.Scanner` (which cannot recover after `ErrTooLong`).
- **Skip-and-warn.** An oversized line is skipped, not fatal: every other event
  is still returned, and a synthetic trailing `system` event
  (`transcript-skipped-lines`) reports how many lines and bytes were dropped, so
  the gap is visible rather than silent. `ReadEvents` returns a nil error in
  this case; it errors only on genuine I/O failure.
- **Redaction never drops content.** `RedactTranscript` passes oversized lines
  through unmodified. Only explicit repair removes lines.
- **Chain safety.** `FileStore.LatestDescendant` treats a present-but-unreadable
  transcript like a missing one and falls back to the last good ancestor.
- **Error surfacing.** `localAgentBackend.loadHistory` propagates load failures
  so the `/sessions` overlay renders "Failed to load session: …" instead of an
  empty body.
- **Prevention.** `read_file` caps output by bytes (`readFileSoftCapBytes`) in
  addition to lines, so no new transcript line can approach the reader limit.
- **Recovery.** `astonish sessions repair <id> [--dry-run]` walks the whole
  compaction chain (the poisoned file is usually the tip, not the ID typed),
  reports oversized lines per session, writes a `.bak`, and atomically rewrites
  the transcript with the oversized lines removed. Retained lines are copied
  byte-for-byte, preserving the header and JSONL format.

## Key Files

| File | Purpose |
|---|---|
| `pkg/session/file_store.go` | FileStore: JSONL persistence, CRUD, redaction, orphan repair, cascade delete |
| `pkg/session/compaction.go` | Compactor: token estimation, LLM summarization, truncation fallback |
| `pkg/session/transcript.go` | JSONL transcript reader/writer, oversized-line skip-and-warn, `ScanOversized`, `RepairOversized` |
| `pkg/session/trace.go` | Execution trace persistence (separate from session events) |

## Interactions

- **Agent Engine**: ChatAgent and AstonishAgent use `SessionService` for conversation persistence. The Compactor's `BeforeModelCallback` is wired into the agent's callback chain.
- **Credentials**: `RedactSession()` is called after `save_credential` for retroactive scrubbing. All events are redacted on persist.
- **Sandbox**: Session IDs map to containers via `SessionRegistry`. Session deletion triggers container cleanup.
- **Fleet**: Child sessions are linked to fleet parent sessions. Cascade deletion cleans up the full tree.
- **API/Studio**: Session list, create, delete, and message history endpoints operate on the FileStore.
- **Channels**: Each external channel conversation maps to a persistent session.
