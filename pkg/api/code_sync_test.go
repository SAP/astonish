package api

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// hostGitBackend runs container commands on the host so the real git logic
// of code_sync.go is exercised end to end. Container /tmp paths map to a
// private temp dir.
type hostGitBackend struct {
	sandbox.Backend
	tmp string
}

func (b hostGitBackend) mapPath(s string) string {
	return strings.ReplaceAll(s, "/tmp/astonish-", b.tmp+"/astonish-")
}

func (b hostGitBackend) Exec(ctx context.Context, _ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
	args := append([]string(nil), spec.Command...)
	args[len(args)-1] = b.mapPath(args[len(args)-1])
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+b.tmp, "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code, err = ee.ExitCode(), nil
	}
	return &sandbox.ExecResult{Stdout: out.Bytes(), Stderr: errb.Bytes(), ExitCode: code}, err
}

func (b hostGitBackend) PushFile(_ context.Context, _, path string, r io.Reader, mode os.FileMode) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return os.WriteFile(b.mapPath(path), data, mode)
}

func (b hostGitBackend) PullFile(_ context.Context, _, path string) (io.ReadCloser, error) {
	return os.Open(b.mapPath(path))
}

type codeSyncFixture struct {
	t      *testing.T
	target codeSyncTarget
	bare   string
	ws     string
}

func newCodeSyncFixture(t *testing.T) *codeSyncFixture {
	t.Helper()
	requireHostGit(t)
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	ws := filepath.Join(root, "ws")
	runGitT(t, root, "init", "-q", "--bare", "-b", "main", bare)
	runGitT(t, root, "init", "-q", "-b", "main", ws)
	runGitT(t, ws, "config", "user.email", "t@example.com")
	runGitT(t, ws, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(ws, "app.css"), []byte("body{color:purple}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, ws, "add", "-A")
	runGitT(t, ws, "commit", "-q", "-m", "initial")
	runGitT(t, ws, "push", "-q", bare, "main")
	tmp := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &store.CodeProject{CloneURL: "file://" + bare, RepoURL: "https://github.com/o/r", DefaultBranch: "main"}
	return &codeSyncFixture{t: t, bare: bare, ws: ws, target: codeSyncTarget{backend: hostGitBackend{tmp: tmp}, ws: ws, sessionID: "s1", project: p}}
}

func (f *codeSyncFixture) remoteHead() string {
	return strings.TrimSpace(runGitT(f.t, f.ws, "--git-dir", f.bare, "rev-parse", "main"))
}

func TestCodeSyncLinkSetsOriginAndHook(t *testing.T) {
	f := newCodeSyncFixture(t)
	if err := f.target.link(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGitT(t, f.ws, "remote", "get-url", "origin")); got != "file://"+f.bare {
		t.Fatalf("origin = %q", got)
	}
	hook, err := os.ReadFile(filepath.Join(f.ws, ".git/hooks/pre-push"))
	if err != nil || !strings.Contains(string(hook), "Push button") {
		t.Fatalf("pre-push hook missing: %v", err)
	}
	// A raw terminal push to origin is refused with the hint, not a credential prompt.
	cmd := exec.Command("git", "push", "origin", "main")
	cmd.Dir = f.ws
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Push button") {
		t.Fatalf("raw push not refused with hint: %v %s", err, out)
	}
	// HTTPS remotes ask for credentials before pre-push runs: the helper
	// must answer with the hint and stop git instead of prompting.
	cmd = exec.Command("git", "credential", "fill")
	cmd.Dir = f.ws
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=o/r.git\n\n")
	out, err = cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Push / Pull in the session header") {
		t.Fatalf("credential helper did not stop git with the hint: %v %s", err, out)
	}
	if err := f.target.link(context.Background()); err != nil { // idempotent
		t.Fatal(err)
	}
	if helpers := strings.Fields(runGitT(t, f.ws, "config", "--get-all", "credential.helper")); len(helpers) != 1 {
		t.Fatalf("credential helpers after relink = %q", helpers)
	}
}

