package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/gofrs/flock"
)

func newLocalCodeWorkspaceManager() (*gitutil.CodeWorkspaceManager, error) {
	dir, e := config.GetConfigDir()
	if e != nil {
		return nil, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	dir, e = filepath.EvalSymlinks(dir)
	if e != nil {
		return nil, e
	}
	return gitutil.NewCodeWorkspaceManager(filepath.Join(dir, "code-workspaces"))
}

func codeWorkspaceHandoffArgs(cfg *CodeConfig, r backend.WorkspaceLaunchRequest) ([]string, error) {
	if cfg == nil {
		cfg = &CodeConfig{}
	}
	if !filepath.IsAbs(r.WorkingDir) {
		return nil, fmt.Errorf("workspace destination must be absolute")
	}
	if st, e := os.Stat(r.WorkingDir); e != nil || !st.IsDir() {
		return nil, fmt.Errorf("workspace destination unavailable: %s", r.WorkingDir)
	}
	args := []string{"code", "--dir", r.WorkingDir, "--workspace", "current"}
	if r.SessionID != "" {
		args = append(args, "--resume", r.SessionID)
	}
	if cfg.ThemeID != "" {
		args = append(args, "--theme", string(cfg.ThemeID))
	}
	if cfg.Model != "" {
		model := cfg.Model
		if cfg.Provider != "" {
			model = cfg.Provider + ":" + model
		}
		args = append(args, "--model", model)
	}
	if cfg.DebugMode {
		args = append(args, "--debug")
	}
	if cfg.AutoApprove {
		args = append(args, "--yolo")
	}
	return args, nil
}

type codeWorkspaceContext struct {
	manager *gitutil.CodeWorkspaceManager
	project gitutil.ProjectIdentity
	record  *gitutil.WorkspaceRecord
	lease   *gitutil.WorkspaceLease
	owner   string
}
type codeWorkspaceOwner struct {
	UserID    string `json:"user_id"`
	Directory string `json:"directory"`
}

// Owners are project-scoped directory identities, never a global transcript scan.
func (w *codeWorkspaceContext) owners(ctx context.Context, add ...codeWorkspaceOwner) ([]codeWorkspaceOwner, error) {
	dir := filepath.Join(w.manager.Root(), w.project.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "owners.json")
	for _, p := range []string{dir, path, path + ".lock"} {
		if st, e := os.Lstat(p); e == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unsafe workspace owner registry: %s", p)
		}
	}
	lock := flock.New(path+".lock", flock.SetPermissions(0600))
	ok, err := lock.TryLockContext(ctx, 10*1000000)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("workspace owner registry busy")
	}
	defer lock.Unlock()
	var out []codeWorkspaceOwner
	data, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(data, &out); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	changed := false
	for _, a := range add {
		found := false
		for _, o := range out {
			if o == a {
				found = true
				break
			}
		}
		if !found {
			out = append(out, a)
			changed = true
		}
	}
	if changed {
		data, err = json.Marshal(out)
		if err != nil {
			return nil, err
		}
		f, e := os.CreateTemp(dir, "owners-*.tmp")
		if e != nil {
			return nil, e
		}
		defer os.Remove(f.Name())
		if e = f.Chmod(0600); e == nil {
			_, e = f.Write(data)
		}
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e == nil {
			e = ce
		}
		if e == nil {
			e = os.Rename(f.Name(), path)
		}
		if e != nil {
			return nil, e
		}
	}
	return out, nil
}

func ValidateCodeWorkspaceOptions(mode backend.WorkspaceMode, base string, copy backend.WorkspaceCopyMode) error {
	if mode == "" {
		mode = backend.WorkspaceCurrent
	}
	switch mode {
	case backend.WorkspaceCurrent, backend.WorkspaceIndependent, backend.WorkspaceAsk:
	default:
		return fmt.Errorf("invalid --workspace %q: use current, independent or ask", mode)
	}
	if copy != "" && copy != backend.WorkspaceCommitted && copy != backend.WorkspaceCurrentWork {
		return fmt.Errorf("invalid --workspace-copy %q: use committed or current-work", copy)
	}
	if mode == backend.WorkspaceCurrent && (base != "" || copy != "") {
		return fmt.Errorf("--workspace-base and --workspace-copy require --workspace independent or ask")
	}
	return nil
}

