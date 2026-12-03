package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/gofrs/flock"
	adksession "google.golang.org/adk/session"
)

// This rollback-only journal retains validated identities across partial index
// deletion. It never participates in destructive workspace/session cleanup.
type codeRollbackIntent struct {
	Preserved      []persistentsession.SessionMeta `json:"preserved,omitempty"`
	Owner          persistentsession.SessionMeta   `json:"owner"`
	Descendants    []persistentsession.SessionMeta `json:"descendants"`
	Active         string                          `json:"active"`
	Target         int                             `json:"target"`
	Storage        string                          `json:"storage"`
	Project        gitutil.ProjectIdentity         `json:"project"`
	WorkspaceID    string                          `json:"workspace_id"`
	FolderSettings agent.CodeSessionFolderSettings `json:"folder_settings"`
}

func (b *localAgentBackend) prepareCodeRollback(ctx context.Context, active, owner string, target int) (*codeRollbackIntent, func(), error) {
	if !codeDeletionComponent.MatchString(owner) {
		return nil, nil, gitutil.ErrWorkspaceOwnership
	}
	path := filepath.Join(b.fileStore.BaseDir(), "rollback-"+owner+".json")
	for _, p := range []string{path, path + ".lock"} {
		if st, err := os.Lstat(p); err == nil && !st.Mode().IsRegular() {
			return nil, nil, gitutil.ErrWorkspaceOwnership
		} else if err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
	}
	lock := flock.New(path+".lock", flock.SetPermissions(0600))
	ok, err := lock.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil || !ok {
		if err == nil {
			err = gitutil.ErrWorkspaceBusy
		}
		return nil, nil, err
	}
	release := func() { _ = lock.Unlock() }
	fail := func(err error) (*codeRollbackIntent, func(), error) { release(); return nil, nil, err }
	in := &codeRollbackIntent{}
	data, err := os.ReadFile(path)
	pending := err == nil
	if pending {
		if err := json.Unmarshal(data, in); err != nil {
			return fail(err)
		}
		if in.Owner.ID != owner || in.Target != target || in.Storage != b.fileStore.BaseDir() {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
	} else {
		if !os.IsNotExist(err) {
			return fail(err)
		}
		// Unlike AncestorChain, this walk propagates missing/foreign metadata and cycles.
		seen := map[string]bool{}
		cur := active
		found := false
		for cur != "" {
			if seen[cur] {
				return fail(gitutil.ErrWorkspaceOwnership)
			}
			seen[cur] = true
			meta, err := b.fileStore.GetSessionMeta(cur)
			if err != nil {
				return fail(err)
			}
			if meta == nil || meta.AppName != codeAppName || meta.UserID != b.effectiveUserID() {
				return fail(gitutil.ErrWorkspaceOwnership)
			}
			if cur == owner {
				in.Owner = *meta
				found = true
			}
			if meta.ParentID != "" {
				parentMeta, parentErr := b.fileStore.GetSessionMeta(meta.ParentID)
				if parentErr != nil || parentMeta == nil || parentMeta.AppName != codeAppName || parentMeta.UserID != b.effectiveUserID() {
					return fail(gitutil.ErrWorkspaceOwnership)
				}
				if !b.fileStore.IsCompactionEdge(*parentMeta, *meta) {
					break
				}
			}
			cur = meta.ParentID
		}
		if !found {
			return fail(fmt.Errorf("rollback point session %q is not on the active chain", owner))
		}
		in.Active, in.Target, in.Storage = active, target, b.fileStore.BaseDir()
		// Collect the whole tree: FileStore.Delete also cascades immediate children,
		// including children that are not on the active linear compaction chain.
		metas := []persistentsession.SessionMeta{in.Owner}
		collected := map[string]bool{in.Owner.ID: true}
		for i := 0; i < len(metas); i++ {
			children, err := b.fileStore.ListChildren(metas[i].ID)
			if err != nil {
				return fail(err)
			}
			for _, child := range children {
				if collected[child.ID] {
					return fail(gitutil.ErrWorkspaceOwnership)
				}
				collected[child.ID] = true
				if child.AppName != in.Owner.AppName {
					if err := b.validateLegacyRollbackDelegate(ctx, child, child.ParentID, in.Owner.UserID); err != nil {
						return fail(err)
					}
					in.Preserved = append(in.Preserved, child)
					continue // preserve the entire subtree, never pass it to cascade deletion
				}
				metas = append(metas, child)
			}
		}
		in.Descendants = metas[1:]
		if w := b.workspace; w != nil {
			in.Project = w.project
			r, binding, err := w.manager.FindSession(ctx, w.project, active)
			if err == nil {
				if binding.AppName != codeAppName || binding.UserID != in.Owner.UserID {
					return fail(gitutil.ErrWorkspaceOwnership)
				}
				in.WorkspaceID = r.ID
			} else if !errors.Is(err, os.ErrNotExist) {
				return fail(err)
			}
		}
	}
	// Validate every affected app/user and edge before any file restoration or deletion.
	if in.Owner.AppName != codeAppName || in.Owner.UserID != b.effectiveUserID() {
		return fail(gitutil.ErrWorkspaceOwnership)
	}
	if w := b.workspace; w != nil {
		if in.Project != w.project {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
	} else if in.WorkspaceID != "" {
		return fail(gitutil.ErrWorkspaceOwnership)
	}
	index, err := b.fileStore.Index().Load()
	if err != nil {
		return fail(err)
	}
	seen := map[string]bool{}
	metas := append([]persistentsession.SessionMeta{in.Owner}, in.Descendants...)
	for i, meta := range metas {
		if !codeDeletionComponent.MatchString(meta.ID) || meta.AppName != in.Owner.AppName || meta.UserID != in.Owner.UserID || seen[meta.ID] || (i > 0 && !seen[meta.ParentID]) {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
		seen[meta.ID] = true
		live, exists := index.Sessions[meta.ID]
		if !exists && !(pending && i > 0) {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
		if exists && (live.AppName != meta.AppName || live.UserID != meta.UserID || live.ParentID != meta.ParentID) {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
	}
	if !seen[in.Active] {
		return fail(gitutil.ErrWorkspaceOwnership)
	}
	// Resume follows the newest surviving tip after a partial deletion. Only a
	// live, exact member of the fully validated journal may retry.
	if !seen[active] {
		return fail(gitutil.ErrWorkspaceOwnership)
	}
	if _, exists := index.Sessions[active]; !exists {
		return fail(gitutil.ErrWorkspaceOwnership)
	}
	preserved := map[string]bool{}
	for _, meta := range in.Preserved {
		if seen[meta.ID] || preserved[meta.ID] || !seen[meta.ParentID] {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
		live, exists := index.Sessions[meta.ID]
		if !exists || live.AppName != meta.AppName || live.UserID != meta.UserID || live.Title != meta.Title || live.FleetKey != meta.FleetKey || live.FleetName != meta.FleetName || live.IssueNumber != meta.IssueNumber || live.Repo != meta.Repo || live.WorkspaceDir != meta.WorkspaceDir || (live.ParentID != meta.ParentID && !(pending && live.ParentID == owner)) {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
		// The journal captures the edge before this rollback, not necessarily
		// the original runner edge. On retries only the exact retained owner
		// may replace that captured parent, and original provenance must stay.
		expectedOriginal := meta.RollbackParentID
		if pending && live.ParentID == owner && meta.ParentID != owner && expectedOriginal == "" {
			expectedOriginal = meta.ParentID
		}
		if live.RollbackParentID != expectedOriginal {
			return fail(gitutil.ErrWorkspaceOwnership)
		}
		// Validate the current, already identity-checked edge separately from
		// the immutable handoff. Do not rewrite the journal's pre-move edge.
		if err := b.validateLegacyRollbackDelegate(ctx, live, live.ParentID, in.Owner.UserID); err != nil {
			return fail(err)
		}
		preserved[meta.ID] = true
	}
	for _, meta := range metas {
		children, err := b.fileStore.ListChildren(meta.ID)
		if err != nil {
			return fail(err)
		}
		for _, child := range children {
			if preserved[child.ID] {
				continue
			}
			if !seen[child.ID] || child.AppName != in.Owner.AppName || child.UserID != in.Owner.UserID {
				return fail(gitutil.ErrWorkspaceOwnership)
			}
		}
	}
	if in.WorkspaceID != "" {
		w := b.workspace
		r, err := w.manager.Get(ctx, w.project, in.WorkspaceID)
		if err != nil {
			return fail(err)
		}
		if err := w.manager.Validate(ctx, *r); err != nil {
			return fail(err)
		}
		ownerBound := false
		for _, meta := range metas {
			other, binding, err := w.manager.FindSession(ctx, w.project, meta.ID)
			if err == nil && meta.ID == in.Owner.ID {
				ownerBound = true
			}
			if err == nil && (other.ID != r.ID || binding.AppName != meta.AppName || binding.UserID != meta.UserID) {
				return fail(gitutil.ErrWorkspaceOwnership)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fail(err)
			}
		}
		// Establish the retained exact binding before any descendant can be removed.
		if !ownerBound {
			if err := w.manager.BindSession(ctx, w.project, r.ID, rollbackBinding(in.Owner)); err != nil {
				return fail(err)
			}
		}
	}
	if b.result != nil && b.result.ChatAgent != nil {
		ids := []string{active}
		if pending {
			ids = nil
			for _, meta := range metas {
				ids = append(ids, meta.ID)
			}
		}
		for _, id := range ids {
			// A failed deletion may have removed the original active session.
			// The intent remains authoritative until a trusted surviving session
			// records a newer choice; an older survivor must not erase the snapshot.
			if _, exists := index.Sessions[id]; !exists {
				continue
			}
			if err := b.hydrateCodeFolders(ctx, id); err != nil {
				return fail(err)
			}
			p := b.result.ChatAgent.GetOrCreateAuthPolicy(id)
			current := p.CodeSessionFolders()
			if !pending || current.Generation > in.FolderSettings.Generation || (current.Generation == in.FolderSettings.Generation && !current.AllFolders) {
				in.FolderSettings = current
			}
			p.RevokeCodePlanFullAccess()
		}
	}
	// Persist reconciled consent before truncation can erase the newer event.
	if pending || len(in.Descendants) > 0 || len(in.Preserved) > 0 {
		data, err := json.Marshal(in)
		if err != nil {
			return fail(err)
		}
		f, err := os.CreateTemp(b.fileStore.BaseDir(), ".rollback-*")
		if err != nil {
			return fail(err)
		}
		defer os.Remove(f.Name())
		if err = f.Chmod(0600); err == nil {
			_, err = f.Write(data)
		}
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
		if err != nil {
			return fail(err)
		}
		if err = os.Rename(f.Name(), path); err != nil {
			return fail(err)
		}
		if err = syncDeletionIntentDir(path); err != nil {
			return fail(err)
		}
	}
	return in, release, nil
}

func rollbackBinding(meta persistentsession.SessionMeta) gitutil.SessionBinding {
	return gitutil.SessionBinding{SessionID: meta.ID, AppName: meta.AppName, UserID: meta.UserID}
}

func (b *localAgentBackend) validateLegacyRollbackDelegate(ctx context.Context, meta persistentsession.SessionMeta, parent, owner string) error {
	// A cross-app edge alone is not ownership. Only an exact same-user legacy
	// delegate with durable immutable runner provenance can be preserved.
	if !codeDeletionComponent.MatchString(meta.ID) || meta.AppName != "astonish" || meta.UserID != owner || meta.FleetKey != "" || meta.WorkspaceDir != "" {
		return gitutil.ErrWorkspaceOwnership
	}
	resp, err := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: meta.AppName, UserID: meta.UserID, SessionID: meta.ID})
	if err != nil || resp == nil || resp.Session == nil {
		return gitutil.ErrWorkspaceOwnership
	}
	captured, _ := resp.Session.State().Get(agent.DelegationHandoffStateKey)
	text, ok := captured.(string)
	var record agent.DelegationHandoff
	if !ok || len(text) > agent.DelegationHandoffMaxBytes || json.Unmarshal([]byte(text), &record) != nil {
		return gitutil.ErrWorkspaceOwnership
	}
	tip, err := b.fileStore.GetSessionMeta(record.ChildSessionID)
	if err != nil || tip == nil {
		return gitutil.ErrWorkspaceOwnership
	}
	_, _, lineage, err := b.resolveLocalDelegationLineage(ctx, *tip, parent, owner)
	if err != nil {
		return gitutil.ErrWorkspaceOwnership
	}
	for _, member := range lineage {
		if !codeDeletionComponent.MatchString(member.ID) || member.FleetKey != "" || member.WorkspaceDir != "" {
			return gitutil.ErrWorkspaceOwnership
		}
	}
	for _, member := range lineage {
		if member.ID == meta.ID {
			return nil
		}
	}
	return gitutil.ErrWorkspaceOwnership
}

func (b *localAgentBackend) finishCodeRollback(ctx context.Context, in *codeRollbackIntent) error {
	// Reparent validated legacy roots before FileStore.Delete can cascade. This
	// is metadata-only; transcripts, plans, checkpoints and their subtrees stay.
	if err := b.fileStore.Index().ReparentExact(in.Preserved, in.Owner); err != nil {
		return fmt.Errorf("preserve legacy rollback delegates: %w", err)
	}
	// Delete leaves first so FileStore's cascade cannot silently delete an
	// unprocessed child's checkpoints or swallow its transcript removal error.
	for i := len(in.Descendants) - 1; i >= 0; i-- {
		meta := in.Descendants[i]
		if b.checkpoints != nil {
			if err := b.checkpoints.DeleteSession(meta.ID); err != nil {
				return fmt.Errorf("remove rollback checkpoints: %w", err)
			}
		}
		for _, suffix := range []string{".PLAN.md", ".jsonl"} {
			path := filepath.Join(b.fileStore.BaseDir(), meta.AppName, meta.UserID, meta.ID+suffix)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove rollback session data: %w", err)
			}
		}
		if err := b.sessionSvc.Delete(ctx, &adksession.DeleteRequest{AppName: meta.AppName, UserID: meta.UserID, SessionID: meta.ID}); err != nil {
			return fmt.Errorf("delete rollback descendant %s: %w", meta.ID, err)
		}
	}
	if in.WorkspaceID != "" {
		bindings := make([]gitutil.SessionBinding, 0, len(in.Descendants))
		for _, meta := range in.Descendants {
			bindings = append(bindings, rollbackBinding(meta))
		}
		w := b.workspace
		if err := w.manager.RetireSessionBindings(ctx, w.project, in.WorkspaceID, rollbackBinding(in.Owner), bindings); err != nil {
			return fmt.Errorf("retire rollback bindings: %w", err)
		}
	}
	return nil
}

func (b *localAgentBackend) clearCodeRollback(in *codeRollbackIntent) error {
	path := filepath.Join(b.fileStore.BaseDir(), "rollback-"+in.Owner.ID+".json")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return syncDeletionIntentDir(path)
}
