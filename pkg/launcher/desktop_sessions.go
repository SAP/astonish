package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"google.golang.org/adk/session"
)

// desktopSessionStore serves the desktop engine's session list and history
// straight from the Code session FileStore, without a session child. It is
// read-only: it never creates, locks or deletes sessions, and never takes a
// workspace writer lease.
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
// Managed workspace checkouts are not listed in this phase (ok=false), so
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
	sort.SliceStable(out, func(i, j int) bool { return updated[out[i].ID].After(updated[out[j].ID]) })
	return out, nil
}

func (s *desktopSessionStore) History(ctx context.Context, dir, id string) (json.RawMessage, error) {
	uid, ok, err := s.userID(ctx, dir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, engine.ErrSessionNotFound
	}
	store, err := s.fileStore()
	if err != nil {
		return nil, err
	}
	meta, err := store.GetSessionMeta(id)
	if err != nil || meta == nil || meta.AppName != codeAppName || meta.UserID != uid {
		return nil, engine.ErrSessionNotFound
	}
	tip := store.LatestDescendant(id)
	resp, err := store.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: uid, SessionID: tip})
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