func codeWorkspaceFileStore() (*persistentsession.FileStore, error) {
	app, err := config.LoadAppConfig()
	if err != nil {
		return nil, err
	}
	storage, err := codeSessionsDir(app)
	if err != nil {
		return nil, err
	}
	return persistentsession.NewFileStore(storage)
}

// resolveCodeWorkspace executes before factory/tool initialization in both launch paths.
func resolveCodeWorkspace(ctx context.Context, cfg *CodeConfig) (*codeWorkspaceContext, error) {
	if err := ValidateCodeWorkspaceOptions(cfg.Workspace, cfg.WorkspaceBase, cfg.WorkspaceCopy); err != nil {
		return nil, err
	}
	dir := cfg.WorkingDir
	if dir == "" {
		var e error
		dir, e = os.Getwd()
		if e != nil {
			return nil, e
		}
	}
	dir, e := filepath.Abs(dir)
	if e != nil {
		return nil, e
	}
	if st, e := os.Stat(dir); e != nil || !st.IsDir() {
		return nil, fmt.Errorf("working directory does not exist: %s", dir)
	}
	cfg.WorkingDir = dir
	m, e := newLocalCodeWorkspaceManager()
	if e != nil {
		return nil, e
	}
	p, e := m.ResolveProject(ctx, dir)
	if e != nil {
		if cfg.Workspace == backend.WorkspaceIndependent {
			return nil, e
		}
		return nil, nil
	}
	w := &codeWorkspaceContext{manager: m, project: p, owner: codeUserIDForDir(dir)}
	// Record the exact invocation path without changing legacy hashes; canonical
	// aliases are additional owners, not replacements for existing transcript paths.
	aliases := []codeWorkspaceOwner{{w.owner, dir}, {codeUserIDForDir(p.OriginalRoot), p.OriginalRoot}}
	if canonical, err := filepath.EvalSymlinks(dir); err == nil {
		aliases = append(aliases, codeWorkspaceOwner{codeUserIDForDir(canonical), canonical})
	}
	if _, e = w.owners(ctx, aliases...); e != nil {
		return nil, e
	}
	if cfg.SessionID != "" {
		store, err := codeWorkspaceFileStore()
		if err != nil {
			return nil, err
		}
		r, b, err := findCodeWorkspaceSession(ctx, w, store, cfg.SessionID)
		if err == nil {
			if b.AppName != codeAppName {
				return nil, fmt.Errorf("workspace session ownership mismatch")
			}
			if err = m.Validate(ctx, *r); err != nil {
				return nil, err
			}
			meta, e := store.GetSessionMeta(cfg.SessionID)
			if e != nil {
				return nil, e
			}
			if meta == nil || meta.AppName != b.AppName || meta.UserID != b.UserID {
				return nil, fmt.Errorf("workspace transcript ownership mismatch")
			}
			dir = r.InvocationDir
			w.record = r
			w.owner = b.UserID
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		} else {
			// Explicit legacy resumes are restricted to registered project owners and
			// verified metadata. This preserves old directory-scoped sessions.
			meta, e := store.GetSessionMeta(cfg.SessionID)
			if e != nil {
				return nil, e
			}
			if meta == nil || meta.AppName != codeAppName {
				return nil, fmt.Errorf("saved Code session not found")
			}
			owners, e := w.owners(ctx)
			if e != nil {
				return nil, e
			}
			found := false
			for _, o := range owners {
				if o.UserID == meta.UserID {
					w.owner = o.UserID
					dir = o.Directory
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("saved Code session belongs to another project")
			}
		}
	} else if cfg.Workspace == backend.WorkspaceIndependent {
		copy := cfg.WorkspaceCopy
		if copy == "" {
			copy = backend.WorkspaceCommitted
		}
		r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir, CopyMode: gitutil.WorkspaceCopyMode(copy), Ref: cfg.WorkspaceBase})
		if err != nil {
			return nil, err
		}
		w.record = r
		dir = r.InvocationDir
		w.project = r.Project
		w.owner = codeUserIDForDir(dir)
	}
	if w.record == nil {
		r, err := m.LookupDirectory(ctx, dir)
		if err == nil {
			w.record = r
			w.project = r.Project
			// One workspace belongs to one conversation: opening a managed
			// checkout without --resume returns to its owner, never a second one.
			if cfg.SessionID == "" && len(r.Sessions) > 0 {
				store, err := codeWorkspaceFileStore()
				if err != nil {
					return nil, err
				}
				root, err := resolveWorkspaceConversation(ctx, w, store, *r)
				if err != nil {
					return nil, err
				}
				cfg.SessionID = root.ID
				w.owner = root.UserID
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if w.record != nil {
		if e = m.Validate(ctx, *w.record); e != nil {
			return nil, e
		}
		l, err := m.AcquireLease(ctx, w.project, w.record.ID)
		if err != nil {
			return nil, fmt.Errorf("Code workspace %s is busy or unavailable: %w", dir, err)
		}
		w.lease = l
	}
	cfg.WorkingDir = dir
	return w, nil
}
func (w *codeWorkspaceContext) close() {
	if w != nil && w.lease != nil {
		_ = w.lease.Close()
		w.lease = nil
	}
}
func (b *localAgentBackend) bindCodeWorkspaceSession(ctx context.Context, id string) error {
	w := b.workspace
	if w == nil || id == "" {
		return nil
	}
	if w.record != nil {
		binding := gitutil.SessionBinding{SessionID: id, UserID: b.effectiveUserID(), AppName: codeAppName}
		if err := b.checkWorkspaceOwner(ctx, binding); err != nil {
			return err
		}
		return w.manager.BindSession(ctx, w.project, w.record.ID, binding)
	}
	_, err := w.owners(ctx, codeWorkspaceOwner{b.effectiveUserID(), b.workingDir})
	return err
}

// checkWorkspaceOwner refuses binding a second conversation to a workspace
// that already belongs to another root conversation. Compaction descendants
// of the owner resolve to the same root and remain allowed.
func (b *localAgentBackend) checkWorkspaceOwner(ctx context.Context, binding gitutil.SessionBinding) error {
	w := b.workspace
	if w == nil || w.record == nil || b.fileStore == nil {
		return nil
	}
	r, err := w.manager.Get(ctx, w.project, w.record.ID)
	if err != nil {
		return err
	}
	if len(r.Sessions) == 0 {
		return nil
	}
	root, err := workspaceConversationRoot(b.fileStore, binding)
	if err != nil {
		return err
	}
	// Bindings whose transcripts are already gone (interrupted rollback or
	// deletion retries) cannot own the checkout; only live roots count.
	for _, existing := range r.Sessions {
		owner, err := workspaceConversationRoot(b.fileStore, existing)
		if err != nil {
			continue
		}
		if owner.ID != root.ID {
			return fmt.Errorf("workspace already belongs to another conversation (%s)", owner.ID)
		}
	}
	return nil
}

func (b *localAgentBackend) PrepareWorkspaceLaunch(ctx context.Context, req backend.WorkspaceLaunchRequest) (backend.WorkspaceLaunchRequest, error) {
	b.workspacePrompt = false
	if req.Mode == backend.WorkspaceAsk {
		return req, fmt.Errorf("choose Current workspace or Independent workspace first")
	}
	if err := ValidateCodeWorkspaceOptions(req.Mode, req.BaseRef, req.CopyMode); err != nil {
		return req, err
	}
	w := b.workspace
	// Current-mode handoffs that carry no workspace binding. "Work in current
	// branch" (no session) and resuming a session that lives in the original
	// checkout both land directly in the provided WorkingDir (the project root),
	// not the current process's possibly-workspace dir. A session that actually
	// belongs to a workspace falls through to the workspace resume path.
	if req.Mode == backend.WorkspaceCurrent && req.WorkspaceID == "" {
		boundToWorkspace := false
		if req.SessionID != "" && w != nil {
			if _, _, e := findCodeWorkspaceSession(ctx, w, b.fileStore, req.SessionID); e == nil {
				boundToWorkspace = true
			} else if !errors.Is(e, os.ErrNotExist) {
				return req, e
			}
		}
		if !boundToWorkspace {
			if req.WorkingDir == "" {
				req.WorkingDir = b.workingDir
			}
			return req, nil
		}
	}
	if w == nil {
		return req, fmt.Errorf("Independent workspace requires a non-bare Git project")
	}
	req.ProjectRoot = w.project.OriginalRoot
	if req.WorkspaceID != "" && req.SessionID == "" {
		r, err := w.manager.Get(ctx, w.project, req.WorkspaceID)
		if err != nil {
			return req, err
		}
		root, err := resolveWorkspaceConversation(ctx, w, b.fileStore, *r)
		if err != nil {
			return req, err
		}
		req.SessionID, req.Label = root.ID, root.Title
		if err = b.validateWorkspaceHandoff(ctx, *r); err != nil {
			return req, err
		}
		req.WorkingDir = r.InvocationDir
		req.Mode, req.CopyMode, req.BaseRef = backend.WorkspaceCurrent, "", ""
		return req, nil
	}
	if req.SessionID != "" && req.Mode == backend.WorkspaceIndependent {
		if b.fileStore == nil {
			return req, fmt.Errorf("active saved Code session required")
		}
		meta, e := b.fileStore.GetSessionMeta(req.SessionID)
		if e != nil || meta == nil || meta.AppName != codeAppName || meta.UserID != b.effectiveUserID() {
			return req, fmt.Errorf("active saved Code session required")
		}
		if _, _, err := findCodeWorkspaceSession(ctx, w, b.fileStore, req.SessionID); err == nil {
			return req, fmt.Errorf("conversation is already bound to a workspace; resume it instead")
		} else if !errors.Is(err, os.ErrNotExist) {
			return req, err
		}
		copyMode := req.CopyMode
		if copyMode == "" {
			copyMode = backend.WorkspaceCurrentWork
		}
		r, e := w.manager.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: b.workingDir, CopyMode: gitutil.WorkspaceCopyMode(copyMode), Ref: req.BaseRef})
		if e != nil {
			return req, e
		}
		if e = w.manager.BindSession(ctx, w.project, r.ID, gitutil.SessionBinding{SessionID: req.SessionID, UserID: meta.UserID, AppName: meta.AppName}); e != nil {
			_ = w.manager.SetState(ctx, w.project, r.ID, gitutil.WorkspaceCleanupBlocked, e.Error())
			return req, fmt.Errorf("workspace retained at %s; bind session: %w", r.InvocationDir, e)
		}
		// File checkpoints contain absolute paths from the original checkout. The
		// conversation and plan continue, but rollback starts a fresh file epoch in
		// the independent workspace so it can never restore into the source tree.
		if b.checkpoints != nil {
			b.checkpoints.ResetSession(req.SessionID)
		}
		req.WorkingDir = r.InvocationDir
		req.WorkspaceID = r.ID
		req.Mode, req.CopyMode, req.BaseRef = backend.WorkspaceCurrent, "", ""
		return req, nil
	}
	if req.SessionID != "" {
		r, binding, e := findCodeWorkspaceSession(ctx, w, b.fileStore, req.SessionID)
		if errors.Is(e, os.ErrNotExist) {
			return b.legacyWorkspaceResumeRequest(ctx, req.SessionID)
		}
		if e != nil {
			return req, e
		}
		if binding.AppName != codeAppName {
			return req, fmt.Errorf("workspace session ownership mismatch")
		}
		if e = b.validateWorkspaceHandoff(ctx, *r); e != nil {
			return req, e
		}
		if b.fileStore != nil {
			meta, e := b.fileStore.GetSessionMeta(req.SessionID)
			if e != nil {
				return req, e
			}
			if meta == nil || meta.AppName != binding.AppName || meta.UserID != binding.UserID {
				return req, fmt.Errorf("workspace transcript ownership mismatch")
			}
		}
		req.WorkspaceID = r.ID
		req.WorkingDir = r.InvocationDir
		req.Mode = backend.WorkspaceCurrent
		req.CopyMode = ""
		req.BaseRef = ""
		return req, nil
	}
	copy := req.CopyMode
	if copy == "" {
		copy = backend.WorkspaceCommitted
	}
	r, e := w.manager.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: b.workingDir, CopyMode: gitutil.WorkspaceCopyMode(copy), Ref: req.BaseRef})
	if e != nil {
		return req, e
	}
	// Destination already exists: the next process opens current, never creates twice.
	req.WorkingDir = r.InvocationDir
	req.WorkspaceID = r.ID
	req.Mode = backend.WorkspaceCurrent
	req.CopyMode = ""
	req.BaseRef = ""
	return req, nil
}