func TestCodeSyncTerminalCommitPushedByButtonAndVisibleInTerminal(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	if err := f.target.link(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.target.fetch(ctx, "main", false); err != nil {
		t.Fatal(err)
	}
	// "Terminal": the user commits; the shared status shows it ahead by one.
	if err := os.WriteFile(filepath.Join(f.ws, "app.css"), []byte("body{color:blue}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, f.ws, "commit", "-q", "-am", "blue")
	st, err := f.target.status(ctx)
	if err != nil || st.Ahead != 1 || st.Behind != 0 || !st.Tracking || st.Branch != "main" {
		t.Fatalf("status before push = %+v %v", st, err)
	}
	// "Push button": pushes through the daemon, then the terminal sees it in sync.
	if _, err := f.target.push(ctx, ""); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runGitT(t, f.ws, "rev-parse", "HEAD"))
	if f.remoteHead() != head {
		t.Fatalf("remote main = %s, want %s", f.remoteHead(), head)
	}
	if got := strings.TrimSpace(runGitT(t, f.ws, "rev-parse", "origin/main")); got != head {
		t.Fatalf("terminal origin/main = %s, want %s", got, head)
	}
	if st, _ = f.target.status(ctx); st.Ahead != 0 || st.Behind != 0 {
		t.Fatalf("status after push = %+v", st)
	}
}

func TestCodeSyncPushCommitsDirtyTreeAndRefusesEnv(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	_ = f.target.link(ctx)
	if err := os.WriteFile(filepath.Join(f.ws, "new.js"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.target.push(ctx, "add new.js"); err != nil {
		t.Fatal(err)
	}
	if msg := strings.TrimSpace(runGitT(t, f.ws, "--git-dir", f.bare, "log", "-1", "--format=%s", "main")); msg != "add new.js" {
		t.Fatalf("remote head message = %q", msg)
	}
	if err := os.WriteFile(filepath.Join(f.ws, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.target.push(ctx, "oops"); err == nil || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("push with .env = %v, want refusal", err)
	}
}

func TestCodeSyncPullFastForwardsAndReportsDivergence(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	_ = f.target.link(ctx)
	// Someone else pushes to GitHub.
	other := filepath.Join(t.TempDir(), "other")
	runGitT(t, filepath.Dir(other), "clone", "-q", f.bare, other)
	runGitT(t, other, "-c", "user.email=o@example.com", "-c", "user.name=o", "commit", "-q", "--allow-empty", "-m", "remote change")
	runGitT(t, other, "push", "-q", "origin", "main")
	if err := f.target.fetch(ctx, "main", true); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGitT(t, f.ws, "log", "-1", "--format=%s")); got != "remote change" {
		t.Fatalf("pull did not fast-forward: %q", got)
	}
	// Diverge: local and remote both commit; pull reports it, push is refused.
	runGitT(t, f.ws, "commit", "-q", "--allow-empty", "-m", "local")
	runGitT(t, other, "-c", "user.email=o@example.com", "-c", "user.name=o", "commit", "-q", "--allow-empty", "-m", "remote 2")
	runGitT(t, other, "push", "-q", "origin", "main")
	if _, err := f.target.push(ctx, ""); err == nil || !strings.Contains(err.Error(), "pull first") {
		t.Fatalf("diverged push = %v, want pull-first", err)
	}
	if err := f.target.fetch(ctx, "main", true); err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("diverged pull = %v, want diverged", err)
	}
	st, _ := f.target.status(ctx)
	if st.Ahead != 1 || st.Behind != 1 {
		t.Fatalf("diverged status = %+v", st)
	}
}

func TestCodeGitAgentSyncRequiresPublishedProject(t *testing.T) {
	s := &CodeGitAgentSync{target: codeSyncTarget{}}
	if _, err := s.Push(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "Publish to GitHub") {
		t.Fatalf("unpublished push = %v", err)
	}
}
