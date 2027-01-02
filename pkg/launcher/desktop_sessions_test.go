package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adkmodel "google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

func desktopSessionsTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

// seedDesktopSession creates a session with one event for dir through a
// backend with the TUI's user id for dir.
func seedDesktopSession(t *testing.T, store *persistentsession.FileStore, dir, title string, state map[string]any) string {
	t.Helper()
	ctx := context.Background()
	b := &localAgentBackend{sessionSvc: common.NewAutoInitService(store), fileStore: store, userID: codeUserIDForDir(dir), appConfig: &config.AppConfig{}}
	resp, err := b.sessionSvc.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: b.userID, State: state})
	if err != nil {
		t.Fatal(err)
	}
	ev := &adksession.Event{ID: "e-" + title, Author: "user", Timestamp: time.Now()}
	ev.Content = genai.NewContentFromText("hello "+title, "user")
	if err := b.sessionSvc.AppendEvent(ctx, resp.Session, ev); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionTitle(ctx, resp.Session.ID(), title); err != nil {
		t.Fatal(err)
	}
	return resp.Session.ID()
}

func TestDesktopSessionStoreListsPerDirectory(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	sessionsDir, err := codeSessionsDir(nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	d, other := desktopSessionsTestRepo(t), desktopSessionsTestRepo(t)
	older := seedDesktopSession(t, store, d, "older", nil)
	time.Sleep(10 * time.Millisecond)
	id := seedDesktopSession(t, store, d, "first", nil)
	child := seedDesktopSession(t, store, d, "compacted", map[string]any{persistentsession.StateKeyParentID: id})
	// An empty session (no events) is not listed.
	if _, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: codeUserIDForDir(d)}); err != nil {
		t.Fatal(err)
	}
	foreign := seedDesktopSession(t, store, other, "elsewhere", nil)

	s := NewDesktopSessionStore()
	list, err := s.List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range list {
		ids = append(ids, e.ID)
	}
	if len(list) != 2 || list[1].ID != older || list[0].ID != id {
		t.Fatalf("list for D = %v (want [%s %s]; compaction child %s and empty hidden)", ids, id, older, child)
	}
	if list[0].Title != "first" || list[0].MessageCount != 1 || list[0].UpdatedAt == "" {
		t.Fatalf("summary = %+v", list[0])
	}
	otherList, err := s.List(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if len(otherList) != 1 || otherList[0].ID != foreign {
		t.Fatalf("list for other dir = %+v", otherList)
	}

	h, err := s.History(ctx, d, id)
	if err != nil || !strings.Contains(string(h), "hello") {
		t.Fatalf("history = %s %v", h, err)
	}
	if _, err := s.History(ctx, d, foreign); !errors.Is(err, engine.ErrSessionNotFound) {
		t.Fatalf("foreign history err = %v", err)
	}
	if _, err := s.History(ctx, d, "missing-id"); !errors.Is(err, engine.ErrSessionNotFound) {
		t.Fatalf("missing history err = %v", err)
	}

	if s.Locked(id) {
		t.Fatal("unheld session reported locked")
	}
	l, err := persistentsession.LockCodeSession(store.BaseDir(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Locked(id) {
		t.Fatal("held session not reported locked")
	}
	_ = l.Close()
}

func TestDesktopSessionStoreTakesNoWriterLease(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	d := desktopSessionsTestRepo(t)
	abs, _ := filepath.Abs(d)
	uid, ok, leased, err := desktopSessionUserID(context.Background(), d)
	if err != nil || !ok {
		t.Fatalf("desktopSessionUserID = %q %v %v", uid, ok, err)
	}
	if leased {
		t.Fatal("current-checkout listing took a workspace writer lease")
	}
	if uid != codeUserIDForDir(abs) {
		t.Fatalf("uid = %q, want the TUI id %q", uid, codeUserIDForDir(abs))
	}
}

// History served from the store (no child running) is redacted with the
// credential redactor, like the child's own history.
func TestDesktopSessionStoreRedactsHistory(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	sessionsDir, err := codeSessionsDir(nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	d := desktopSessionsTestRepo(t)
	id := seedDesktopSession(t, store, d, "secret", nil)
	const secret = "sk-desktop-history-secret-0123456789"
	resp, err := store.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: codeUserIDForDir(d), SessionID: id})
	if err != nil {
		t.Fatal(err)
	}
	ev := &adksession.Event{ID: "e-model", Author: "astonish", Timestamp: time.Now()}
	ev.Content = genai.NewContentFromText("your key is "+secret, "model")
	if err := common.NewAutoInitService(store).AppendEvent(ctx, resp.Session, ev); err != nil {
		t.Fatal(err)
	}

	red := credentials.NewRedactor()
	red.AddSecret("provider/key", secret)
	s := &desktopSessionStore{redactorFn: func() *credentials.Redactor { return red }}
	h, err := s.History(ctx, d, id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(h), secret) || !strings.Contains(string(h), "[REDACTED]") {
		t.Fatalf("history not redacted: %s", h)
	}
}

// Resuming a compacted session moves the backend to the compaction tip, but
// the desktop child keeps reporting the root id (the id the engine, the
// session list and the session lock use).
func TestDesktopSessionResumeCompactedReportsRootID(t *testing.T) {
	dir := t.TempDir()
	store, err := persistentsession.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	root := seedDesktopSession(t, store, repo, "root", nil)
	time.Sleep(10 * time.Millisecond)
	tip := seedDesktopSession(t, store, repo, "tip", map[string]any{persistentsession.StateKeyParentID: root})
	if got := store.LatestDescendant(root); got != tip {
		t.Fatalf("LatestDescendant = %q, want tip %q", got, tip)
	}
	b := &localAgentBackend{sessionSvc: common.NewAutoInitService(store), fileStore: store, userID: codeUserIDForDir(repo), appConfig: &config.AppConfig{}}
	if _, err := b.ResumeSession(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if b.sessionID != tip {
		t.Fatalf("backend session = %q, want tip %q", b.sessionID, tip)
	}
	if got := newDesktopAgent(b).Info().SessionID; got != root {
		t.Fatalf("Info().SessionID = %q, want root %q", got, root)
	}
	if !persistentsession.CodeSessionLocked(dir, root) {
		t.Fatal("root is not locked")
	}
}

// The history redactor is reused, then rebuilt after desktopRedactorTTL so
// secrets added while the app runs are redacted too.
func TestDesktopSessionStoreRedactorRefreshes(t *testing.T) {
	calls := 0
	s := &desktopSessionStore{redactorFn: func() *credentials.Redactor { calls++; return credentials.NewRedactor() }}
	first := s.historyRedactor()
	if s.historyRedactor() != first || calls != 1 {
		t.Fatalf("redactor not reused (calls=%d)", calls)
	}
	s.mu.Lock()
	s.redactorAt = time.Now().Add(-2 * desktopRedactorTTL)
	s.mu.Unlock()
	if s.historyRedactor() == first || calls != 2 {
		t.Fatalf("redactor not refreshed after TTL (calls=%d)", calls)
	}
}

func desktopTestStore(t *testing.T) *persistentsession.FileStore {
	t.Helper()
	sessionsDir, err := codeSessionsDir(nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestDesktopSessionStoreRename(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	store := desktopTestStore(t)
	d, other := desktopSessionsTestRepo(t), desktopSessionsTestRepo(t)
	id := seedDesktopSession(t, store, d, "before", nil)
	foreign := seedDesktopSession(t, store, other, "elsewhere", nil)
	s := NewDesktopSessionStore()
	if err := s.Rename(ctx, d, id, "  After rename "); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetSessionTitle(ctx, id); got != "After rename" {
		t.Fatalf("title = %q", got)
	}
	list, _ := s.List(ctx, d)
	if len(list) != 1 || list[0].Title != "After rename" {
		t.Fatalf("list = %+v", list)
	}
	if err := s.Rename(ctx, d, foreign, "x"); !errors.Is(err, engine.ErrSessionNotFound) {
		t.Fatalf("foreign rename err = %v", err)
	}
	if err := s.Rename(ctx, d, id, "  "); !errors.Is(err, engine.ErrInvalidTitle) {
		t.Fatalf("empty rename err = %v", err)
	}
}

func TestDesktopSessionStoreDelete(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	store := desktopTestStore(t)
	d, other := desktopSessionsTestRepo(t), desktopSessionsTestRepo(t)
	id := seedDesktopSession(t, store, d, "doomed", nil)
	kept := seedDesktopSession(t, store, d, "kept", nil)
	foreign := seedDesktopSession(t, store, other, "elsewhere", nil)
	s := NewDesktopSessionStore()

	l, err := persistentsession.LockCodeSession(store.BaseDir(), kept)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, d, kept); !errors.Is(err, engine.ErrSessionLocked) {
		t.Fatalf("locked delete err = %v", err)
	}
	_ = l.Close()
	if err := s.Delete(ctx, d, foreign); !errors.Is(err, engine.ErrSessionNotFound) {
		t.Fatalf("foreign delete err = %v", err)
	}
	if err := s.Delete(ctx, d, id); err != nil {
		t.Fatal(err)
	}
	if meta, _ := store.GetSessionMeta(id); meta != nil {
		t.Fatalf("index entry kept: %+v", meta)
	}
	transcript := filepath.Join(store.BaseDir(), codeAppName, codeUserIDForDir(d), id+".jsonl")
	if _, err := os.Stat(transcript); !os.IsNotExist(err) {
		t.Fatalf("transcript kept: %v", err)
	}
	list, _ := s.List(ctx, d)
	if len(list) != 1 || list[0].ID != kept {
		t.Fatalf("list after delete = %+v", list)
	}
	if err := s.Delete(ctx, d, id); !errors.Is(err, engine.ErrSessionNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
}

// Deleting a session that owns a managed workspace removes the checkout and
// its astonish/ws-* branch, exactly like the TUI's /sessions delete.
func TestDesktopSessionDeleteRemovesWorkspace(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	store := desktopTestStore(t)
	m, err := newLocalCodeWorkspaceManager()
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	id := seedDesktopSession(t, store, dir, "in workspace", nil)
	if err := m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: id, UserID: codeUserIDForDir(dir), AppName: codeAppName}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.InvocationDir); err != nil {
		t.Fatalf("workspace checkout missing before delete: %v", err)
	}
	if out, _ := exec.Command("git", "-C", dir, "branch", "--list", "astonish/ws-*").CombinedOutput(); strings.TrimSpace(string(out)) == "" {
		t.Fatal("no managed branch before delete")
	}
	if err := deleteDesktopSession(ctx, store, dir, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.InvocationDir); !os.IsNotExist(err) {
		t.Fatalf("workspace checkout kept: %v", err)
	}
	out, err := exec.Command("git", "-C", dir, "branch", "--list", "astonish/ws-*").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("managed branch kept: %q %v", out, err)
	}
	if meta, _ := store.GetSessionMeta(id); meta != nil {
		t.Fatalf("session kept: %+v", meta)
	}
}

func TestDesktopSessionStoreRoot(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	store := desktopTestStore(t)
	other := desktopSessionsTestRepo(t)
	plain := seedDesktopSession(t, store, dir, "plain", nil)
	foreign := seedDesktopSession(t, store, other, "elsewhere", nil)
	s := NewDesktopSessionStore()
	root, err := s.Root(ctx, dir, plain)
	if err != nil || root != dir {
		t.Fatalf("plain root = %q %v, want %q", root, err, dir)
	}
	if _, err := s.Root(ctx, dir, foreign); !errors.Is(err, engine.ErrSessionNotFound) {
		t.Fatalf("foreign root err = %v", err)
	}
	m, err := newLocalCodeWorkspaceManager()
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ws := seedDesktopSession(t, store, dir, "in workspace", nil)
	if err := m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: ws, UserID: codeUserIDForDir(dir), AppName: codeAppName}); err != nil {
		t.Fatal(err)
	}
	root, err = s.Root(ctx, dir, ws)
	if err != nil || root != r.InvocationDir {
		t.Fatalf("workspace root = %q %v, want %q", root, err, r.InvocationDir)
	}
}

