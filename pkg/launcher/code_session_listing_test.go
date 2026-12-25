package launcher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/gitutil"
	"github.com/SAP/astonish/pkg/tui/backend"

	persistentsession "github.com/SAP/astonish/pkg/session"
	adksession "google.golang.org/adk/session"
)

// A FIFO has no writer: any attempt to open a transcript blocks. Reopening the
// store also rules out satisfying this check through an in-memory transcript.
func TestCodeSessionListingNeverOpensTranscripts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("FIFO regression requires Unix")
	}
	ctx := context.Background()
	dir := t.TempDir()
	store, err := persistentsession.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: "owner", SessionID: "root"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: "owner", SessionID: "tip", State: map[string]any{persistentsession.StateKeyParentID: root.Session.ID()}})
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	for _, id := range []string{"root", "tip"} {
		path := filepath.Join(dir, codeAppName, "owner", id+".jsonl")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
			t.Fatalf("mkfifo: %v %s", err, out)
		}
		paths = append(paths, path)
	}
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: workspaceLaunchRepo(t), Workspace: backend.WorkspaceIndependent})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	if err := w.manager.BindSession(ctx, w.project, w.record.ID, gitutil.SessionBinding{SessionID: "tip", AppName: codeAppName, UserID: "owner"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := persistentsession.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b := &localAgentBackend{fileStore: reopened, userID: "owner", workspace: w}
	done := make(chan error, 1)
	go func() { _, err := b.ListSessions(ctx); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		// Release blocked readers before failing, so the regression does not leave
		// background I/O behind when exercised against the old implementation.
		for _, path := range paths {
			go func(path string) {
				f, err := os.OpenFile(path, os.O_RDWR, 0600)
				if err == nil {
					f.Close()
				}
			}(path)
		}
		t.Fatal("/sessions opened a transcript; metadata listing must not read history")
	}
}

func TestCodeSessionListingMetadataDestinations(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	root := persistentsession.SessionMeta{ID: "root", AppName: codeAppName, UserID: "owner", Title: "root title", UpdatedAt: now, DelegationIdentityKnown: true}
	tip := root
	tip.ID = "tip"
	tip.ParentID = root.ID
	tip.Title = "tip title"
	tip.UpdatedAt = now.Add(time.Hour)
	delegate := tip
	delegate.ID = "delegate"
	delegate.DelegationIdentityHash = "different attempt"
	delegate.UpdatedAt = now.Add(3 * time.Hour)
	other := root
	other.ID = "other"
	other.Title = "other title"
	other.UpdatedAt = now.Add(30 * time.Minute)
	snapshot := &codeSessionListing{metas: map[string]persistentsession.SessionMeta{root.ID: root, tip.ID: tip, delegate.ID: delegate, other.ID: other}, roots: []persistentsession.SessionMeta{other, root}, records: []gitutil.WorkspaceRecord{{ID: "workspace", InvocationDir: "/private/checkout", State: gitutil.WorkspaceRetained, Sessions: []gitutil.SessionBinding{{SessionID: tip.ID, AppName: codeAppName, UserID: "owner"}}}}}
	b := &localAgentBackend{workspace: &codeWorkspaceContext{project: gitutil.ProjectIdentity{OriginalRoot: "/original"}}}
	rows := b.metadataSessionSummaries(snapshot)
	if len(rows) != 2 || rows[0].ID != root.ID || rows[0].Title != root.Title || rows[0].UpdatedAt != tip.UpdatedAt.Format("2006-01-02 15:04") || rows[0].WorkspaceID != "workspace" || rows[0].WorkspacePath != "/private/checkout" || !rows[0].WorkspaceRetained {
		t.Fatalf("wrong metadata listing: %+v", rows)
	}
	snapshot.records = append(snapshot.records, gitutil.WorkspaceRecord{ID: "duplicate", Sessions: []gitutil.SessionBinding{{SessionID: root.ID, AppName: codeAppName, UserID: "owner"}}})
	rows = b.metadataSessionSummaries(snapshot)
	if rows[0].WorkspaceID != "" || rows[0].WorkspaceMode != backend.WorkspaceCurrent {
		t.Fatalf("ambiguous destination chosen: %+v", rows)
	}
	snapshot.records[1].Sessions[0].UserID = "foreign"
	rows = b.metadataSessionSummaries(snapshot)
	if rows[0].WorkspaceID != "" {
		t.Fatalf("foreign exact duplicate ignored: %+v", rows)
	}
	tip.DelegationIdentityKnown = false
	snapshot.metas[tip.ID] = tip
	snapshot.records = snapshot.records[:1]
	rows = b.metadataSessionSummaries(snapshot)
	if rows[0].ID != other.ID || rows[1].WorkspaceID != "" {
		t.Fatalf("unknown legacy edge trusted: %+v", rows)
	}
}

func TestCodeSessionListingRegisteredOwnerScope(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	ctx := context.Background()
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	if _, err = w.owners(ctx, codeWorkspaceOwner{UserID: "registered", Directory: dir}); err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{w.owner, "registered", "unregistered"} {
		if _, err = store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: user, SessionID: user}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.Create(ctx, &adksession.CreateRequest{AppName: "astonish", UserID: w.owner, SessionID: "foreign-app"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := persistentsession.NewFileStore(store.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &localAgentBackend{workspace: w, fileStore: reopened, userID: w.owner}
	rows, err := b.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("wrong project scope: %+v", rows)
	}
	for _, row := range rows {
		if row.ID != w.owner && row.ID != "registered" {
			t.Fatalf("foreign row: %+v", row)
		}
	}
}

func BenchmarkCodeSessionListingManyBindings(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			snapshot := &codeSessionListing{metas: make(map[string]persistentsession.SessionMeta, size*2)}
			for i := 0; i < size; i++ {
				id := fmt.Sprintf("root-%d", i)
				root := persistentsession.SessionMeta{ID: id, AppName: codeAppName, UserID: "owner", DelegationIdentityKnown: true}
				tip := root
				tip.ID = id + "-tip"
				tip.ParentID = id
				snapshot.roots = append(snapshot.roots, root)
				snapshot.metas[id] = root
				snapshot.metas[tip.ID] = tip
				snapshot.records = append(snapshot.records, gitutil.WorkspaceRecord{ID: id, Sessions: []gitutil.SessionBinding{{SessionID: tip.ID, AppName: codeAppName, UserID: "owner"}}})
			}
			backend := &localAgentBackend{workspace: &codeWorkspaceContext{}}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if len(backend.metadataSessionSummaries(snapshot)) != size {
					b.Fatal("missing rows")
				}
			}
		})
	}
}
