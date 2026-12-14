# Managed Local Code Workspaces

## Purpose and boundary

An independent workspace is a **local linked Git worktree on its own managed branch** (`astonish/ws-<id8>`) with its own files, HEAD and index. Each workspace belongs to exactly one Code conversation (1:1). Two Code terminals can edit and commit the same paths without sharing a staging area. Open the original project as usual; Astonish records which private checkout belongs to each saved conversation. No remote repository, clone, fetch or push is required.

This is checkout isolation, **not a sandbox**. Code tools still run on the host with the user's OS permissions. Git objects, named branches, tags and repository configuration remain shared through Git's common directory. Global configuration and credentials, ports, Docker resources, databases, external services and unrestricted shell operations are not isolated. Do not share writable build directories as an isolation shortcut; install dependencies or provide secrets explicitly in each checkout when needed.

## Launch and terminal workflow

```sh
astonish code                                      # current checkout, unchanged default
astonish code --workspace independent               # managed-branch checkout from committed HEAD
astonish code --workspace independent --workspace-copy current-work
astonish code --workspace independent --workspace-base feature/base
astonish code --workspace ask                       # choose interactively
astonish code --resume <session-id>                 # explicit saved-session resume
astonish code --dir <managed-checkout>               # resumes the conversation that owns the checkout
```

`--dir`/`-C` selects the invocation directory. `--workspace-copy` accepts `committed` or `current-work`; base/copy options require `independent` or `ask`. Current-work capture requires HEAD, not an alternate base ref. Bare TTY `astonish` and ordinary `astonish code` continue to use Current workspace and start a fresh conversation, never implicitly resuming history.

In initialized local Code, `/new` offers **Work in current branch** (a fresh conversation in the existing files) and **Work in a workspace**. Workspace creation then asks for **Committed HEAD (clean base)** or **Include current staged, unstaged and untracked work**. The “Always current/independent” entries save the new-session picker preference; they do not change the ordinary CLI launch default. There is no separate workspace menu: a workspace is managed only through its session. `/sessions` discovers project conversations, including those in workspaces, and resuming one hands off to its checkout. Deleting the session deletes the checkout and its managed branch.

**1:1 ownership.** Opening a managed checkout without `--resume` (for example `astonish code --dir <checkout>`) resumes the checkout's root conversation instead of starting a second one; a freshly created workspace with no saved conversation opens fresh and binds its first conversation. Binding refuses a second, unrelated conversation (`workspace already belongs to another conversation`); compaction descendants of the owner resolve to the same root and stay allowed. Legacy registries that already contain several roots are retained and fail visibly as ambiguous rather than guessing. Moving an existing, previously unbound session into a workspace remains an explicit API preparation flow. An already workspace-bound conversation cannot be moved into another checkout.