// A session bound to a managed workspace is listed under the repository with
// its workspace, and History and Root work for it.
func TestDesktopSessionStoreListsWorkspaceSessions(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	store := desktopTestStore(t)
	m, err := newLocalCodeWorkspaceManager()
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	// Like the TUI, the workspace session is owned by the checkout's user id.
	id := seedDesktopSession(t, store, r.InvocationDir, "workspace work", nil)
	wsUID := codeUserIDForDir(r.InvocationDir)
	if err := m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: id, UserID: wsUID, AppName: codeAppName}); err != nil {
		t.Fatal(err)
	}
	plain := seedDesktopSession(t, store, dir, "plain work", nil)
	s := NewDesktopSessionStore()
	list, err := s.List(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var got *engine.SessionSummary
	sawPlain := false
	for i := range list {
		switch list[i].ID {
		case id:
			got = &list[i]
		case plain:
			sawPlain = list[i].Workspace == nil
		}
	}
	if got == nil || got.Workspace == nil || got.Workspace.Branch != r.WorkspaceBranch || got.Workspace.Path != r.InvocationDir || got.Title != "workspace work" {
		t.Fatalf("workspace session row = %+v (list %+v)", got, list)
	}
	if !sawPlain {
		t.Fatalf("plain session missing or marked as workspace: %+v", list)
	}
	h, err := s.History(ctx, dir, id)
	if err != nil || !strings.Contains(string(h), "workspace work") {
		t.Fatalf("history = %s %v", h, err)
	}
	root, err := s.Root(ctx, dir, id)
	if err != nil || root != r.InvocationDir {
		t.Fatalf("root = %q %v", root, err)
	}
	if err := s.Rename(ctx, dir, id, "renamed ws"); err != nil {
		t.Fatal(err)
	}
}

