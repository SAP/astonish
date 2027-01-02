package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

// seedPreHandoffDelegate mimics a delegate written before delegates persisted
// an immutable handoff: shared `astonish` app, ordinary conversation events,
// and no delegation state keys at all.
func seedPreHandoffDelegate(t *testing.T, b *localAgentBackend, parent, user, title string, delta map[string]any) string {
	t.Helper()
	ctx := context.Background()
	resp, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: "astonish", UserID: user, State: map[string]any{persistentsession.StateKeyParentID: parent}})
	if err != nil {
		t.Fatal(err)
	}
	ev := &adksession.Event{ID: "e-" + resp.Session.ID(), Author: "user", Actions: adksession.EventActions{StateDelta: delta}}
	ev.Content = genai.NewContentFromText("legacy delegated work", "user")
	if err := b.fileStore.AppendEvent(ctx, resp.Session, ev); err != nil {
		t.Fatal(err)
	}
	if title != "" {
		if err := b.fileStore.SetSessionTitle(ctx, resp.Session.ID(), title); err != nil {
			t.Fatal(err)
		}
	}
	return resp.Session.ID()
}

func TestCodeSessionDeletionPreHandoffDelegates(t *testing.T) {
	for _, mode := range []string{"system", "owner", "compacted", "nested", "many"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			b := newFileStoreBackend(t, t.TempDir(), "owner")
			root := seedSession(t, b, "delete pre-handoff tree")
			user := store.SystemUserID
			if mode == "owner" {
				user = b.userID
			}
			child := seedPreHandoffDelegate(t, b, root, user, "old delegate", nil)
			switch mode {
			case "compacted":
				for range 2 {
					if _, err := b.fileStore.ArchiveAndReplaceEvents("astonish", user, child, persistentsession.ContentsToSessionEvents([]*genai.Content{genai.NewContentFromText("summary", "model")})); err != nil {
						t.Fatal(err)
					}
				}
			case "nested":
				seedPreHandoffDelegate(t, b, child, user, "grandchild", nil)
			case "many":
				for range 5 {
					seedPreHandoffDelegate(t, b, root, user, "sibling", nil)
				}
			}
			metas, err := b.fileStore.Index().Load()
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
			if err != nil {
				t.Fatal(err)
			}
			b.fileStore, b.sessionSvc = reopened, reopened
			if err := b.DeleteSession(ctx, root); err != nil {
				t.Fatalf("delete: %v", err)
			}
			for _, meta := range metas.Sessions {
				if got, _ := b.fileStore.GetSessionMeta(meta.ID); got != nil {
					t.Fatalf("retained %s", meta.ID)
				}
				if _, err := os.Stat(filepath.Join(b.fileStore.BaseDir(), meta.AppName, meta.UserID, meta.ID+".jsonl")); !os.IsNotExist(err) {
					t.Fatalf("retained transcript %s: %v", meta.ID, err)
				}
			}
		})
	}
}

func TestCodeSessionDeletionPreHandoffRejected(t *testing.T) {
	for _, mode := range []string{"foreign-user", "foreign-app-grandchild", "partial-delegation-keys", "emptied-handoff", "spoofed-parent-hint", "workspace"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			b := newFileStoreBackend(t, t.TempDir(), "owner")
			root := seedSession(t, b, "keep")
			user := store.SystemUserID
			if mode == "foreign-user" {
				user = "foreign"
			}
			var delta map[string]any
			switch mode {
			case "partial-delegation-keys":
				delta = map[string]any{"batch_id": "b", "task_id": "t"}
			case "emptied-handoff":
				delta = map[string]any{agent.DelegationHandoffStateKey: "{}"}
			case "spoofed-parent-hint":
				delta = map[string]any{persistentsession.StateKeyParentID: "somewhere-else"}
			}
			child := seedPreHandoffDelegate(t, b, root, user, "old delegate", delta)
			switch mode {
			case "foreign-app-grandchild":
				if _, err := b.fileStore.Create(ctx, &adksession.CreateRequest{AppName: "other", UserID: user, State: map[string]any{persistentsession.StateKeyParentID: child}}); err != nil {
					t.Fatal(err)
				}
			case "emptied-handoff":
				// Transcript wiped after the index recorded an identity.
				if err := os.WriteFile(filepath.Join(b.fileStore.BaseDir(), "astonish", user, child+".jsonl"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
				if err != nil {
					t.Fatal(err)
				}
				b.fileStore, b.sessionSvc = reopened, reopened
			case "workspace":
				if err := b.fileStore.Index().Update(child, func(m *persistentsession.SessionMeta) { m.WorkspaceDir = "/tmp/ws" }); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.DeleteSession(ctx, root); err == nil {
				t.Fatal("unproven tree accepted")
			}
			for _, id := range []string{root, child} {
				if got, _ := b.fileStore.GetSessionMeta(id); got == nil {
					t.Fatalf("deleted %s on rejection", id)
				}
			}
		})
	}
}

// The journal path (managed workspace) must record pre-handoff delegates and
// complete a retry after a partial index failure from a fresh process.
func TestCodeSessionDeletionPreHandoffDurableRetry(t *testing.T) {
	ctx := context.Background()
	dir := workspaceLaunchRepo(t)
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	b := newFileStoreBackend(t, t.TempDir(), w.owner)
	b.workspace, b.workingDir = w, dir
	root := seedSession(t, b, "retry")
	child := seedPreHandoffDelegate(t, b, root, store.SystemUserID, "old delegate", nil)
	nested := seedPreHandoffDelegate(t, b, child, store.SystemUserID, "nested", nil)
	injected := errors.New("partial index failure")
	b.sessionSvc = deletionFailureService{Service: b.fileStore, after: func(req *adksession.DeleteRequest) error {
		if req.SessionID == child {
			return injected
		}
		return nil
	}}
	if err := b.DeleteSession(ctx, root); !errors.Is(err, injected) {
		t.Fatalf("expected partial failure: %v", err)
	}
	reopened, err := persistentsession.NewFileStore(b.fileStore.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	freshW, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer freshW.close()
	fresh := &localAgentBackend{workspace: freshW, workingDir: dir, userID: freshW.owner, fileStore: reopened, sessionSvc: reopened}
	if err := fresh.DeleteSession(ctx, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fresh.deletionIntentPath(root)); !os.IsNotExist(err) {
		t.Fatalf("intent retained: %v", err)
	}
	for _, id := range []string{root, child, nested} {
		if got, _ := reopened.GetSessionMeta(id); got != nil {
			t.Fatalf("retained %s", id)
		}
	}
}
