package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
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

// listingRows returns dir's sessions exactly as the TUI's /sessions lists
// them (same sessions, same order), through the TUI's own listing code: a
// backend rooted at dir in current-checkout mode, which takes no writer lease.
func (s *desktopSessionStore) listingRows(ctx context.Context, dir string) ([]codeSessionRow, error) {
	uid, ok, err := s.userID(ctx, dir)
	if err != nil || !ok {
		return nil, err
	}
	store, err := s.fileStore()
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: abs})
	if err != nil {
		return nil, err
	}
	if w != nil {
		defer w.close()
	}
	b := &localAgentBackend{fileStore: store, userID: uid, workingDir: abs, workspace: w}
	snapshot, err := b.sessionListingSnapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("list code sessions: %w", err)
	}
	return b.metadataSessionRows(snapshot), nil
}

func (s *desktopSessionStore) List(ctx context.Context, dir string) ([]engine.SessionSummary, error) {
	rows, err := s.listingRows(ctx, dir)
	if err != nil {
		return nil, err
	}
	out := make([]engine.SessionSummary, 0, len(rows))
	for _, r := range rows {
		// A session with no messages yet (one being created right now) is
		// shown by the engine from its live child instead.
		if r.summary.MessageCount == 0 {
			continue
		}
		e := engine.SessionSummary{
			ID: r.summary.ID, Title: r.summary.Title, MessageCount: r.summary.MessageCount,
		}
		if e.Title == untitledCodeSession {
			e.Title = ""
		}
		if !r.updated.IsZero() {
			e.UpdatedAt = r.updated.UTC().Format(time.RFC3339)
		}
		if rec := r.record; rec != nil {
			e.Workspace = &engine.SessionWorkspace{
				ID: rec.ID, Path: rec.InvocationDir, Branch: rec.WorkspaceBranch,
				SourceBranch: rec.SourceBranch, Retained: rec.State == gitutil.WorkspaceRetained,
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// untitledCodeSession is the placeholder /sessions shows for a session with
// no title; the app shows its own placeholder instead.
const untitledCodeSession = "(untitled)"

func (s *desktopSessionStore) History(ctx context.Context, dir, id string) (json.RawMessage, error) {
	store, meta, err := s.ownedMeta(ctx, dir, id)
	if err != nil {
		return nil, err
	}
	tip := store.LatestDescendant(id)
	// The engine only reads sessions; its children (other processes) write
	// them. Read the chain from disk every time, or a session opened once
	// in this engine keeps showing the point it was at then.
	store.ForgetCached(store.AncestorChain(tip)...)
	store.ForgetCached(tip)
	sess, err := codeLineageSession(ctx, store, meta.UserID, tip)
	if err != nil || sess == nil {
		return nil, engine.ErrSessionNotFound
	}
	msgs := api.SessionHistoryMessages(sess, s.historyRedactor())
	if msgs == nil {
		msgs = []api.StudioMessage{}
	}
	return json.Marshal(msgs)
}

// ConversationRoot returns the root of id's compaction chain. Compaction
// archives the full history under a new parent session and keeps the live
// session's id, so a session compacted during a turn is listed under that
// parent. It follows compaction edges only (same app, user and delegation
// identity, from the index metadata, as the session listing does).
func (s *desktopSessionStore) ConversationRoot(id string) string {
	store, err := s.fileStore()
	if err != nil || id == "" {
		return id
	}
	cur := id
	seen := map[string]bool{}
	for !seen[cur] {
		seen[cur] = true
		meta, err := store.GetSessionMeta(cur)
		if err != nil || meta == nil || meta.ParentID == "" {
			break
		}
		parent, err := store.GetSessionMeta(meta.ParentID)
		if err != nil || parent == nil || !persistentsession.MetadataCompactionEdge(*parent, *meta) {
			break
		}
		cur = parent.ID
	}
	return cur
}

var _ engine.SessionRootResolver = (*desktopSessionStore)(nil)

// Locked reports whether id, or the live tip of its compaction chain, is
// held by another process: a session compacted while open is listed by its
// new root while its writer holds the lock on the tip's id.
func (s *desktopSessionStore) Locked(id string) bool {
	store, err := s.fileStore()
	if err != nil {
		return false
	}
	if persistentsession.CodeSessionLocked(store.BaseDir(), id) {
		return true
	}
	if tip := store.LatestDescendant(id); tip != "" && tip != id {
		return persistentsession.CodeSessionLocked(store.BaseDir(), tip)
	}
	return false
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
	// A session /sessions lists for dir under another owner (one of the
	// project's managed workspaces or another alias of the folder).
	rows, err := s.listingRows(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		if r.summary.ID == id {
			return store, meta, nil
		}
	}
	return nil, nil, engine.ErrSessionNotFound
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
