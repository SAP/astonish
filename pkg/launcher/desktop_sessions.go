package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"google.golang.org/adk/session"
)

// desktopSessionStore serves the desktop engine's session list and history
// straight from the Code session FileStore, without a session child. Listing
// and history are read-only; Rename and Delete change only sessions no other
// process holds. It never takes a workspace writer lease.
//
// The engine polls List every few seconds per repository, so the FileStore,
// the credential redactor and each directory's session user id are resolved
// once and reused.
type desktopSessionStore struct {
	// sessionsDir overrides the Code sessions directory (tests).
	sessionsDir string
	// redactorFn overrides the credential redactor source (tests).
	redactorFn func() *credentials.Redactor

	mu         sync.Mutex
	store      *persistentsession.FileStore
	redactor   *credentials.Redactor
	redactorAt time.Time
	uids       map[string]desktopUID
}

type desktopUID struct {
	uid string
	ok  bool
	at  time.Time
}

// desktopUIDTTL bounds how long a directory's resolved session owner is
// reused (a folder can become a managed workspace while the app runs).
const desktopUIDTTL = 30 * time.Second

// desktopRedactorTTL bounds how long the history redactor is reused before
// the credential store is read again.
const desktopRedactorTTL = 30 * time.Second

// NewDesktopSessionStore returns the engine.SessionStore backed by the same
// session files `astonish code` uses.
func NewDesktopSessionStore() engine.SessionStore { return &desktopSessionStore{} }

var _ engine.SessionStore = (*desktopSessionStore)(nil)

func (s *desktopSessionStore) fileStore() (*persistentsession.FileStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store != nil {
		return s.store, nil
	}
	dir := s.sessionsDir
	if dir == "" {
		app, err := config.LoadAppConfig()
		if err != nil {
			app = nil
		}
		if dir, err = codeSessionsDir(app); err != nil {
			return nil, err
		}
	}
	st, err := persistentsession.NewFileStore(dir)
	if err != nil {
		return nil, err
	}
	s.store = st
	return st, nil
}

// historyRedactor is the credential redactor applied to store-served
// history, the same one a session child uses (the credential store's). It is
// rebuilt every desktopRedactorTTL so secrets added while the app runs are
// redacted too. The store is only opened when its key already exists
// (credentials.KeyAvailable), so listing history never creates credential
// files. It is never nil.
func (s *desktopSessionStore) historyRedactor() *credentials.Redactor {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.redactor != nil && time.Since(s.redactorAt) < desktopRedactorTTL {
		return s.redactor
	}
	var r *credentials.Redactor
	if s.redactorFn != nil {
		r = s.redactorFn()
	} else if dir, err := config.GetConfigDir(); err == nil && credentials.KeyAvailable(dir) {
		if cs, err := credentials.Open(dir); err == nil {
			r = cs.Redactor()
		}
	}
	if r == nil {
		r = credentials.NewRedactor()
	}
	s.redactor, s.redactorAt = r, time.Now()
	return r
}

// userID caches desktopSessionUserID per directory for desktopUIDTTL.
func (s *desktopSessionStore) userID(ctx context.Context, dir string) (string, bool, error) {
	s.mu.Lock()
	if e, hit := s.uids[dir]; hit && time.Since(e.at) < desktopUIDTTL {
		s.mu.Unlock()
		return e.uid, e.ok, nil
	}
	s.mu.Unlock()
	uid, ok, leased, err := desktopSessionUserID(ctx, dir)
	if err != nil {
		return "", false, err
	}
	if leased {
		log.Printf("desktop-engine: resolving the session owner of %s took a workspace lease (released)", dir)
	}
	s.mu.Lock()
	if s.uids == nil {
		s.uids = map[string]desktopUID{}
	}
	s.uids[dir] = desktopUID{uid: uid, ok: ok, at: time.Now()}
	s.mu.Unlock()
	return uid, ok, nil
}

// desktopSessionUserID returns the session user id the TUI uses for dir.
// A managed workspace checkout added as a repository lists nothing (ok=false;
// its sessions are listed under the original repository), so
// resolveCodeWorkspace only ever runs in current-checkout mode, which takes no
// writer lease. leased reports whether a lease was (unexpectedly) held; it is
// always released before returning.
func desktopSessionUserID(ctx context.Context, dir string) (uid string, ok, leased bool, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false, false, err
	}
	if m, e := newLocalCodeWorkspaceManager(); e == nil {
		if r, e := m.LookupDirectory(ctx, abs); e == nil && r != nil {
			return "", false, false, nil
		}
	}
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: abs})
	if err != nil {
		return "", false, false, err
	}
	if w != nil {
		defer w.close()
		leased = w.lease != nil
		if w.owner != "" {
			return w.owner, true, leased, nil
		}
	}
	return codeUserIDForDir(abs), true, leased, nil
}

