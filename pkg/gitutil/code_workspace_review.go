package gitutil

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SAP/astonish/pkg/secretenv"
)

// WorkspaceChangeKind describes whole-file changes; apply never performs a line merge.
type WorkspaceChangeKind string

const (
	WorkspaceChangeAdd    WorkspaceChangeKind = "add"
	WorkspaceChangeModify WorkspaceChangeKind = "modify"
	WorkspaceChangeDelete WorkspaceChangeKind = "delete"
)

type WorkspaceFileState struct {
	Exists      bool   `json:"exists"`
	Mode        uint32 `json:"mode"`
	Permissions uint32 `json:"permissions,omitempty"`
	Data        []byte `json:"data,omitempty"`
	Unsupported string `json:"unsupported,omitempty"`
}
type WorkspaceChange struct {
	Path        string              `json:"path"`
	Kind        WorkspaceChangeKind `json:"kind"`
	Base        WorkspaceFileState  `json:"base"`
	Desired     WorkspaceFileState  `json:"desired"`
	Target      WorkspaceFileState  `json:"target"`
	Conflict    bool                `json:"conflict"`
	Unsupported string              `json:"unsupported,omitempty"`
}
type workspaceInspection struct {
	HEAD        string
	Branch      string
	IndexDigest string
	Files       map[string]WorkspaceFileState
	Tracked     map[string]bool
}

// workspaceGitBytes must not trim output: a blob can end in arbitrary newlines.
func workspaceGitBytes(ctx context.Context, root string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	for _, v := range secretenv.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, e := cmd.Output()
	if e != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), e, stderr.String())
	}
	return b, nil
}
func workspaceSafeRelative(path string) bool {
	if path == "" || strings.ContainsRune(path, 0) || strings.Contains(path, "\\") || filepath.IsAbs(path) || filepath.ToSlash(filepath.Clean(path)) != path {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." || part == "." || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

// Do not follow a destination symlink, even when its resolved path is in the checkout.
func workspaceSafeParents(root, path string) error {
	if !workspaceSafeRelative(path) {
		return ErrWorkspaceOwnership
	}
	for q := filepath.Dir(filepath.Join(root, filepath.FromSlash(path))); q != root; q = filepath.Dir(q) {
		st, e := os.Lstat(q)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: unsafe parent %s", ErrWorkspaceUnsupported, q)
		}
	}
	return nil
}
func workspaceReadFile(root, path string) (WorkspaceFileState, error) {
	var f WorkspaceFileState
	if e := workspaceSafeParents(root, path); e != nil {
		return f, e
	}
	st, e := os.Lstat(filepath.Join(root, filepath.FromSlash(path)))
	if os.IsNotExist(e) {
		return f, nil
	}
	if e != nil {
		return f, e
	}
	f.Exists = true
	f.Permissions = uint32(st.Mode().Perm())
	if !st.Mode().IsRegular() {
		f.Unsupported = "symlink, directory or special file"
		return f, nil
	}
	f.Mode = 0100644
	if st.Mode()&0111 != 0 {
		f.Mode = 0100755
	}
	f.Data, e = os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	return f, e
}
func workspaceSameFile(a, b WorkspaceFileState) bool {
	return a.Exists == b.Exists && a.Mode == b.Mode && a.Unsupported == b.Unsupported && bytes.Equal(a.Data, b.Data)
}
func workspaceOperationCheck(ctx context.Context, root string) error {
	p, e := ResolveCodeProject(ctx, root)
	if e != nil {
		return e
	}
	if e = validateWorkspaceSource(ctx, p); e != nil {
		return e
	}
	gd, e := workspaceGit(ctx, root, nil, "rev-parse", "--absolute-git-dir")
	if e != nil {
		return e
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "REBASE_HEAD", "rebase-apply", "rebase-merge", "sequencer", "index.lock"} {
		if _, e = os.Lstat(filepath.Join(gd, name)); e == nil {
			return fmt.Errorf("%w: Git operation in progress (%s)", ErrWorkspaceBusy, name)
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	return nil
}
func inspectWorkspace(ctx context.Context, root string) (workspaceInspection, error) {
	s := workspaceInspection{Files: map[string]WorkspaceFileState{}, Tracked: map[string]bool{}}
	if e := workspaceOperationCheck(ctx, root); e != nil {
		return s, e
	}
	var e error
	s.HEAD, e = workspaceGit(ctx, root, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if e != nil {
		return s, e
	}
	b, e := workspaceGitBytes(ctx, root, "symbolic-ref", "-q", "HEAD")
	if e == nil {
		s.Branch = strings.TrimSpace(string(b))
	} else {
		detached, de := workspaceGit(ctx, root, nil, "rev-parse", "--abbrev-ref", "HEAD")
		if de != nil || detached != "HEAD" {
			return s, e
		}
	}
	_, b, e = sourceWorkspaceIndex(ctx, root)
	if e != nil {
		return s, e
	}
	s.IndexDigest = workspaceDigest(b)
	tracked, e := workspaceGitBytes(ctx, root, "ls-files", "-z")
	if e != nil {
		return s, e
	}
	others, e := workspaceGitBytes(ctx, root, "ls-files", "--others", "--exclude-standard", "-z")
	if e != nil {
		return s, e
	}
	for _, path := range strings.Split(string(tracked), "\x00") {
		if path != "" {
			s.Tracked[path] = true
		}
	}
	for _, path := range strings.Split(string(append(tracked, others...)), "\x00") {
		if path == "" {
			continue
		}
		f, e := workspaceReadFile(root, path)
		if e != nil {
			return s, e
		}
		s.Files[path] = f
	}
	return s, nil
}