// Preparation checks availability but the fresh process must reacquire its own lease.
func (b *localAgentBackend) validateWorkspaceHandoff(ctx context.Context, r gitutil.WorkspaceRecord) error {
	w := b.workspace
	if err := w.manager.Validate(ctx, r); err != nil {
		return err
	}
	if w.record != nil && w.record.ID == r.ID && w.lease != nil {
		return nil
	}
	lease, err := w.manager.AcquireLease(ctx, w.project, r.ID)
	if err != nil {
		return err
	}
	return lease.Close()
}

func (b *lazyCodeBackend) PrepareWorkspaceLaunch(ctx context.Context, r backend.WorkspaceLaunchRequest) (backend.WorkspaceLaunchRequest, error) {
	if inner, ok := b.inner.(backend.CodeWorkspaceBackend); ok {
		return inner.PrepareWorkspaceLaunch(ctx, r)
	}
	return r, fmt.Errorf("Code backend not opened")
}

func (b *localAgentBackend) legacyWorkspaceResumeRequest(ctx context.Context, id string) (backend.WorkspaceLaunchRequest, error) {
	req := backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceCurrent, SessionID: id}
	if b.workspace == nil || b.fileStore == nil {
		return req, fmt.Errorf("saved workspace session not found")
	}
	meta, e := b.fileStore.GetSessionMeta(id)
	if e != nil {
		return req, e
	}
	if meta == nil || meta.AppName != codeAppName {
		return req, fmt.Errorf("saved Code session not found")
	}
	owners, e := b.workspace.owners(ctx)
	if e != nil {
		return req, e
	}
	for _, o := range owners {
		if o.UserID == meta.UserID {
			req.WorkingDir = o.Directory
			req.ProjectRoot = b.workspace.project.OriginalRoot
			return req, nil
		}
	}
	return req, fmt.Errorf("saved Code session belongs to another project")
}

