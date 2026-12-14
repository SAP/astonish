package gitutil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofrs/flock"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var ErrWorkspaceRecoveryRequired = errors.New("workspace apply recovery required")

type workspaceApplyJournal struct {
	Version           int               `json:"version"`
	WorkspaceID       string            `json:"workspace_id"`
	TargetRoot        string            `json:"target_root"`
	TargetHEAD        string            `json:"target_head"`
	TargetIndexDigest string            `json:"target_index_digest"`
	Changes           []WorkspaceChange `json:"changes"`
	CreatedDirs       []string          `json:"created_dirs"`
	Prepared          map[string]string `json:"prepared,omitempty"`
	PreviousReceipt   []byte            `json:"previous_receipt,omitempty"`
	TargetBranch      *string           `json:"target_branch,omitempty"`
}

func (m *CodeWorkspaceManager) integrationLock(ctx context.Context, p ProjectIdentity) (*flock.Flock, string, error) {
	if !validWorkspaceID(p.ID) {
		return nil, "", ErrWorkspaceOwnership
	}
	dir := filepath.Join(m.root, p.ID)
	if e := secureWorkspaceDir(dir); e != nil {
		return nil, "", e
	}
	path := filepath.Join(dir, "integration.lock")
	if e := checkWorkspaceFile(path); e != nil {
		return nil, "", e
	}
	l := flock.New(path, flock.SetPermissions(0600))
	ok, e := l.TryLockContext(ctx, 20*time.Millisecond)
	if e != nil {
		return nil, "", e
	}
	if !ok {
		return nil, "", ErrWorkspaceBusy
	}
	return l, filepath.Join(dir, "apply-journal.json"), nil
}
func workspaceSyncDir(path string) error {
	d, e := os.Open(path)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func workspaceWriteJournal(path string, j workspaceApplyJournal) error {
	if e := checkWorkspaceFile(path); e != nil {
		return e
	}
	b, e := json.Marshal(j)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".journal-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	e = errors.Join(e, f.Close())
	if e != nil {
		return e
	}
	if e = os.Rename(tmp, path); e != nil {
		return e
	}
	return workspaceSyncDir(filepath.Dir(path))
}
func workspaceRestoreReceipt(path string, data []byte) error {
	if len(data) == 0 {
		if e := os.Remove(path); e != nil && !os.IsNotExist(e) {
			return e
		}
		return workspaceSyncDir(filepath.Dir(path))
	}
	var receipt workspaceApplyJournal
	if e := json.Unmarshal(data, &receipt); e != nil {
		return e
	}
	return workspaceWriteJournal(path, receipt)
}

func workspaceClearJournal(path string) error {
	if e := os.Remove(path); e != nil {
		return e
	}
	return workspaceSyncDir(filepath.Dir(path))
}

// workspaceInstallFile uses a fsynced sibling and rename; no index operation occurs.
func workspaceInstallFile(root, path string, state WorkspaceFileState) error {
	if e := workspaceSafeParents(root, path); e != nil {
		return e
	}
	dst := filepath.Join(root, filepath.FromSlash(path))
	if !state.Exists {
		if e := os.Remove(dst); e != nil && !os.IsNotExist(e) {
			return e
		}
		return workspaceSyncDir(filepath.Dir(dst))
	}
	if state.Unsupported != "" || state.Mode != 0100644 && state.Mode != 0100755 {
		return ErrWorkspaceUnsupported
	}
	f, e := os.CreateTemp(filepath.Dir(dst), ".astonish-apply-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	mode := os.FileMode(0644)
	if state.Mode == 0100755 {
		mode = 0755
	}
	if state.Permissions != 0 {
		mode = os.FileMode(state.Permissions & 0777)
	}
	e = f.Chmod(mode)
	if e == nil {
		_, e = f.Write(state.Data)
	}
	if e == nil {
		e = f.Sync()
	}
	e = errors.Join(e, f.Close())
	if e != nil {
		return e
	}
	if e = os.Rename(tmp, dst); e != nil {
		return e
	}
	return workspaceSyncDir(filepath.Dir(dst))
}
func (m *CodeWorkspaceManager) targetLease(ctx context.Context, p ProjectIdentity, target string) (*WorkspaceLease, error) {
	records, e := m.List(ctx, p)
	if e != nil {
		return nil, e
	}
	for _, r := range records {
		if r.Root == target {
			return m.AcquireLease(ctx, p, r.ID)
		}
	}
	// Only the registered original checkout or a registered managed worktree is writable.
	if target != p.OriginalRoot {
		return nil, ErrWorkspaceOwnership
	}
	return nil, nil
}
func workspaceSameWorkingFile(a, b WorkspaceFileState) bool {
	return workspaceSameFile(a, b) && (a.Permissions == 0 || b.Permissions == 0 || a.Permissions == b.Permissions)
}

func workspaceRollback(j workspaceApplyJournal) error {
	// First validate every preimage/postimage; never overwrite an ambiguous external edit.
	for _, c := range j.Changes {
		now, e := workspaceReadFile(j.TargetRoot, c.Path)
		if e != nil {
			return e
		}
		if !workspaceSameWorkingFile(now, c.Target) && !workspaceSameWorkingFile(now, c.Desired) {
			return fmt.Errorf("%w: recovery path %s changed", ErrWorkspaceConflict, c.Path)
		}
	}
	for path, tmp := range j.Prepared {
		if !workspaceSafeRelative(path) || filepath.Dir(tmp) != filepath.Dir(filepath.Join(j.TargetRoot, filepath.FromSlash(path))) || !strings.HasPrefix(filepath.Base(tmp), ".astonish-apply-") {
			return ErrWorkspaceOwnership
		}
		if e := checkWorkspaceFile(tmp); e != nil {
			return e
		}
	}
	for i := len(j.Changes) - 1; i >= 0; i-- {
		c := j.Changes[i]
		now, e := workspaceReadFile(j.TargetRoot, c.Path)
		if e != nil {
			return e
		}
		if workspaceSameWorkingFile(now, c.Target) {
			continue
		}
		if e = workspaceInstallFile(j.TargetRoot, c.Path, c.Target); e != nil {
			return e
		}
	}
	for _, tmp := range j.Prepared {
		if e := os.Remove(tmp); e != nil && !os.IsNotExist(e) {
			return e
		}
		// A crash after rollback must not resurrect an unlinked prepared file.
		if _, e := os.Stat(filepath.Dir(tmp)); e == nil {
			if e = workspaceSyncDir(filepath.Dir(tmp)); e != nil {
				return e
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	for i := len(j.CreatedDirs) - 1; i >= 0; i-- {
		if e := os.Remove(j.CreatedDirs[i]); e != nil && !os.IsNotExist(e) {
			return e
		}
		parent := filepath.Dir(j.CreatedDirs[i])
		if _, e := os.Stat(parent); e == nil {
			if e = workspaceSyncDir(parent); e != nil {
				return e
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	return nil
}

// RecoverApply deterministically restores journaled preimages. If an external writer
// changed a path, leave the journal intact and require manual reconciliation.
func (m *CodeWorkspaceManager) RecoverApply(ctx context.Context, p ProjectIdentity) error {
	l, path, e := m.integrationLock(ctx, p)
	if e != nil {
		return e
	}
	defer l.Unlock()
	return m.recoverApplyLocked(ctx, p, path)
}

// recoverApplyLocked requires the caller to hold the integration lock.
func (m *CodeWorkspaceManager) recoverApplyLocked(ctx context.Context, p ProjectIdentity, path string) error {
	if e := checkWorkspaceFile(path); e != nil {
		return e
	}
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var j workspaceApplyJournal
	if e = json.Unmarshal(b, &j); e != nil {
		return e
	}
	if j.Version != 1 {
		return ErrWorkspaceOwnership
	}
	r, e := m.Get(ctx, p, j.WorkspaceID)
	if e != nil {
		return e
	}
	if e = m.Validate(ctx, *r); e != nil {
		return e
	}
	target, e := canonicalWorkspacePath(j.TargetRoot)
	if e != nil || target != j.TargetRoot {
		return ErrWorkspaceOwnership
	}
	lease, e := m.targetLease(ctx, p, target)
	if e != nil {
		return e
	}
	defer lease.Close()
	tp, e := ResolveCodeProject(ctx, target)
	if e != nil || tp.CommonDir != p.CommonDir {
		return ErrWorkspaceOwnership
	}
	s, e := inspectWorkspace(ctx, target)
	if e != nil {
		return e
	}
	if s.HEAD != j.TargetHEAD || s.IndexDigest != j.TargetIndexDigest || (j.TargetBranch != nil && s.Branch != *j.TargetBranch) {
		return ErrWorkspaceStale
	}
	receiptPath := filepath.Join(m.root, p.ID, "applied-"+j.WorkspaceID+".json")
	if e = checkWorkspaceFile(receiptPath); e != nil {
		return e
	}
	if len(j.PreviousReceipt) > 0 {
		var receipt workspaceApplyJournal
		if e = json.Unmarshal(j.PreviousReceipt, &receipt); e != nil {
			return e
		}
	}
	for _, c := range j.Changes {
		if !workspaceSafeRelative(c.Path) || c.Target.Unsupported != "" || c.Desired.Unsupported != "" ||
			(c.Target.Exists && c.Target.Mode != 0100644 && c.Target.Mode != 0100755) ||
			(c.Desired.Exists && c.Desired.Mode != 0100644 && c.Desired.Mode != 0100755) {
			return ErrWorkspaceOwnership
		}
	}
	for _, d := range j.CreatedDirs {
		rel, e := filepath.Rel(target, d)
		if e != nil || !workspaceSafeRelative(filepath.ToSlash(rel)) {
			return ErrWorkspaceOwnership
		}
		if e = workspaceSafeParents(target, filepath.ToSlash(rel)+"/placeholder"); e != nil {
			return e
		}
	}
	if e = workspaceRollback(j); e != nil {
		return errors.Join(ErrWorkspaceRecoveryRequired, e)
	}
	if e = workspaceRestoreReceipt(filepath.Join(m.root, p.ID, "applied-"+j.WorkspaceID+".json"), j.PreviousReceipt); e != nil {
		return errors.Join(ErrWorkspaceRecoveryRequired, e)
	}
	return workspaceClearJournal(path)
}
