package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

func requireHostGit(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	return git
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// makeBundle creates a local repo with one commit on main and bundles it.
func makeBundle(t *testing.T) (bundle, sha string) {
	t.Helper()
	dir := t.TempDir()
	runGitT(t, dir, "init", "-q")
	runGitT(t, dir, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "add", "-A")
	runGitT(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "first")
	sha = runGitT(t, dir, "rev-parse", "HEAD")
	bundle = filepath.Join(t.TempDir(), "x.bundle")
	runGitT(t, dir, "bundle", "create", bundle, "HEAD", "main")
	return bundle, sha
}

func makeBareRemote(t *testing.T) (bareDir, url string) {
	t.Helper()
	bareDir = filepath.Join(t.TempDir(), "remote.git")
	runGitT(t, filepath.Dir(bareDir), "init", "-q", "--bare", bareDir)
	return bareDir, "file://" + bareDir
}

func TestCodeHostPushToFileRemote(t *testing.T) {
	requireHostGit(t)
	bundle, sha := makeBundle(t)
	bare, url := makeBareRemote(t)
	if err := codeHostPush(context.Background(), bundle, url, "main", "", false); err != nil {
		t.Fatalf("push: %v", err)
	}
	log := runGitT(t, bare, "--git-dir", bare, "log", "--format=%H %s", "main")
	if !strings.Contains(log, sha) || !strings.Contains(log, "first") {
		t.Fatalf("remote main log = %q, want commit %s", log, sha)
	}
	// A second push with force must succeed too.
	if err := codeHostPush(context.Background(), bundle, url, "main", "", true); err != nil {
		t.Fatalf("force push: %v", err)
	}
}

func TestCodeHostPushTokenNotInConfigOrErrors(t *testing.T) {
	requireHostGit(t)
	const token = "tok-secret-123"
	bundle, _ := makeBundle(t)

	err := codeHostPush(context.Background(), bundle, "http://127.0.0.1:1/x.git", "main", token, false)
	if err == nil {
		t.Fatal("expected push to unreachable remote to fail")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaks token: %v", err)
	}

	bare, url := makeBareRemote(t)
	if err := codeHostPush(context.Background(), bundle, url, "main", token, false); err != nil {
		t.Fatalf("push: %v", err)
	}
	cfg, rerr := os.ReadFile(filepath.Join(bare, "config"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if strings.Contains(string(cfg), token) {
		t.Fatalf("remote config contains token:\n%s", cfg)
	}
	// Errors from a bad local bundle must also be scrubbed.
	err = codeHostPush(context.Background(), filepath.Join(t.TempDir(), token+".bundle"), url, "main", token, false)
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected scrubbed error, got %v", err)
	}
}

func TestCodeHostFetchBundle(t *testing.T) {
	requireHostGit(t)
	bundle, sha := makeBundle(t)
	_, url := makeBareRemote(t)
	if err := codeHostPush(context.Background(), bundle, url, "main", "", false); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	out, gotSHA, err := codeHostFetchBundle(context.Background(), url, "main", "tok-secret-123")
	if err != nil {
		t.Fatalf("fetch bundle: %v", err)
	}
	defer os.Remove(out)
	if gotSHA != sha {
		t.Fatalf("sha = %s, want %s", gotSHA, sha)
	}
	check := t.TempDir()
	runGitT(t, check, "init", "-q")
	verify := runGitT(t, check, "bundle", "verify", out)
	if !strings.Contains(verify, "okay") && !strings.Contains(verify, sha) {
		t.Fatalf("bundle verify output = %q", verify)
	}
	heads := runGitT(t, check, "bundle", "list-heads", out)
	if !strings.Contains(heads, sha) || !strings.Contains(heads, "refs/heads/main") {
		t.Fatalf("bundle heads = %q", heads)
	}
	// The env builder `git clone`s the bundle: it must check the branch out.
	cloned := filepath.Join(t.TempDir(), "c")
	if o, err := exec.Command("git", "clone", "-q", out, cloned).CombinedOutput(); err != nil {
		t.Fatalf("clone bundle: %v %s", err, o)
	}
	if got := strings.TrimSpace(runGitT(t, cloned, "rev-parse", "HEAD")); got != sha {
		t.Fatalf("cloned HEAD = %q, want %s (bundle without HEAD checks out nothing)", got, sha)
	}

	if _, _, err := codeHostFetchBundle(context.Background(), url, "nope", ""); err == nil {
		t.Fatal("expected error for missing branch")
	}
}

// fakeGitBackend runs container Exec commands on the host (so the real
// commit script is exercised) and serves PullFile from the host fs.
type fakeGitBackend struct {
	sandbox.Backend
	execs      []sandbox.ExecSpec
	forceExit  int
	pulledPath string
}

func (f *fakeGitBackend) Exec(ctx context.Context, sessionID string, opts sandbox.ExecSpec) (*sandbox.ExecResult, error) {
	f.execs = append(f.execs, opts)
	if f.forceExit != 0 {
		return &sandbox.ExecResult{ExitCode: f.forceExit, Stderr: []byte(".env\nASTONISH_ENV_TRACKED")}, nil
	}
	cmd := exec.CommandContext(ctx, opts.Command[0], opts.Command[1:]...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+os.TempDir())
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return nil, err
		}
		code = ee.ExitCode()
	}
	return &sandbox.ExecResult{ExitCode: code, Stdout: so.Bytes(), Stderr: se.Bytes()}, nil
}