// workspaceConversationRoot requires exact app/user metadata along the entire lineage.
func workspaceConversationRoot(store *persistentsession.FileStore, binding gitutil.SessionBinding) (*persistentsession.SessionMeta, error) {
	if store == nil || binding.AppName != codeAppName || binding.UserID == "" {
		return nil, fmt.Errorf("workspace transcript ownership mismatch")
	}
	seen := map[string]bool{}
	id := binding.SessionID
	for id != "" && !seen[id] {
		seen[id] = true
		meta, err := store.GetSessionMeta(id)
		if err != nil {
			return nil, err
		}
		if meta == nil || meta.AppName != binding.AppName || meta.UserID != binding.UserID {
			return nil, fmt.Errorf("workspace transcript ownership mismatch for %s", id)
		}
		if meta.ParentID == "" {
			return meta, nil
		}
		parent, err := store.GetSessionMeta(meta.ParentID)
		if err != nil {
			return nil, err
		}
		if parent == nil || parent.AppName != binding.AppName || parent.UserID != binding.UserID {
			return nil, fmt.Errorf("workspace transcript ownership mismatch")
		}
		if !store.IsCompactionEdge(*parent, *meta) {
			return meta, nil
		}
		id = meta.ParentID
	}
	return nil, fmt.Errorf("invalid workspace conversation lineage")
}