func (s *desktopSessionStore) List(ctx context.Context, dir string) ([]engine.SessionSummary, error) {
	uid, ok, err := s.userID(ctx, dir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return []engine.SessionSummary{}, nil
	}
	store, err := s.fileStore()
	if err != nil {
		return nil, err
	}
	metas, err := store.ListSessionMetas(codeAppName, uid)
	if err != nil {
		return nil, fmt.Errorf("list code sessions: %w", err)
	}
	byID := make(map[string]persistentsession.SessionMeta, len(metas))
	for _, m := range metas {
		byID[m.ID] = m
	}
	out := make([]engine.SessionSummary, 0, len(metas))
	updated := map[string]time.Time{}
	for _, m := range metas {
		if m.MessageCount == 0 {
			continue
		}
		if m.ParentID != "" {
			if parent, found := byID[m.ParentID]; found && store.IsCompactionEdge(parent, m) {
				continue
			}
			if parent, e := store.GetSessionMeta(m.ParentID); e == nil && parent != nil && store.IsCompactionEdge(*parent, m) {
				continue
			}
		}
		// A compacted session's activity lives on its latest descendant.
		at := m.UpdatedAt
		if tip := store.LatestDescendant(m.ID); tip != m.ID {
			if tm, e := store.GetSessionMeta(tip); e == nil && tm != nil && tm.UpdatedAt.After(at) {
				at = tm.UpdatedAt
			}
		}
		updated[m.ID] = at
		out = append(out, engine.SessionSummary{
			ID:           m.ID,
			Title:        m.Title,
			UpdatedAt:    at.UTC().Format(time.RFC3339),
			MessageCount: m.MessageCount,
		})
	}
	// Sessions of the project's managed workspaces are listed under the
	// repository too, like the TUI's /sessions.
	ws, err := desktopWorkspaceBindings(ctx, dir)
	if err != nil {
		return nil, err
	}
	listed := make(map[string]int, len(out))
	for i, e := range out {
		listed[e.ID] = i
	}
	for id, b := range ws {
		m, err := store.GetSessionMeta(id)
		if err != nil || m == nil || m.AppName != codeAppName || m.UserID != b.userID || m.MessageCount == 0 {
			continue
		}
		if m.ParentID != "" {
			if parent, e := store.GetSessionMeta(m.ParentID); e == nil && parent != nil && store.IsCompactionEdge(*parent, *m) {
				continue
			}
		}
		info := &engine.SessionWorkspace{
			ID: b.record.ID, Path: b.record.InvocationDir, Branch: b.record.WorkspaceBranch,
			SourceBranch: b.record.SourceBranch, Retained: b.record.State == gitutil.WorkspaceRetained,
		}
		if i, ok := listed[id]; ok {
			out[i].Workspace = info
			continue
		}
		at := m.UpdatedAt
		if tip := store.LatestDescendant(m.ID); tip != m.ID {
			if tm, e := store.GetSessionMeta(tip); e == nil && tm != nil && tm.UpdatedAt.After(at) {
				at = tm.UpdatedAt
			}
		}
		updated[m.ID] = at
		out = append(out, engine.SessionSummary{
			ID: m.ID, Title: m.Title, UpdatedAt: at.UTC().Format(time.RFC3339),
			MessageCount: m.MessageCount, Workspace: info,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return updated[out[i].ID].After(updated[out[j].ID]) })
	return out, nil
}

func (s *desktopSessionStore) History(ctx context.Context, dir, id string) (json.RawMessage, error) {
	store, meta, err := s.ownedMeta(ctx, dir, id)
	if err != nil {
		return nil, err
	}
	tip := store.LatestDescendant(id)
	resp, err := store.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: meta.UserID, SessionID: tip})
	if err != nil || resp == nil || resp.Session == nil {
		return nil, engine.ErrSessionNotFound
	}
	msgs := api.SessionHistoryMessages(resp.Session, s.historyRedactor())
	if msgs == nil {
		msgs = []api.StudioMessage{}
	}
	return json.Marshal(msgs)
}

func (s *desktopSessionStore) Locked(id string) bool {
	store, err := s.fileStore()
	if err != nil {
		return false
	}
	return persistentsession.CodeSessionLocked(store.BaseDir(), id)
}

