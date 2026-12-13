package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/pathscope"
	"github.com/SAP/astonish/pkg/tui/backend"
)

func reintegrationGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

// reintegrationBackend opens a real managed workspace the way a Code process
// launched with --workspace independent does (record + writer lease).
func reintegrationBackend(t *testing.T) (*localAgentBackend, string) {
	t.Helper()
	dir := workspaceLaunchRepo(t)
	w, err := resolveCodeWorkspace(context.Background(), &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.close)
	b := &localAgentBackend{workspace: w, workingDir: w.record.InvocationDir, title: "Add greeting feature"}
	return b, dir
}

func TestCodeReintegrationAdapterSquash(t *testing.T) {
	ctx := context.Background()
	b, dir := reintegrationBackend(t)
	lazy := &lazyCodeBackend{inner: b}
	before := reintegrationGit(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(b.workspace.record.Root, "greeting.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := lazy.PrepareReintegration(ctx)
	if err != nil || st.Phase != backend.ReintegrateReady || st.OriginalRoot != b.workspace.project.OriginalRoot {
		t.Fatalf("prepare %+v %v", st, err)
	}
	done, err := lazy.FinishReintegration(ctx, false, st.SourceTip)
	if err != nil || done.Phase != backend.ReintegrateDone {
		t.Fatalf("finish %+v %v", done, err)
	}
	// No LLM is configured: the session title is the fallback subject.
	if done.Subject != "Add greeting feature" || reintegrationGit(t, dir, "log", "-1", "--format=%s") != "Add greeting feature" {
		t.Fatalf("subject %q", done.Subject)
	}
	if reintegrationGit(t, dir, "rev-list", "--count", before+"..HEAD") != "1" {
		t.Fatal("expected one squash commit")
	}
}

func TestCodeReintegrationRequiresOwnedWorkspace(t *testing.T) {
	ctx := context.Background()
	dir := workspaceLaunchRepo(t)
	w, err := resolveCodeWorkspace(ctx, &CodeConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	for _, b := range []backend.CodeReintegrationBackend{&localAgentBackend{}, &localAgentBackend{workspace: w}} {
		if _, err := b.PrepareReintegration(ctx); err == nil || !strings.Contains(err.Error(), "owns a workspace") {
			t.Fatal("reintegration allowed without an owned workspace", err)
		}
	}
	if _, err := (&lazyCodeBackend{}).PrepareReintegration(ctx); err == nil {
		t.Fatal("unopened lazy backend accepted")
	}
}

func TestCodeReintegrationNeedsStashStatus(t *testing.T) {
	ctx := context.Background()
	b, dir := reintegrationBackend(t)
	if err := os.WriteFile(filepath.Join(b.workspace.record.Root, "greeting.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "user-edit.txt"), []byte("mine\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := b.PrepareReintegration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.FinishReintegration(ctx, false, st.SourceTip)
	if err != nil || !got.NeedsStash || len(got.TargetDirty) != 1 || got.SourceTip != st.SourceTip {
		t.Fatalf("needs-stash status %+v %v", got, err)
	}
	if reintegrationGit(t, dir, "stash", "list") != "" {
		t.Fatal("stashed without permission")
	}
	done, err := b.FinishReintegration(ctx, true, st.SourceTip)
	if err != nil || done.Phase != backend.ReintegrateDone {
		t.Fatalf("allowed stash %+v %v", done, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "user-edit.txt")); err != nil || string(data) != "mine\n" {
		t.Fatal("uncommitted work lost", err)
	}
}

func TestCodeTurnExtraAllowedDirsIsTurnScoped(t *testing.T) {
	t.Cleanup(pathscope.OverrideAlwaysAllowedDirsForTest(nil))
	root := t.TempDir()
	outside := t.TempDir()
	p := agent.NewSessionAuthPolicy(root)
	probe := filepath.Join(outside, ".astonish-turn-grant-probe")
	if p.PathAllowed(filepath.Join(outside, "a.txt")) {
		t.Fatal("outside allowed before grant")
	}
	p.GrantPathForSession(probe)
	if !p.PathAllowed(filepath.Join(outside, "a.txt")) {
		t.Fatal("turn grant ineffective")
	}
	p.RevokePathForSession(probe)
	if p.PathAllowed(filepath.Join(outside, "a.txt")) {
		t.Fatal("turn grant outlived revocation")
	}
}