func (f *fakeGitBackend) PullFile(ctx context.Context, sessionID, path string) (io.ReadCloser, error) {
	f.pulledPath = path
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func assertNoTokenInExecs(t *testing.T, execs []sandbox.ExecSpec) {
	t.Helper()
	for _, e := range execs {
		if len(e.Env) != 0 {
			t.Fatalf("container exec must not receive env, got %v", e.Env)
		}
		joined := strings.Join(e.Command, " ")
		for _, bad := range []string{"tok-", "ghp_", "gho_", "x-access-token", "ASTONISH_GIT_PASSWORD", "GIT_ASKPASS"} {
			if strings.Contains(joined, bad) {
				t.Fatalf("container exec contains credential-like %q: %s", bad, joined)
			}
		}
	}
}

func TestCodeCommitAndBundleRefusesEnvFile(t *testing.T) {
	requireHostGit(t)
	ws := t.TempDir()
	// A user .gitignore that does not exclude .env.
	os.WriteFile(filepath.Join(ws, ".gitignore"), []byte("node_modules/\n"), 0o644)
	os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET=1\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "app.js"), []byte("x\n"), 0o644)

	fb := &fakeGitBackend{}
	_, _, err := codeCommitAndBundle(context.Background(), fb, "s1", ws, "A", "a@example.com", "publish")
	if err == nil || err.Error() != "refusing to publish: .env files would be committed" {
		t.Fatalf("err = %v, want env refusal", err)
	}
	assertNoTokenInExecs(t, fb.execs)

	// Scripted exit code 3 maps to the same refusal.
	fb2 := &fakeGitBackend{forceExit: 3}
	_, _, err = codeCommitAndBundle(context.Background(), fb2, "s1", ws, "A", "a@example.com", "publish")
	if err == nil || !strings.Contains(err.Error(), "refusing to publish") {
		t.Fatalf("err = %v, want env refusal", err)
	}
	fb3 := &fakeGitBackend{forceExit: 1}
	_, _, err = codeCommitAndBundle(context.Background(), fb3, "s1", ws, "A", "a@example.com", "publish")
	if err == nil || strings.Contains(err.Error(), "refusing") {
		t.Fatalf("err = %v, want generic failure", err)
	}
}