// resolveWorkspaceConversation is authoritative for both row titles and launch.
// Multiple compaction bindings are one conversation; distinct roots are ambiguous.
func resolveWorkspaceConversation(ctx context.Context, w *codeWorkspaceContext, store *persistentsession.FileStore, r gitutil.WorkspaceRecord) (*persistentsession.SessionMeta, error) {
	var root *persistentsession.SessionMeta
	for _, binding := range r.Sessions {
		meta, err := workspaceConversationRoot(store, binding)
		if err != nil {
			return nil, err
		}
		if root != nil && root.ID != meta.ID {
			return nil, fmt.Errorf("ambiguous conversations in workspace %s; checkout retained at %s", r.ID, r.InvocationDir)
		}
		root = meta
	}
	if root == nil {
		return nil, fmt.Errorf("workspace %s has no saved conversation; checkout retained at %s", r.ID, r.InvocationDir)
	}
	found, _, err := findCodeWorkspaceSession(ctx, w, store, root.ID)
	if err != nil {
		return nil, err
	}
	if found.ID != r.ID {
		return nil, fmt.Errorf("ambiguous workspace conversation binding")
	}
	return root, nil
}

func findCodeWorkspaceSession(ctx context.Context, w *codeWorkspaceContext, store *persistentsession.FileStore, id string) (*gitutil.WorkspaceRecord, *gitutil.SessionBinding, error) {
	if store == nil {
		return w.manager.FindSession(ctx, w.project, id)
	}
	requested, err := store.GetSessionMeta(id)
	if err != nil {
		return nil, nil, err
	}
	// Preserve deletion retries after index cleanup: exact durable bindings remain discoverable.
	if requested == nil {
		return w.manager.FindSession(ctx, w.project, id)
	}
	root, err := workspaceConversationRoot(store, gitutil.SessionBinding{SessionID: id, AppName: requested.AppName, UserID: requested.UserID})
	if err != nil {
		return nil, nil, err
	}
	records, err := w.manager.List(ctx, w.project)
	if err != nil {
		return nil, nil, err
	}
	var found *gitutil.WorkspaceRecord
	var binding *gitutil.SessionBinding
	for _, r := range records {
		for _, s := range r.Sessions {
			if s.AppName != requested.AppName || s.UserID != requested.UserID {
				if s.SessionID == id {
					return nil, nil, fmt.Errorf("workspace transcript ownership mismatch")
				}
				continue
			}
			candidate, e := workspaceConversationRoot(store, s)
			if e != nil {
				if s.SessionID == id {
					return nil, nil, e
				}
				continue
			}
			if candidate.ID != root.ID {
				continue
			}
			if found != nil && found.ID != r.ID {
				return nil, nil, fmt.Errorf("ambiguous workspace bindings for conversation %s", root.ID)
			}
			found, binding = &r, &s
		}
	}
	if found != nil {
		return found, binding, nil
	}
	return nil, nil, os.ErrNotExist
}

// Enrich project listing using only durable owners plus managed bindings.
func (b *localAgentBackend) projectSessionMetas(ctx context.Context) ([]persistentsession.SessionMeta, error) {
	snapshot, err := b.sessionListingSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := snapshot.roots
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}
