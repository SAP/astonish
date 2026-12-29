package launcher

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/engine"
	persistentsession "github.com/SAP/astonish/pkg/session"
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