func TestCodeCommitAndBundleHappyPath(t *testing.T) {
	requireHostGit(t)
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "index.html"), []byte("hello-published\n"), 0o644)
	os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET=1\n"), 0o644) // ignored by default .gitignore
	os.WriteFile(filepath.Join(ws, ".env.example"), []byte("SECRET=\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, "node_modules", "x"), 0o755)
	os.WriteFile(filepath.Join(ws, "node_modules", "x", "i.js"), []byte("x"), 0o644)

	fb := &fakeGitBackend{}
	bundle, sha, err := codeCommitAndBundle(context.Background(), fb, "s1", ws, "A", "a@example.com", "publish it")
	if err != nil {
		t.Fatalf("commit and bundle: %v", err)
	}
	defer os.Remove(bundle)
	if len(sha) != 40 {
		t.Fatalf("sha = %q", sha)
	}
	if fb.pulledPath != codePublishBundlePath {
		t.Fatalf("pulled %q", fb.pulledPath)
	}
	if _, err := os.Stat(codePublishBundlePath); !os.IsNotExist(err) {
		t.Fatalf("container bundle not removed: %v", err)
	}
	assertNoTokenInExecs(t, fb.execs)

	bare, url := makeBareRemote(t)
	if err := codeHostPush(context.Background(), bundle, url, "main", "", false); err != nil {
		t.Fatalf("push: %v", err)
	}
	files := runGitT(t, bare, "--git-dir", bare, "ls-tree", "-r", "--name-only", "main")
	for _, want := range []string{"index.html", ".gitignore", ".env.example"} {
		if !strings.Contains(files, want) {
			t.Fatalf("tree missing %s: %q", want, files)
		}
	}
	for _, bad := range []string{"node_modules", "\n.env\n"} {
		if strings.Contains("\n"+files+"\n", bad) {
			t.Fatalf("tree contains %q: %q", bad, files)
		}
	}
	if got := runGitT(t, bare, "--git-dir", bare, "rev-parse", "main"); got != sha {
		t.Fatalf("remote main = %s, want %s", got, sha)
	}
}

func TestCodeBundleFilesListsAndReads(t *testing.T) {
	requireHostGit(t)
	dir := t.TempDir()
	runGitT(t, dir, "init", "-q")
	runGitT(t, dir, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := os.MkdirAll(filepath.Join(dir, ".astonish"), 0o755); err != nil {
		t.Fatal(err)
	}
	recipe := "version: 1\ninstall:\n  - npm ci\n"
	big := strings.Repeat("x", (1<<20)+100)
	for p, body := range map[string]string{".astonish/env.yaml": recipe, "package-lock.json": "{}", "big.txt": big} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitT(t, dir, "add", "-A")
	runGitT(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "first")
	// An uncommitted file must not appear: codify reads the commit only.
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(t.TempDir(), "x.bundle")
	runGitT(t, dir, "bundle", "create", bundle, "HEAD", "main")

	files, read, cleanup, err := codeBundleFiles(context.Background(), bundle)
	if err != nil {
		t.Fatalf("codeBundleFiles: %v", err)
	}
	if !files[".astonish/env.yaml"] || !files["package-lock.json"] || files["untracked.txt"] || files[".astonish"] {
		t.Fatalf("files = %v", files)
	}
	b, err := read(".astonish/env.yaml")
	if err != nil || string(b) != recipe {
		t.Fatalf("read env.yaml = %q, %v", b, err)
	}
	if b, err := read("big.txt"); err != nil || len(b) != 1<<20 {
		t.Fatalf("big read = %d bytes, %v", len(b), err)
	}
	if _, err := read("missing.txt"); err == nil {
		t.Fatal("reading a missing path must fail")
	}
	cleanup()
	if _, _, _, err := codeBundleFiles(context.Background(), filepath.Join(t.TempDir(), "nope.bundle")); err == nil {
		t.Fatal("missing bundle must fail")
	}
}

// codeGitStrict turns the test-only http / file allowances off for one test
// (production defaults).
func codeGitStrict(t *testing.T) {
	t.Helper()
	savedHTTP, savedFile := codeGitAllowHTTP, codeGitAllowFile
	codeGitAllowHTTP, codeGitAllowFile = false, false
	t.Cleanup(func() { codeGitAllowHTTP, codeGitAllowFile = savedHTTP, savedFile })
}

func codeEnvValue(env []string, key string) (string, bool) {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

func TestCodeHostGitEnvRestrictsProtocols(t *testing.T) {
	requireHostGit(t)
	codeGitStrict(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "ext:file:ssh")
	g, cleanup, err := newCodeHostGitEnv("tok")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if v, _ := codeEnvValue(g.env, "GIT_ALLOW_PROTOCOL"); v != "https" {
		t.Fatalf("GIT_ALLOW_PROTOCOL = %q, want https", v)
	}
	n := 0
	for _, kv := range g.env {
		if strings.HasPrefix(kv, "GIT_ALLOW_PROTOCOL=") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("outer GIT_ALLOW_PROTOCOL leaked: %d entries", n)
	}
	if k, _ := codeEnvValue(g.env, "GIT_CONFIG_KEY_0"); k != "protocol.file.allow" {
		t.Fatalf("GIT_CONFIG_KEY_0 = %q", k)
	}
	if v, _ := codeEnvValue(g.env, "GIT_CONFIG_VALUE_0"); v != "never" {
		t.Fatalf("protocol.file.allow = %q, want never", v)
	}
	if c, _ := codeEnvValue(g.env, "GIT_CONFIG_COUNT"); c != "1" {
		t.Fatalf("GIT_CONFIG_COUNT = %q", c)
	}

	// Real git honours it: file remotes and ext:: are refused, while the
	// daemon's own bundle still clones (local bundle env).
	bundle, _ := makeBundle(t)
	_, url := makeBareRemote(t)
	if err := codeHostPush(context.Background(), bundle, url, "main", "", false); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("push to file remote = %v, want transport not allowed", err)
	}
	marker := filepath.Join(t.TempDir(), "pwned")
	if _, err := codeHostRemoteHead(context.Background(), "ext::sh -c touch% "+marker, "main", ""); err == nil {
		t.Fatal("ext:: remote accepted")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("ext:: transport ran a command")
	}
	if _, _, err := codeHostFetchBundle(context.Background(), url, "main", ""); err == nil {
		t.Fatal("fetch from file remote accepted")
	}
	files, _, done, err := codeBundleFiles(context.Background(), bundle)
	if err != nil || !files["index.html"] {
		t.Fatalf("local bundle read = %v %v", files, err)
	}
	done()

	// With the test-only allowances on, http and file are added.
	codeGitAllowHTTP, codeGitAllowFile = true, true
	g2, cleanup2, err := newCodeHostGitEnv("")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if v, _ := codeEnvValue(g2.env, "GIT_ALLOW_PROTOCOL"); v != "https:http:file" {
		t.Fatalf("allowed GIT_ALLOW_PROTOCOL = %q", v)
	}
	if v, _ := codeEnvValue(g2.env, "GIT_CONFIG_VALUE_0"); v != "always" {
		t.Fatalf("allowed protocol.file.allow = %q", v)
	}
}