**`/reintegrate`** is offered (palette and help) only in a Code session running inside the managed workspace it owns; elsewhere (original checkout, remote Chat, Bots) it is hidden and typing it explains that it needs a workspace session. See [Reintegration](#reintegration).

The bordered `/new` picker uses the active Code palette (including light palettes and `NO_COLOR`). Arrows or j/k select; Enter proceeds. Esc from the copy chooser returns to the two-row prompt; Esc closes the prompt and errors; `r` retries a failed preparation. Preparation shows an in-progress state and ignores duplicate/cancel input after dispatch. Busy turns, approvals, compaction and verification must finish or be cancelled before switching or mutating workspace state. Stale asynchronous replies are checked against picker generation, backend slot, transcript owner and session. Platform Chat and Bot surfaces do not acquire these Code-only capabilities.

## Creation and recorded baseline

`pkg/gitutil.CodeWorkspaceManager.Create` runs `git worktree add -b astonish/ws-<id8>`, creating a new managed branch (an existing branch of that name fails creation and is never reset) and leaving the source branch, HEAD, files and index alone. It records:

- the selected base commit;
- the logical staged tree;
- the complete initial working tree used as the integration baseline;
- the original project, source checkout, private checkout root and invocation subdirectory;
- Git administrative directory, lifecycle state and session bindings;
- `SourceBranch` (the original checkout's branch at creation, or the named `--workspace-base` branch) and `WorkspaceBranch` (the managed branch). Legacy detached records gain both on their first `/reintegrate`.

Committed mode uses the base commit tree for both staged/full trees. Current-work mode builds snapshots using **private temporary indexes**, preserving the staged-versus-working distinction. It verifies source HEAD, index bytes and captured work before/after materialization and rejects detected changes rather than silently stashing or resetting. Copied untracked files remain untracked in the new index. Ignored files are not copied; additional untracked exclusions include `.env`, `.env.*`, `*.pem`, `*.key`, `node_modules`, `vendor`, `.venv`, `venv`, `__pycache__`, `.cache`, `dist`, `build` and `target`. Tracked files are not silently excluded, so this is not a guarantee that a repository contains no secrets.

Initial objects are pinned under `refs/astonish/workspaces/<workspace-id>/{committed,staged,full}` in the shared repository. These refs are local, not new remote repositories; they record the creation baseline and are removed with the session's workspace. Launching from a subdirectory preserves the corresponding subdirectory if available and safe, otherwise falls back to the worktree root.

## Storage, identity and locks

The launcher uses the canonical configuration directory returned by `config.GetConfigDir()` (XDG config override or the platform configuration/application-data fallback):

```text
<configDir>/code-workspaces/<project-id>/
  registry.json                   # versioned project + workspace records
  registry.lock                   # permanent registry mutation lock
  delete-session-<session-id>.json # validated full-tree deletion journal while pending
  delete-session-<session-id>.json.lock # permanent per-root deletion lock
  owners.json                     # registered directory-owner aliases
  owners.json.lock
  <workspace-id>.writer.lock      # exclusive managed Code writer lease
  integration.lock                # serialized project integration operations
  reintegrate-<workspace-id>.json # pending reintegration stash journal
  apply-journal.json              # legacy apply recovery, when present
  applied-<workspace-id>.json      # legacy apply receipt
  worktrees/<workspace-id>/       # private checkout
```

Project ID is the hex encoding of the first 16 SHA-256 bytes of the **canonical Git common-directory path**. `ResolveProject` preserves the registry's initially recorded original checkout even when invoked from a managed worktree. Physical workspace identity is a UUID and is separate from transcript storage identity. Moving a repository/configuration tree is not an automatic identity migration.

Registry reads/mutations take the permanent sidecar lock; mutations reload the latest record, write a 0600 temporary file, sync, rename and sync the directory. Owner aliases use their own sidecar lock and synced temporary-file rename. Private managed directories are created with 0700 permissions. Registry/lock safety checks reject unsafe files and managed-root symlink ancestry; validation checks canonical checkout paths, common-directory identity, recorded Git administrative directory and its worktree backlink. These checks are not a security boundary against a malicious same-user process racing filesystem changes.

A managed Code writer holds `<workspace-id>.writer.lock` for its process lifetime, with validation both before and after acquisition. Another cooperating Code writer receives a busy/unavailable error; OS locks release on process death. Lock files remain on disk—file existence does not mean the lock is held. Registry locks protect metadata, not tool execution; the writer lease protects a managed checkout, not arbitrary external editors/Git commands or multiple Current sessions in the original checkout. Integration uses an additional project lock and, for a managed target, its writer lease.

## Sessions and fresh-process handoff

Existing Code transcript identities and paths remain unchanged: `codeUserIDForDir` produces `local_user_` plus the first eight SHA-256 bytes of the trimmed absolute invocation path (16 hex characters), with `local_user` as the empty-path fallback. It does **not** replace that hash with project ID or retroactively canonicalize old identities. Code remains in `<sessionsDir>/code/`, under app `astonish_code` and the recorded user ID, with existing JSONL and PLAN.md sidecars.

`owners.json` adds exact invocation, original-root and canonical-path aliases for project grouping; workspace session bindings retain the session's app/user identity. Discovery enumerates registered project owners, not every local transcript. Legacy subdirectory/path aliases become discoverable when registered by a launch from that path; no global migration or scan is implied. Explicit resume validates metadata and binding ownership before opening history. Workspace lookup resolves bound transcripts to a conversation root using exact same-app/user ancestor metadata; a root and its compaction descendants may share one checkout. Distinct roots in an existing row are ambiguous, zero bindings are orphaned, and missing/foreign metadata fails visibly, retaining files instead of guessing or starting fresh. `resolveWorkspaceConversation` supplies both row title/root ID and workspace-ID-only launch; history follows that root's latest readable same-owner descendant. Registry binding writes reject a session already bound elsewhere atomically under the registry lock; lookup rejects legacy duplicates rather than choosing the oldest checkout. Session labels, handoff preparation, in-process resume and startup resolution use the shared conversation lookup, so a child-only binding still identifies the root as a workspace session. A typed workspace handoff returned by history loading exits the TUI for relaunch rather than rendering a load error. A missing/removed/foreign checkout fails visibly; it is not automatically recreated or resumed in the wrong directory. Checkout removal retains history, but retained history alone does not make that checkout executable again.

A cross-compaction **rollback** keeps the selected ancestor's exact app/user binding and retires only validated descendant bindings from that same workspace. This is metadata reconciliation (`RetireSessionBindings`), not session-deletion workspace cleanup: it never calls `ForgetSessions`, removes the checkout, drops baseline refs/receipts, changes lifecycle state, or releases the active writer lease. Descendant checkpoints/transcripts/plan sidecars and indices are removed leaf-first, with failures returned to the caller. Before mutations, the launcher validates the complete descendant tree and writes a synced, atomically renamed `<sessionsDir>/code/rollback-<owner-id>.json` intent under a permanent sidecar lock. It retains the selected target, project/storage and exact identities plus the latest explicit folder settings so an index or registry failure can be retried after reopening the FileStore and explicitly resuming the surviving ancestor (ordinary resume may follow a still-live, exact journal descendant after partial deletion). A pending intent only permits that same rollback target; new/mismatched children or foreign metadata fail closed. Retry completes metadata retirement without reconstructing identities from missing descendant indices, and clears the intent after permission persistence succeeds. The workspace resolver remains strict: stale missing bindings are errors, not silently ignored. These trusted local journals do not protect against malicious same-user metadata edits.

New Code delegates use the verified persisted parent's `astonish_code` app and exact user identity; Chat delegates retain their existing identity. Rollback never whitelists foreign identities for deletion. Legacy `astonish` delegate roots are preserved only when their exact same-user identity and durable immutable handoff prove their original Code parent/child/name/attempt. The rollback journal retains those original edges; `SessionIndex.ReparentExact` changes the validated roots' metadata parent to the retained owner and records `rollbackParentId` as their original validated edge before any cascade deletion, leaving their transcripts, plans, checkpoints and entire subtrees untouched. Unknown cross-app children, foreign users and missing/mismatched provenance fail closed before rollback mutation; legacy system-user fallback records without same-owner proof remain blocked, not deleted. Retry revalidates provenance against the recorded original parent and accepts only the original edge or the already-reparented retained-owner edge. Preservation does not migrate transcript identities or rewrite immutable handoffs. Resume, rollback ancestry and workspace conversation lookup distinguish same-app delegates from compaction using durable attempt state; delegate compaction archives retain that same state. Delegation detail and legacy rollback preservation validate every archive against the original tip's immutable child/name/capture, including the original parent or rollback's recorded original edge, rather than treating an archive's new ID and empty title as a new attempt.

A cross-workspace transition returns a typed launch request, closes the current TUI/runtime resources and writer lease, then starts **a fresh Code process in the same terminal**. Unix uses executable replacement; the Windows implementation starts a child attached to the same standard streams, but Windows runtime behavior is unverified. Directory resolution happens before factory/model/tools and project guidance initialization. This is not a live `os.Chdir` of an agent with tools, delegates or verification running.

The handoff argument allowlist carries destination, optional session ID, configured model pin, explicit theme, debug and explicitly configured auto-approve (`--yolo`) behavior. Saved history/plan and ordinary saved theme preferences are loaded through their existing stores. Process-local tool/folder grants and a session-local full-access policy are not copied. Existing owner-validated durable broad-folder consent is rehydrated only when resuming its owning session; new sessions do not inherit it. Explicit launch auto-approve remains explicit user configuration, not a restored session permission. Live browser sessions, background jobs and other transient resources are not migrated; factory-owned MCP cleanup must not close another runtime's manager. A failed launch retains prepared files and reports recovery via `astonish code --dir <path>`.

## Metadata-driven session discovery

`/sessions` takes one session-index snapshot and one project workspace-registry snapshot, then joins registered directory owners and exact managed bindings in memory. Compaction ancestry is memoized across bindings; row ordering follows the selected compaction tip's metadata timestamp while titles and IDs remain those of the conversation root. Newer delegated children do not advance their parent's timestamp or acquire its workspace destination. Duplicate or foreign exact bindings withhold a destination instead of selecting a checkout. Pending deletion journals remain separately discoverable after index cleanup.

The file session index persists a lightweight delegation-identity hash plus a known marker. Create, append, compaction archive/rewrite and truncation update this projection. Discovery never opens JSONL history, including after a restart. Legacy records without the marker are conservatively treated as unknown edges; normal explicit history loading opportunistically persists their projection, without a global migration or picker-time transcript scan. Until that load, a legacy root can appear with its root timestamp and without a descendant-only workspace hint.

These are presentation hints, not authorization: explicit resume, launch and rollback continue to use authoritative transcript provenance, exact app/user ownership and live registry/checkout validations. Resume still falls back from a missing or unreadable tip to its last readable ancestor. No transcript identity, path, grant or handoff contract changes.

## Reintegration

`/reintegrate` brings the workspace's work back onto its `SourceBranch` as **one squash commit**. Git steps are deterministic `pkg/gitutil` operations under the project `integration.lock`; the AI is used only for conflict resolution (visible agent turns) and the commit message.

```
/reintegrate
  └─ Prepare
       commit workspace WIP → git merge <SourceBranch> into the workspace
       ├─ conflicts → agent turn resolves in the workspace → Prepare again (≤3 attempts)
       └─ ready (reports dirty files in the original checkout)
  └─ original dirty? → prompt "Allow stash → merge → stash pop?" (n/Esc = nothing changed)
  └─ Finish
       source moved since Prepare → back to Prepare (≤3 times)
       stash push -u (journaled) → git merge --squash <WorkspaceBranch> → commit(message)
       → stash pop
         ├─ conflicts → agent turn resolves in the original checkout → CompleteStashPop
         └─ clean → journal removed
       → workspace branch reset to the new source tip (the session keeps working)
```

- **Order.** The source branch is merged into the workspace first, so every conflict is resolved inside the isolated checkout; the squash into the original checkout is then conflict-free. Internal workspace WIP/merge commits run with `core.hooksPath=/dev/null`; the user's squash commit in the original checkout runs normal hooks.
- **Preconditions.** The original checkout must be on `SourceBranch` with no Git operation in progress (otherwise `/reintegrate` stops with the expected and actual branch). A pending legacy `apply-journal.json` is recovered via `RecoverApply` first and fails closed exactly as before.
- **Conflicts.** Merge-conflict paths are recorded in `<gitdir>/astonish-reintegrate-conflicts`. Prepare concludes the merge only when no unmerged paths and no `<<<<<<<`/`>>>>>>>` markers remain. The TUI caps resolution at three attempts and pauses (“run /reintegrate to continue”) if the resolution turn is cancelled or fails; MERGE_HEAD keeps the state resumable.
- **Uncommitted changes.** The original checkout is never stashed without the explicit `y`. The stash SHA, source branch, message and pop conflicts are written to the synced, atomically renamed `reintegrate-<workspace-id>.json` before the merge. A conflicting pop keeps the stash; the stash-pop resolution turn gets a **turn-scoped** folder grant to the original checkout (process-local, revoked at turn end, never persisted). `CompleteStashPop` unstages, verifies that no markers or unmerged paths remain and only then drops exactly the journaled stash entry. Failures report the stash ref; the stash is never dropped on error. The original checkout is never `reset --hard`.
- **Commit message.** One non-streaming call to the session model with the session title and `git diff --stat`; on failure or without a model the session title (then `astonish: reintegrate workspace <id8>`) is the subject.
- **Outcome.** Success reports `Reintegrated into <source> as <sha7> '<subject>'`; no difference reports `Nothing to reintegrate.`

Legacy forward apply (whole-file copy with review digests and receipts) is removed. Its on-disk journal and receipts remain recoverable and still block session cleanup until recovered.

## Lifetime and explicit cleanup

Exit releases the writer lease and retains workspace files, conversation and plan history. Registry states include `preparing`, `ready`, `retained`, `cleanup-blocked` and `removed`: creation records preparing before Git mutation, marks ready on success and cleanup-blocked on preparation failure; normal launcher shutdown marks a managed workspace retained. Removed is a retained metadata/history record, not an auto-recreation instruction. A crash can leave the last recorded state behind; activity is determined by the lease, not the label alone.

**Delete session** in Code is a separate destructive operation: its confirmation warns that an exclusively owned managed workspace, dirty/staged/untracked/ignored files and detached commits will be discarded. The original checkout and user branches/tags are preserved; only the recorded `astonish/ws-*` `WorkspaceBranch` is deleted after the checkout is removed. A pending reintegration stash journal blocks deletion (`run /reintegrate to finish`). Deletion collects the entire child-session tree, resolves each transcript's recorded app/user identity, and removes its checkpoints, plan sidecars and transcripts as well as exact workspace bindings. A checkout shared with a session outside that tree is retained until its last owning session is deleted. A session without a managed workspace never causes checkout deletion.

Workspace cleanup validates ownership and holds the integration, writer and registry locks; it uses a single `git worktree remove --force`, never a recursive arbitrary-path deletion or double force. Another active writer, a Git-locked checkout, pending legacy apply recovery or a pending reintegration stash blocks deletion visibly and keeps the conversation available for retry. Workspace cleanup first persists a `deleting` intent before invoking Git; an interrupted attempt can be retried after verifying the checkout, Git administration directory and worktree registration. Ownership is re-evaluated under the integration lock when removing bindings, so concurrent deletion of the last sessions cannot leave an unowned checkout. Physical removal leaves a temporary removed record with its exact app/user/session bindings until both transcript removal and the fallible session-index deletion succeed. A transcript or index cleanup failure retains project discovery after reopening from the original checkout, allowing deletion to be retried without recreating or removing the checkout twice. Before destructive workspace or transcript cleanup, the launcher writes a synced, atomically renamed project-scoped `delete-session-<session-id>.json` journal under a permanent per-root lock. It records the validated full child tree, project, storage location and directory-owner identity; retries use this complete tree rather than reconstructing it from partially removed indices. Reads reject mismatched projects, storage, app/user identities, unsafe components and inconsistent remaining children. Pending roots remain discoverable in `/sessions` even after all session indices disappear, and the journal is cleared only after `ForgetSessions` succeeds. This preserves retry across a fresh FileStore/manager launch from the original checkout, including a failure after final index deletion or during partial child-index cleanup. Like the other private registries, this journal is not a security boundary against a malicious same-user process rewriting trusted metadata. Only then does successful metadata cleanup remove the unused record, apply receipt and private baseline refs. Permanent lock files and project-wide owner/registry files remain because they are shared coordination data, not dedicated session files. Cleanup is not an atomic transaction across Git and transcript storage; a partial failure can leave some dedicated files already removed, but errors are reported rather than claiming success.

When deleting the workspace currently running Code, the backend returns an internal `WorkspaceLaunchRequest.DeleteSessionID` handoff. The TUI quits and joins owned resources before releasing the writer lease; `RunCodeWorkspaceHandoff` then finishes deletion from the original checkout and opens a fresh Code process there. The deletion ID is not exposed as a CLI flag or propagated to the new process. Busy turns, approvals, compaction and verification block deletion; dispatched deletion ignores duplicate/cancel input. Exit without deletion continues to retain all workspace files and history.

### Legacy delegates during session deletion

Deletion accepts legacy `astonish` delegates with the root's exact owner or the shared runner's system-user fallback only when their immutable handoff validates the original attempt and every compaction archive. A cross-app parent edge alone is never sufficient. Rollback-reparented delegates must retain the validated original `rollbackParentId`; unrelated, foreign, unproven or mismatched descendants block the entire operation before cleanup. Unlike rollback preservation, deletion removes these proven delegates and their archives using each transcript's exact recorded app/user identity.

Delegates created **before** immutable handoffs existed have no provenance to validate. Deletion accepts such a pre-handoff `astonish` delegate only structurally (`validatePreHandoffDelegate`): the root owner or system-user fallback; no fleet, workspace or `rollbackParentId` metadata; an empty index delegation-identity hash; a metadata parent that is either a Code session of the same owner or an already-accepted pre-handoff delegate with the identical app/user (covering their compaction archives and nested delegates); and a transcript carrying none of the delegation attempt keys (`astonish_delegation_handoff`, `batch_id`, `task_id`, `child_session_id`, `attempt`), with any persisted parent hint matching. A delegate carrying any of those keys must pass full handoff validation, so a damaged or edited record never downgrades to this rule. The deletion journal records accepted IDs in `pre_handoff_delegations`; retries revalidate them against the recorded tree, tolerating transcripts already removed by partial cleanup. Rollback preservation is unchanged and still requires handoff proof.

The private deletion journal additionally captures each validated legacy attempt's immutable handoff, exact member identities and its current Code parent. Retry requires that proof for every mixed-identity member, validates surviving transcripts against the saved capture, and compares remaining metadata including `rollbackParentId`, title and fleet/workspace markers. Missing transcripts or indices after partial cleanup do not erase the original authorization evidence. Existing same-owner Code-only journals remain valid; mixed-identity journals without proven attempt records fail closed. Shared-checkout ownership, active-writer handoff and workspace-first cleanup ordering remain unchanged.

## Supported scope and verification

Independent creation requires Git with linked-worktree support and a committed HEAD. Non-Git directories remain usable in Current mode; bare repositories, unborn repositories, submodules (including repositories containing gitlinks), sparse checkouts and unresolved index conflicts are unsupported for independent creation. Reintegration uses Git merges, so binary files and executable bits follow Git semantics; symlink/submodule-specific integration and pushing to remotes are out of scope.

Focused coverage lives in `pkg/gitutil/code_workspace*_test.go`, `pkg/session/index_test.go`, `pkg/launcher/code_workspaces_test.go`, `pkg/launcher/code_workspace_reintegrate_test.go`, `pkg/tui/code_workspaces_test.go`, `pkg/tui/code_reintegrate_test.go` and real CLI PTY workspace tests under `cmd/astonish/` (`-tags=pty`, including `code_workspace_reintegrate_pty_test.go`). These separate storage/concurrency, lifecycle, UI and executable-handoff checks. Consult the execution results for tests actually run: source coverage alone is not proof of a live platform or Windows terminal. Windows runtime and interference from unmanaged external writers are explicitly outside established acceptance guarantees.