// TestDesktopSessionStoreMatchesTUIListing: the app lists exactly the
// sessions /sessions lists for the folder, in the same order.
func TestDesktopSessionStoreMatchesTUIListing(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	store := desktopTestStore(t)
	m, err := newLocalCodeWorkspaceManager()
	if err != nil {
		t.Fatal(err)
	}
	plainOld := seedDesktopSession(t, store, dir, "plain old", nil)
	time.Sleep(10 * time.Millisecond)
	var wsIDs []string
	for i := 0; i < 2; i++ {
		r, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		id := seedDesktopSession(t, store, r.InvocationDir, "workspace "+string(rune('a'+i)), nil)
		if err := m.BindSession(ctx, r.Project, r.ID, gitutil.SessionBinding{SessionID: id, UserID: codeUserIDForDir(r.InvocationDir), AppName: codeAppName}); err != nil {
			t.Fatal(err)
		}
		wsIDs = append(wsIDs, id)
		time.Sleep(10 * time.Millisecond)
	}
	// A session started inside a workspace checkout before it was bound: the
	// TUI finds it through the project's owner registry, not a binding.
	r3, err := m.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if w3, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: r3.InvocationDir}); err != nil {
		t.Fatal(err)
	} else {
		w3.close()
	}
	unbound := seedDesktopSession(t, store, r3.InvocationDir, "unbound workspace", nil)
	time.Sleep(10 * time.Millisecond)
	plainNew := seedDesktopSession(t, store, dir, "plain new", nil)

	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b := &localAgentBackend{fileStore: store, userID: w.owner, workingDir: dir, workspace: w}
	tui, err := b.ListSessions(ctx)
	w.close()
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewDesktopSessionStore().List(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var tuiIDs, appIDs []string
	for _, s := range tui {
		tuiIDs = append(tuiIDs, s.ID)
	}
	for _, s := range app {
		appIDs = append(appIDs, s.ID)
	}
	if strings.Join(tuiIDs, ",") != strings.Join(appIDs, ",") {
		t.Fatalf("app list %v != /sessions %v", appIDs, tuiIDs)
	}
	want := []string{plainNew, unbound, wsIDs[1], wsIDs[0], plainOld}
	if strings.Join(appIDs, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want newest first %v", appIDs, want)
	}
	for _, s := range app {
		isWS := s.ID == wsIDs[0] || s.ID == wsIDs[1]
		if (s.Workspace != nil) != isWS {
			t.Fatalf("workspace marker wrong for %s: %+v", s.Title, s.Workspace)
		}
	}
}

