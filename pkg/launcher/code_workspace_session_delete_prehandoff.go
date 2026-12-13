package launcher

import (
	"context"
	"os"
	"path/filepath"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adksession "google.golang.org/adk/session"
)

// preHandoffDelegationStateKeys are the durable attempt keys written by the
// current delegate runner. A delegate carrying any of them must be proven by
// its immutable handoff (captureDeletionLegacy); it can never fall back to the
// pre-handoff rule below, so a damaged or edited record still fails closed.
var preHandoffDelegationStateKeys = []string{agent.DelegationHandoffStateKey, "batch_id", "task_id", "child_session_id", "attempt"}

// validatePreHandoffDelegate accepts a legacy `astonish` delegate created
// before delegates persisted an immutable handoff record. Such a session has
// no provenance to validate, so acceptance is purely structural:
//
//   - shared delegate app (`astonish`) with the root owner or the shared
//     runner's system-user fallback, no fleet/workspace/rollback metadata;
//   - its metadata parent is either a Code session of the same owner or an
//     already-accepted pre-handoff delegate with the identical app/user
//     (compaction archives and nested delegates of an old attempt);
//   - its transcript (when required, or when still present) carries none of
//     the delegation attempt keys, its index identity hash is empty, and any
//     persisted parent hint matches.
//
// anchors maps each accepted delegate to the Code session that owns its
// chain; it is updated on success. requireTranscript is true for a fresh
// deletion and false for journal retries after partial transcript removal.
func (b *localAgentBackend) validatePreHandoffDelegate(ctx context.Context, meta, parent persistentsession.SessionMeta, owner string, anchors map[string]string, requireTranscript bool) error {
	fail := gitutil.ErrWorkspaceOwnership
	if meta.AppName != "astonish" || !localDelegationOwnerAllowed(meta, owner) || !codeDeletionComponent.MatchString(meta.ID) ||
		meta.FleetKey != "" || meta.WorkspaceDir != "" || meta.RollbackParentID != "" || meta.ParentID == "" || meta.ParentID != parent.ID ||
		// The index projection records a non-empty hash once a handoff or
		// attempt identity was ever persisted; such a session is not legacy
		// even if its transcript is now missing or emptied.
		meta.DelegationIdentityHash != "" {
		return fail
	}
	anchor := ""
	switch {
	case parent.AppName == codeAppName && parent.UserID == owner:
		anchor = parent.ID
	case anchors[parent.ID] != "" && parent.AppName == meta.AppName && parent.UserID == meta.UserID:
		anchor = anchors[parent.ID]
	default:
		return fail
	}
	if b.fileStore == nil {
		return fail
	}
	path := filepath.Join(b.fileStore.BaseDir(), meta.AppName, meta.UserID, meta.ID+".jsonl")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if requireTranscript {
			return fail
		}
		anchors[meta.ID] = anchor
		return nil
	} else if err != nil {
		return err
	}
	resp, err := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: meta.AppName, UserID: meta.UserID, SessionID: meta.ID})
	if err != nil || resp == nil || resp.Session == nil {
		return fail
	}
	state := resp.Session.State()
	for _, key := range preHandoffDelegationStateKeys {
		if _, err := state.Get(key); err == nil {
			return fail
		}
	}
	if hint, err := state.Get(persistentsession.StateKeyParentID); err == nil && hint != meta.ParentID && hint != anchor {
		return fail
	}
	anchors[meta.ID] = anchor
	return nil
}
