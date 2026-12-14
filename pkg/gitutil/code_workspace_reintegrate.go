package gitutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReintegrationPhase is the typed outcome of one reintegration step. The TUI
// drives the next step from it; values never come from user data.
type ReintegrationPhase string

const (
	ReintegrateReady              ReintegrationPhase = "ready"
	ReintegrateWorkspaceConflicts ReintegrationPhase = "workspace-conflicts"
	ReintegratePopConflicts       ReintegrationPhase = "pop-conflicts"
	ReintegrateDone               ReintegrationPhase = "done"
	ReintegrateNoChanges          ReintegrationPhase = "no-changes"
)

var (
	ErrReintegrateNeedsStash  = errors.New("original checkout has uncommitted changes")
	ErrReintegrateSourceMoved = errors.New("source branch moved; sync again")
	ErrReintegrateWrongBranch = errors.New("original checkout is not on the workspace source branch")
)

// WorkspaceBranchPrefix names branches owned by managed workspaces. Only these
// branches are ever deleted, and only when recorded in WorkspaceBranch.
const WorkspaceBranchPrefix = "astonish/ws-"

type ReintegrationState struct {
	Phase           ReintegrationPhase
	SourceBranch    string
	WorkspaceBranch string
	SourceTip       string
	WorkspaceHEAD   string
	// Conflicts are repository-relative paths: in the workspace for
	// ReintegrateWorkspaceConflicts, in the original checkout for pop conflicts.
	Conflicts   []string
	TargetDirty []string
	CommitSHA   string
	Subject     string
	StashRef    string
}

type ReintegrationFinishOptions struct {
	Message           string
	AllowStash        bool
	ExpectedSourceTip string
}

// reintegrateJournal records a pending stash so it is never lost: it is
// removed only after the stash was popped cleanly or verified-resolved.
type reintegrateJournal struct {
	Version         int      `json:"version"`
	WorkspaceID     string   `json:"workspace_id"`
	SourceBranch    string   `json:"source_branch"`
	StashSHA        string   `json:"stash_sha"`
	SourceTipBefore string   `json:"source_tip_before"`
	Message         string   `json:"message"`
	Conflicts       []string `json:"conflicts,omitempty"`
	CommitSHA       string   `json:"commit_sha,omitempty"`
	Subject         string   `json:"subject,omitempty"`
}

const reintegrateConflictSidecar = "astonish-reintegrate-conflicts"

func (m *CodeWorkspaceManager) reintegrateJournalPath(p ProjectIdentity, id string) string {
	return filepath.Join(m.root, p.ID, "reintegrate-"+id+".json")
}

// HasPendingReintegration reports whether a reintegration stash journal exists.
func (m *CodeWorkspaceManager) HasPendingReintegration(p ProjectIdentity, id string) (bool, error) {
	path := m.reintegrateJournalPath(p, id)
	if e := checkWorkspaceFile(path); e != nil {
		return false, e
	}
	if _, e := os.Lstat(path); e == nil {
		return true, nil
	} else if !os.IsNotExist(e) {
		return false, e
	}
	return false, nil
}