// A session compacted while open: the archive becomes the listed root, the
// live session keeps its id (and its lock). The store maps the live id to
// that root, reports the root locked while the live id is held, and a second
// resume through the root is refused instead of opening a second writer.
func TestDesktopSessionStoreCompactedWhileOpen(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	sessionsDir, err := codeSessionsDir(nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	repo := desktopSessionsTestRepo(t)
	live := seedDesktopSession(t, store, repo, "Fleet Removal", nil)
	if err := store.SetSessionTitle(context.Background(), live, "Fleet Removal"); err != nil {
		t.Fatal(err)
	}
	evs := []*adksession.Event{{ID: "s1", Author: "model", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("summary", genai.RoleModel)}, Timestamp: time.Now()}}
	archive, err := store.ArchiveAndReplaceEvents(codeAppName, codeUserIDForDir(repo), live, evs)
	if err != nil {
		t.Fatal(err)
	}
	s := NewDesktopSessionStore().(*desktopSessionStore)
	if got := s.ConversationRoot(live); got != archive {
		t.Fatalf("ConversationRoot(live) = %q, want archive %q", got, archive)
	}
	if got := s.ConversationRoot(archive); got != archive {
		t.Fatalf("ConversationRoot(archive) = %q", got)
	}
	list, err := s.List(context.Background(), repo)
	if err != nil || len(list) != 1 || list[0].ID != archive || list[0].Title != "Fleet Removal" {
		t.Fatalf("list = %+v %v, want one row for the archive root titled Fleet Removal", list, err)
	}
	lock, err := persistentsession.LockCodeSession(store.BaseDir(), live)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if !s.Locked(archive) {
		t.Fatal("root not reported locked while its live tip is held")
	}
	b := &localAgentBackend{sessionSvc: common.NewAutoInitService(store), fileStore: store, userID: codeUserIDForDir(repo), appConfig: &config.AppConfig{}}
	if _, err := b.ResumeSession(context.Background(), archive); !errors.Is(err, persistentsession.ErrCodeSessionLocked) {
		t.Fatalf("resume through the root while the tip is held = %v, want ErrCodeSessionLocked", err)
	}
}

// The same backend that holds a session compacted while open may resume it
// through its new root: its own lock on the tip is not "another window".
func TestResumeCompactedRootHeldBySameBackend(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	store := desktopTestStore(t)
	repo := desktopSessionsTestRepo(t)
	live := seedDesktopSession(t, store, repo, "Fleet Removal", nil)
	b := &localAgentBackend{sessionSvc: common.NewAutoInitService(store), fileStore: store, userID: codeUserIDForDir(repo), appConfig: &config.AppConfig{}}
	if _, err := b.ResumeSession(context.Background(), live); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	evs := []*adksession.Event{{ID: "s1", Author: "model", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("summary", genai.RoleModel)}, Timestamp: time.Now()}}
	archive, err := store.ArchiveAndReplaceEvents(codeAppName, codeUserIDForDir(repo), live, evs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ResumeSession(context.Background(), archive); err != nil {
		t.Fatalf("resume own compacted root = %v", err)
	}
	if b.sessionID != live {
		t.Fatalf("backend session = %q, want the live tip %q", b.sessionID, live)
	}
}