// ownedMeta returns id's metadata when it is a Code session of dir.
func (s *desktopSessionStore) ownedMeta(ctx context.Context, dir, id string) (*persistentsession.FileStore, *persistentsession.SessionMeta, error) {
	uid, ok, err := s.userID(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, engine.ErrSessionNotFound
	}
	store, err := s.fileStore()
	if err != nil {
		return nil, nil, err
	}
	meta, err := store.GetSessionMeta(id)
	if err != nil || meta == nil || meta.AppName != codeAppName {
		return nil, nil, engine.ErrSessionNotFound
	}
	if meta.UserID == uid {
		return store, meta, nil
	}
	// A session of one of the project's managed workspaces (bound to it by
	// the workspace registry, with the binding's own user id).
	ws, err := desktopWorkspaceBindings(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	if b, ok := ws[id]; ok && b.userID == meta.UserID {
		return store, meta, nil
	}
	return nil, nil, engine.ErrSessionNotFound
}

// desktopWorkspaceBinding is a session bound to a managed workspace.
type desktopWorkspaceBinding struct {
	userID string
	record gitutil.WorkspaceRecord
}

// desktopWorkspaceBindings returns the sessions bound to the managed
// workspaces of dir's project, by session id. Non-git folders have none.
// It resolves the project in current-checkout mode and takes no lease.
func desktopWorkspaceBindings(ctx context.Context, dir string) (map[string]desktopWorkspaceBinding, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: abs})
	if err != nil {
		return nil, err
	}
	out := map[string]desktopWorkspaceBinding{}
	if w == nil {
		return out, nil
	}
	defer w.close()
	records, err := w.manager.List(ctx, w.project)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.State == gitutil.WorkspaceRemoved || r.State == gitutil.WorkspaceDeleting {
			continue
		}
		for _, b := range r.Sessions {
			if b.AppName == codeAppName && b.UserID != "" {
				out[b.SessionID] = desktopWorkspaceBinding{userID: b.UserID, record: r}
			}
		}
	}
	return out, nil
}

// Rename sets a manual title on a stored session of dir. The session must
// not be open anywhere (the engine checks the lock); an open session is
// renamed through its child so the running backend keeps the manual title.
func (s *desktopSessionStore) Rename(ctx context.Context, dir, id, title string) error {
	t, ok := validManualTitle(title)
	if !ok {
		return engine.ErrInvalidTitle
	}
	store, _, err := s.ownedMeta(ctx, dir, id)
	if err != nil {
		return err
	}
	if err := store.SetSessionTitle(ctx, id, t); err != nil {
		return fmt.Errorf("set session title: %w", err)
	}
	return nil
}

// Delete removes a stored session of dir through the TUI's own deletion
// path (deleteCodeSessionData), so a session that owns a managed workspace
// also loses its checkout and astonish/ws-* branch. It holds the session lock
// for the duration, so a TUI or app opening the session meanwhile cannot
// write to it.
func (s *desktopSessionStore) Delete(ctx context.Context, dir, id string) error {
	store, _, err := s.ownedMeta(ctx, dir, id)
	if err != nil {
		return err
	}
	lock, err := persistentsession.LockCodeSession(store.BaseDir(), id)
	if errors.Is(err, persistentsession.ErrCodeSessionLocked) {
		return engine.ErrSessionLocked
	}
	if err != nil {
		return err
	}
	if err := deleteDesktopSession(ctx, store, dir, id); err != nil {
		_ = lock.Close()
		if errors.Is(err, gitutil.ErrWorkspaceBusy) {
			return fmt.Errorf("%w: %s", engine.ErrSessionBusy, err.Error())
		}
		return err
	}
	return lock.CloseAndRemove()
}

// deleteDesktopSession deletes id like finishCodeSessionDeletion does, from a
// backend rooted at dir in current-checkout mode (no writer lease). Unlike
// the handoff it also accepts non-Git folders (w == nil).
func deleteDesktopSession(ctx context.Context, store *persistentsession.FileStore, dir, id string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	app, err := config.LoadAppConfig()
	if err != nil {
		app = &config.AppConfig{}
	}
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: abs})
	if err != nil {
		return err
	}
	if w != nil {
		defer w.close()
	}
	checkpoints, err := persistentsession.NewCheckpointStore(store.BaseDir())
	if err != nil {
		return err
	}
	b := &localAgentBackend{workingDir: abs, userID: codeUserIDForDir(abs), fileStore: store, sessionSvc: store, appConfig: app, checkpoints: checkpoints}
	if w != nil {
		b.workspace = w
		if w.owner != "" {
			b.userID = w.owner
		}
	}
	return b.DeleteSession(ctx, id)
}

// Root returns the folder a stored session of dir works in: the checkout of
// the managed workspace it is bound to, or dir itself. Workspace resolution
// runs in current-checkout mode and takes no writer lease.
func (s *desktopSessionStore) Root(ctx context.Context, dir, id string) (string, error) {
	store, _, err := s.ownedMeta(ctx, dir, id)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: abs})
	if err != nil {
		return "", err
	}
	if w == nil {
		return abs, nil
	}
	defer w.close()
	r, _, err := findCodeWorkspaceSession(ctx, w, store, id)
	if err != nil || r == nil {
		return abs, nil
	}
	if st, statErr := os.Stat(r.InvocationDir); statErr != nil || !st.IsDir() {
		return "", fmt.Errorf("%w: workspace no longer exists", engine.ErrSessionNotFound)
	}
	return r.InvocationDir, nil
}