func workspaceWriteJSON(path string, v any) error {
	if e := checkWorkspaceFile(path); e != nil {
		return e
	}
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".journal-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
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

func (m *CodeWorkspaceManager) readReintegrateJournal(p ProjectIdentity, id string) (*reintegrateJournal, error) {
	path := m.reintegrateJournalPath(p, id)
	if e := checkWorkspaceFile(path); e != nil {
		return nil, e
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	var j reintegrateJournal
	if e = json.Unmarshal(b, &j); e != nil {
		return nil, e
	}
	if j.Version != 1 || j.WorkspaceID != id || j.StashSHA == "" {
		return nil, ErrWorkspaceOwnership
	}
	return &j, nil
}

func validWorkspaceBranchName(ctx context.Context, dir, name string) error {
	if name == "" || strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid branch name %q", name)
	}
	if _, e := workspaceGit(ctx, dir, nil, "check-ref-format", "--branch", name); e != nil {
		return fmt.Errorf("invalid branch name %q: %w", name, e)
	}
	return nil
}

// workspaceCurrentBranch returns the short branch name or "" when detached.
func workspaceCurrentBranch(ctx context.Context, dir string) string {
	b, e := workspaceGit(ctx, dir, nil, "symbolic-ref", "-q", "--short", "HEAD")
	if e != nil {
		return ""
	}
	return strings.TrimSpace(b)
}

func workspaceUnmerged(ctx context.Context, dir string) ([]string, error) {
	b, e := workspaceGitBytes(ctx, dir, "diff", "--name-only", "-z", "--diff-filter=U")
	if e != nil {
		return nil, e
	}
	return splitNul(b), nil
}

func splitNul(b []byte) []string {
	out := []string{}
	for _, s := range strings.Split(string(b), "\x00") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// workspaceDirtyPaths lists tracked, staged and untracked (not ignored) paths.
func workspaceDirtyPaths(ctx context.Context, dir string) ([]string, error) {
	b, e := workspaceGitBytes(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if e != nil {
		return nil, e
	}
	parts := strings.Split(string(b), "\x00")
	out := []string{}
	for i := 0; i < len(parts); i++ {
		entry := parts[i]
		if len(entry) < 4 {
			continue
		}
		out = append(out, entry[3:])
		if entry[0] == 'R' || entry[0] == 'C' {
			i++ // skip the rename source
		}
	}
	return out, nil
}

// workspaceConflictMarkers returns the paths that still contain conflict markers.
func workspaceConflictMarkers(root string, paths []string) []string {
	remaining := []string{}
	for _, p := range paths {
		if !workspaceSafeRelative(p) {
			remaining = append(remaining, p)
			continue
		}
		b, e := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if e != nil {
			continue // deleted resolution
		}
		for _, line := range bytes.Split(b, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("<<<<<<< ")) || bytes.HasPrefix(line, []byte(">>>>>>> ")) {
				remaining = append(remaining, p)
				break
			}
		}
	}
	return remaining
}

func workspaceTreeOf(ctx context.Context, dir, rev string) (string, error) {
	return workspaceGit(ctx, dir, nil, "rev-parse", rev+"^{tree}")
}

func noHooks(args ...string) []string {
	return append([]string{"-c", "core.hooksPath=/dev/null"}, args...)
}

// reintegrationRecord loads and prepares the record: legacy detached
// workspaces get a managed branch and SourceBranch falls back to the original
// checkout's current branch.
func (m *CodeWorkspaceManager) reintegrationRecord(ctx context.Context, p ProjectIdentity, id string) (*WorkspaceRecord, error) {
	r, e := m.Get(ctx, p, id)
	if e != nil {
		return nil, e
	}
	if e = m.Validate(ctx, *r); e != nil {
		return nil, e
	}
	changed := false
	if r.WorkspaceBranch == "" {
		if cur := workspaceCurrentBranch(ctx, r.Root); cur != "" {
			r.WorkspaceBranch = cur
		} else {
			if len(r.ID) < 8 {
				return nil, ErrWorkspaceOwnership
			}
			name := WorkspaceBranchPrefix + r.ID[:8]
			if e = validWorkspaceBranchName(ctx, r.Root, name); e != nil {
				return nil, e
			}
			if _, e = workspaceGit(ctx, r.Root, nil, noHooks("switch", "-c", name)...); e != nil {
				return nil, e
			}
			r.WorkspaceBranch = name
		}
		changed = true
	}
	if r.SourceBranch == "" {
		cur := workspaceCurrentBranch(ctx, p.OriginalRoot)
		if cur == "" {
			return nil, fmt.Errorf("%w: original checkout is detached", ErrReintegrateWrongBranch)
		}
		r.SourceBranch = cur
		changed = true
	}
	if e = validWorkspaceBranchName(ctx, r.Root, r.SourceBranch); e != nil {
		return nil, e
	}
	if e = validWorkspaceBranchName(ctx, r.Root, r.WorkspaceBranch); e != nil {
		return nil, e
	}
	if changed {
		if e = m.store(ctx, *r, false); e != nil {
			return nil, e
		}
	}
	return r, nil
}

func checkOriginalOnSource(ctx context.Context, p ProjectIdentity, r *WorkspaceRecord) error {
	if e := workspaceOperationCheck(ctx, p.OriginalRoot); e != nil {
		return e
	}
	if cur := workspaceCurrentBranch(ctx, p.OriginalRoot); cur != r.SourceBranch {
		if cur == "" {
			cur = "detached HEAD"
		}
		return fmt.Errorf("%w: expected %s, found %s", ErrReintegrateWrongBranch, r.SourceBranch, cur)
	}
	return nil
}

func stateFromJournal(r *WorkspaceRecord, j *reintegrateJournal) ReintegrationState {
	return ReintegrationState{Phase: ReintegratePopConflicts, SourceBranch: j.SourceBranch, WorkspaceBranch: r.WorkspaceBranch, Conflicts: j.Conflicts, StashRef: j.StashSHA, CommitSHA: j.CommitSHA, Subject: j.Subject}
}

// PrepareReintegration commits workspace work and merges the source branch
// into the workspace. Conflicts stay inside the workspace for resolution.
func (m *CodeWorkspaceManager) PrepareReintegration(ctx context.Context, p ProjectIdentity, id string) (ReintegrationState, error) {
	var st ReintegrationState
	l, apath, e := m.integrationLock(ctx, p)
	if e != nil {
		return st, e
	}
	defer l.Unlock()
	if e = checkWorkspaceFile(apath); e != nil {
		return st, e
	}
	if _, e = os.Lstat(apath); e == nil {
		if e = m.recoverApplyLocked(ctx, p, apath); e != nil {
			return st, e
		}
	}
	r, e := m.reintegrationRecord(ctx, p, id)
	if e != nil {
		return st, e
	}
	st.SourceBranch, st.WorkspaceBranch = r.SourceBranch, r.WorkspaceBranch
	if pending, err := m.HasPendingReintegration(p, id); err != nil {
		return st, err
	} else if pending {
		j, err := m.readReintegrateJournal(p, id)
		if err != nil {
			return st, err
		}
		return stateFromJournal(r, j), nil
	}
	if e = checkOriginalOnSource(ctx, p, r); e != nil {
		return st, e
	}
	sidecar := filepath.Join(r.GitDir, reintegrateConflictSidecar)
	if _, err := os.Lstat(filepath.Join(r.GitDir, "MERGE_HEAD")); err == nil {
		// Resolution in progress: verify, then conclude the merge.
		var paths []string
		if b, err := os.ReadFile(sidecar); err == nil {
			paths = strings.Split(strings.TrimSpace(string(b)), "\n")
		}
		if unmerged, err := workspaceUnmerged(ctx, r.Root); err == nil {
			paths = append(paths, unmerged...)
		}
		paths = uniqueStrings(paths)
		if left := workspaceConflictMarkers(r.Root, paths); len(left) > 0 {
			st.Phase, st.Conflicts = ReintegrateWorkspaceConflicts, left
			return st, nil
		}
		if _, e = workspaceGit(ctx, r.Root, nil, "add", "-A"); e != nil {
			return st, e
		}
		if left, err := workspaceUnmerged(ctx, r.Root); err != nil {
			return st, err
		} else if len(left) > 0 {
			st.Phase, st.Conflicts = ReintegrateWorkspaceConflicts, left
			return st, nil
		}
		if _, e = workspaceGit(ctx, r.Root, nil, noHooks("commit", "--no-edit")...); e != nil {
			return st, e
		}
		_ = os.Remove(sidecar)
	} else {
		if e = workspaceOperationCheck(ctx, r.Root); e != nil {
			return st, e
		}
		if dirty, err := workspaceDirtyPaths(ctx, r.Root); err != nil {
			return st, err
		} else if len(dirty) > 0 {
			if _, e = workspaceGit(ctx, r.Root, nil, "add", "-A"); e != nil {
				return st, e
			}
			if _, e = workspaceGit(ctx, r.Root, nil, noHooks("commit", "-m", "astonish: workspace work in progress")...); e != nil {
				return st, e
			}
		}
		if _, mergeErr := workspaceGit(ctx, r.Root, nil, noHooks("merge", "--no-ff", "--no-edit", "refs/heads/"+r.SourceBranch)...); mergeErr != nil {
			unmerged, err := workspaceUnmerged(ctx, r.Root)
			if err == nil && len(unmerged) > 0 {
				if err = os.WriteFile(sidecar, []byte(strings.Join(unmerged, "\n")+"\n"), 0600); err != nil {
					return st, err
				}
				st.Phase, st.Conflicts = ReintegrateWorkspaceConflicts, unmerged
				return st, nil
			}
			_, _ = workspaceGit(ctx, r.Root, nil, "merge", "--abort")
			return st, mergeErr
		}
	}
	if st.SourceTip, e = workspaceGit(ctx, r.Root, nil, "rev-parse", "refs/heads/"+r.SourceBranch); e != nil {
		return st, e
	}
	if st.WorkspaceHEAD, e = workspaceGit(ctx, r.Root, nil, "rev-parse", "HEAD"); e != nil {
		return st, e
	}
	wt, e := workspaceTreeOf(ctx, r.Root, "HEAD")
	if e != nil {
		return st, e
	}
	stt, e := workspaceTreeOf(ctx, r.Root, st.SourceTip)
	if e != nil {
		return st, e
	}
	if wt == stt {
		// Keep the workspace aligned with the source; it is clean here.
		if _, e = workspaceGit(ctx, r.Root, nil, "reset", "--hard", "-q", st.SourceTip); e != nil {
			return st, e
		}
		st.WorkspaceHEAD = st.SourceTip
		st.Phase = ReintegrateNoChanges
		return st, nil
	}
	if st.TargetDirty, e = workspaceDirtyPaths(ctx, p.OriginalRoot); e != nil {
		return st, e
	}
	st.Phase = ReintegrateReady
	return st, nil
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// FinishReintegration squash-merges the prepared workspace branch into the
// source branch in the original checkout, stashing uncommitted work only when
// explicitly allowed.
func (m *CodeWorkspaceManager) FinishReintegration(ctx context.Context, p ProjectIdentity, id string, o ReintegrationFinishOptions) (ReintegrationState, error) {
	var st ReintegrationState
	l, _, e := m.integrationLock(ctx, p)
	if e != nil {
		return st, e
	}
	defer l.Unlock()
	r, e := m.reintegrationRecord(ctx, p, id)
	if e != nil {
		return st, e
	}
	st.SourceBranch, st.WorkspaceBranch = r.SourceBranch, r.WorkspaceBranch
	if pending, err := m.HasPendingReintegration(p, id); err != nil {
		return st, err
	} else if pending {
		j, err := m.readReintegrateJournal(p, id)
		if err != nil {
			return st, err
		}
		return stateFromJournal(r, j), nil
	}
	if e = checkOriginalOnSource(ctx, p, r); e != nil {
		return st, e
	}
	if e = workspaceOperationCheck(ctx, r.Root); e != nil {
		return st, e
	}
	tip, e := workspaceGit(ctx, p.OriginalRoot, nil, "rev-parse", "refs/heads/"+r.SourceBranch)
	if e != nil {
		return st, e
	}
	st.SourceTip = tip
	if o.ExpectedSourceTip == "" || tip != o.ExpectedSourceTip {
		return st, ErrReintegrateSourceMoved
	}
	if _, err := workspaceGit(ctx, r.Root, nil, "merge-base", "--is-ancestor", tip, "HEAD"); err != nil {
		return st, ErrReintegrateSourceMoved
	}
	if dirty, err := workspaceDirtyPaths(ctx, r.Root); err != nil {
		return st, err
	} else if len(dirty) > 0 {
		return st, ErrReintegrateSourceMoved
	}
	if st.TargetDirty, e = workspaceDirtyPaths(ctx, p.OriginalRoot); e != nil {
		return st, e
	}
	if len(st.TargetDirty) > 0 && !o.AllowStash {
		return st, ErrReintegrateNeedsStash
	}
	msg := strings.TrimSpace(o.Message)
	if msg == "" {
		msg = "astonish: reintegrate workspace " + id[:min(8, len(id))]
	}
	jpath := m.reintegrateJournalPath(p, id)
	var j *reintegrateJournal
	if len(st.TargetDirty) > 0 {
		if _, e = workspaceGit(ctx, p.OriginalRoot, nil, "stash", "push", "--include-untracked", "-m", "astonish reintegrate "+id[:min(8, len(id))]); e != nil {
			return st, e
		}
		sha, err := workspaceGit(ctx, p.OriginalRoot, nil, "rev-parse", "refs/stash")
		if err != nil {
			return st, err
		}
		j = &reintegrateJournal{Version: 1, WorkspaceID: id, SourceBranch: r.SourceBranch, StashSHA: sha, SourceTipBefore: tip, Message: msg}
		if err = workspaceWriteJSON(jpath, j); err != nil {
			// Never lose the user's work: restore it right away.
			if _, pe := workspaceGit(ctx, p.OriginalRoot, nil, "stash", "pop"); pe != nil {
				return st, fmt.Errorf("%w; your changes are kept in stash %s", err, sha)
			}
			return st, err
		}
		st.StashRef = sha
	}
	restore := func(cause error) (ReintegrationState, error) {
		if j == nil {
			return st, cause
		}
		if _, pe := workspaceGit(ctx, p.OriginalRoot, nil, "stash", "pop"); pe != nil {
			return st, fmt.Errorf("%w; your changes are kept in stash %s", cause, j.StashSHA)
		}
		if re := workspaceClearJournal(jpath); re != nil {
			return st, errors.Join(cause, re)
		}
		st.StashRef = ""
		return st, cause
	}
	if _, e = workspaceGit(ctx, p.OriginalRoot, nil, "merge", "--squash", "refs/heads/"+r.WorkspaceBranch); e != nil {
		_, _ = workspaceGit(ctx, p.OriginalRoot, nil, "reset", "--merge")
		return restore(e)
	}
	committed := false
	if _, err := workspaceGit(ctx, p.OriginalRoot, nil, "diff", "--cached", "--quiet"); err != nil {
		if _, e = workspaceGit(ctx, p.OriginalRoot, nil, "commit", "-m", msg); e != nil {
			_, _ = workspaceGit(ctx, p.OriginalRoot, nil, "reset", "--merge")
			return restore(e)
		}
		committed = true
		st.CommitSHA, _ = workspaceGit(ctx, p.OriginalRoot, nil, "rev-parse", "HEAD")
		st.Subject, _ = workspaceGit(ctx, p.OriginalRoot, nil, "log", "-1", "--format=%s")
	}
	newTip, e := workspaceGit(ctx, p.OriginalRoot, nil, "rev-parse", "refs/heads/"+r.SourceBranch)
	if e != nil {
		return st, e
	}
	st.SourceTip = newTip
	if j != nil {
		if _, popErr := workspaceGit(ctx, p.OriginalRoot, nil, "stash", "pop"); popErr != nil {
			unmerged, err := workspaceUnmerged(ctx, p.OriginalRoot)
			if err != nil || len(unmerged) == 0 {
				return st, fmt.Errorf("restore uncommitted changes: %w; your changes are kept in stash %s", popErr, j.StashSHA)
			}
			j.Conflicts, j.CommitSHA, j.Subject = unmerged, st.CommitSHA, st.Subject
			if err = workspaceWriteJSON(jpath, j); err != nil {
				return st, err
			}
			if err = m.syncWorkspaceToSource(ctx, r, newTip); err != nil {
				return st, err
			}
			st.Phase, st.Conflicts = ReintegratePopConflicts, unmerged
			return st, nil
		}
		if e = workspaceClearJournal(jpath); e != nil {
			return st, e
		}
		st.StashRef = ""
	}
	if e = m.syncWorkspaceToSource(ctx, r, newTip); e != nil {
		return st, e
	}
	st.WorkspaceHEAD = newTip
	if committed {
		st.Phase = ReintegrateDone
	} else {
		st.Phase = ReintegrateNoChanges
	}
	return st, nil
}

// syncWorkspaceToSource resets the clean managed workspace branch to the new
// source tip. It never touches the original checkout.
func (m *CodeWorkspaceManager) syncWorkspaceToSource(ctx context.Context, r *WorkspaceRecord, tip string) error {
	if dirty, err := workspaceDirtyPaths(ctx, r.Root); err != nil {
		return err
	} else if len(dirty) > 0 {
		return fmt.Errorf("%w: workspace changed during reintegration", ErrWorkspaceStale)
	}
	_, err := workspaceGit(ctx, r.Root, nil, "reset", "--hard", "-q", tip)
	return err
}

// CompleteStashPop finishes a conflicting stash pop after the conflicts were
// resolved in the original checkout. The stash is dropped only after
// verification.
func (m *CodeWorkspaceManager) CompleteStashPop(ctx context.Context, p ProjectIdentity, id string) (ReintegrationState, error) {
	var st ReintegrationState
	l, _, e := m.integrationLock(ctx, p)
	if e != nil {
		return st, e
	}
	defer l.Unlock()
	r, e := m.reintegrationRecord(ctx, p, id)
	if e != nil {
		return st, e
	}
	j, e := m.readReintegrateJournal(p, id)
	if e != nil {
		return st, e
	}
	st = stateFromJournal(r, j)
	if left := workspaceConflictMarkers(p.OriginalRoot, j.Conflicts); len(left) > 0 {
		st.Conflicts = left
		return st, nil
	}
	// Unstage only; the working tree keeps the user's resolved uncommitted work.
	if _, e = workspaceGit(ctx, p.OriginalRoot, nil, "reset", "-q"); e != nil {
		return st, e
	}
	if left, err := workspaceUnmerged(ctx, p.OriginalRoot); err != nil {
		return st, err
	} else if len(left) > 0 {
		st.Conflicts = left
		return st, nil
	}
	list, e := workspaceGit(ctx, p.OriginalRoot, nil, "stash", "list", "--format=%H %gd")
	if e != nil {
		return st, e
	}
	for _, line := range strings.Split(list, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == j.StashSHA {
			if _, e = workspaceGit(ctx, p.OriginalRoot, nil, "stash", "drop", f[1]); e != nil {
				return st, e
			}
			break
		}
	}
	if e = workspaceClearJournal(m.reintegrateJournalPath(p, id)); e != nil {
		return st, e
	}
	tip, e := workspaceGit(ctx, p.OriginalRoot, nil, "rev-parse", "refs/heads/"+j.SourceBranch)
	if e != nil {
		return st, e
	}
	if head, _ := workspaceGit(ctx, r.Root, nil, "rev-parse", "HEAD"); head != tip {
		if e = m.syncWorkspaceToSource(ctx, r, tip); e != nil {
			return st, e
		}
	}
	st.SourceTip, st.WorkspaceHEAD, st.StashRef, st.Conflicts = tip, tip, "", nil
	st.Phase = ReintegrateDone
	if st.CommitSHA == "" {
		st.Phase = ReintegrateNoChanges
	}
	return st, nil
}
