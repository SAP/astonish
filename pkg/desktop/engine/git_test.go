package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}

// gitTestRepo returns a repo with one commit, a bare "origin" and an identity.
func gitTestRepo(t *testing.T) (repo, bare string) {
	t.Helper()
	repo, bare = t.TempDir(), t.TempDir()
	gitT(t, bare, "init", "-q", "--bare", "-b", "main")
	gitT(t, repo, "init", "-q", "-b", "main")
	gitT(t, repo, "config", "user.name", "Tester")
	gitT(t, repo, "config", "user.email", "tester@example.test")
	gitT(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "add", "README.md")
	gitT(t, repo, "commit", "-q", "-m", "init")
	gitT(t, repo, "remote", "add", "origin", bare)
	return repo, bare
}

func TestGitParsePorcelain(t *testing.T) {
	raw := "## main...origin/main [ahead 2, behind 1]\x00M  a.go\x00R  new.go\x00old.go\x00?? n.txt\x00 D gone\x00"
	header, ch := parsePorcelainZ(raw)
	if len(ch) != 4 || ch[1].Path != "new.go" || ch[1].OrigPath != "old.go" || ch[2].Index != "?" || ch[3].Worktree != "D" {
		t.Fatalf("changes = %+v", ch)
	}
	b, up, ahead, behind := parseBranchHeader(header)
	if b != "main" || up != "origin/main" || ahead != 2 || behind != 1 {
		t.Fatalf("header = %q %q %d %d", b, up, ahead, behind)
	}
	for h, want := range map[string]string{
		"No commits yet on main":      "main|",
		"feature":                     "feature|",
		"HEAD (no branch)":            "HEAD|",
		"dev...origin/dev [behind 3]": "dev|origin/dev",
		"x...origin/x [gone]":         "x|origin/x",
	} {
		b, up, _, _ := parseBranchHeader(h)
		if b+"|"+up != want {
			t.Errorf("parseBranchHeader(%q) = %s|%s, want %s", h, b, up, want)
		}
	}
}

func TestGitErrorMessage(t *testing.T) {
	for _, stderr := range []string{
		"fatal: Authentication failed for 'https://github.com/x/y.git/'",
		"fatal: could not read Username for 'https://github.com': terminal prompts disabled",
		"git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.",
		"Host key verification failed.",
	} {
		if got := gitErrorMessage(stderr, "", 128); got != gitAuthMessage {
			t.Errorf("auth stderr %q -> %q", stderr, got)
		}
	}
	if got := gitErrorMessage("error: pathspec 'x' did not match", "", 1); got != "error: pathspec 'x' did not match" {
		t.Fatalf("plain = %q", got)
	}
	long := strings.Repeat("e", 5000)
	if got := gitErrorMessage(long, "", 1); len(got) > gitErrTail+4 {
		t.Fatalf("not tailed: %d", len(got))
	}
}

func TestGitRunnerFlow(t *testing.T) {
	repo, bare := gitTestRepo(t)
	ctx := context.Background()
	g := newGitRunner(ctx, mustReal(t, repo))

	ch, err := g.changes(ctx)
	if err != nil || !ch.Repo || ch.Branch != "main" || len(ch.Changes) != 0 || ch.Head == "" {
		t.Fatalf("clean changes = %+v %v", ch, err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch, _ = g.changes(ctx)
	if len(ch.Changes) != 2 {
		t.Fatalf("changes = %+v", ch.Changes)
	}
	d, err := g.diff(ctx, "README.md", false)
	if err != nil || !strings.Contains(d, "+world") {
		t.Fatalf("tracked diff = %q %v", d, err)
	}
	d, err = g.diff(ctx, "new.txt", false)
	if err != nil || !strings.Contains(d, "+new") {
		t.Fatalf("untracked diff = %q %v", d, err)
	}
	if _, err := g.diff(ctx, "../x", false); err == nil {
		t.Fatal("diff outside root accepted")
	}

	if err := g.stage(ctx, []string{"new.txt"}, false); err != nil {
		t.Fatal(err)
	}
	d, _ = g.diff(ctx, "new.txt", true)
	if !strings.Contains(d, "+new") {
		t.Fatalf("staged diff = %q", d)
	}
	if err := g.unstage(ctx, []string{"new.txt"}, false); err != nil {
		t.Fatal(err)
	}
	if d, _ := g.diff(ctx, "new.txt", true); d != "" {
		t.Fatalf("still staged: %q", d)
	}
	if err := g.discard(ctx, []string{"README.md", "new.txt"}); err != nil {
		t.Fatal(err)
	}
	if ch, _ = g.changes(ctx); len(ch.Changes) != 0 {
		t.Fatalf("after discard = %+v", ch.Changes)
	}
	if _, err := os.Stat(filepath.Join(repo, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("untracked file not removed by discard")
	}

	if err := g.commit(ctx, "", false, false); err == nil || err.Error() != "Enter a commit message" {
		t.Fatalf("empty message err = %v", err)
	}
	if err := g.commit(ctx, "nothing", false, false); err == nil || err.Error() != "nothing to commit" {
		t.Fatalf("nothing err = %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Nothing staged: commit stages everything first.
	if err := g.commit(ctx, "Add feature", false, false); err != nil {
		t.Fatal(err)
	}
	log, err := g.log(ctx, 0)
	if err != nil || len(log) != 2 || log[0].Subject != "Add feature" || log[0].Author != "Tester" {
		t.Fatalf("log = %+v %v", log, err)
	}
	if err := g.commit(ctx, "Add feature (amended)", false, true); err != nil {
		t.Fatal(err)
	}
	log, _ = g.log(ctx, 10)
	if len(log) != 2 || log[0].Subject != "Add feature (amended)" {
		t.Fatalf("amended log = %+v", log)
	}
	show, err := g.show(ctx, log[0].Short)
	if err != nil || !strings.Contains(show, "Add feature (amended)") || !strings.Contains(show, "+f") {
		t.Fatalf("show = %q %v", show, err)
	}
	if _, err := g.show(ctx, "HEAD; rm -rf /"); err == nil {
		t.Fatal("invalid rev accepted")
	}

	// Publish without an upstream, then push again with it.
	msg, err := g.push(ctx)
	if err != nil || !strings.Contains(msg, "Published main") {
		t.Fatalf("publish = %q %v", msg, err)
	}
	if !strings.Contains(gitT(t, bare, "log", "--format=%s", "main"), "Add feature (amended)") {
		t.Fatal("bare remote lacks the commit")
	}
	ch, _ = g.changes(ctx)
	if ch.Upstream != "origin/main" || ch.Ahead != 0 {
		t.Fatalf("after publish = %+v", ch)
	}
	if err := os.WriteFile(filepath.Join(repo, "second.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := g.commit(ctx, "Second", true, false); err != nil {
		t.Fatal(err)
	}
	if ch, _ = g.changes(ctx); ch.Ahead != 1 {
		t.Fatalf("ahead = %+v", ch)
	}
	if msg, err := g.push(ctx); err != nil || !strings.Contains(msg, "Pushed main") {
		t.Fatalf("push = %q %v", msg, err)
	}

	// Another clone pushes; pull fast-forwards.
	other := t.TempDir()
	gitT(t, other, "clone", "-q", bare, ".")
	gitT(t, other, "-c", "user.name=O", "-c", "user.email=o@o", "commit", "-q", "--allow-empty", "-m", "From elsewhere")
	gitT(t, other, "push", "-q", "origin", "main")
	if msg, err := g.pull(ctx); err != nil || msg != "Pulled" {
		t.Fatalf("pull = %q %v", msg, err)
	}
	if log, _ = g.log(ctx, 1); log[0].Subject != "From elsewhere" {
		t.Fatalf("after pull = %+v", log)
	}
	if msg, _ := g.pull(ctx); msg != "Already up to date" {
		t.Fatalf("second pull = %q", msg)
	}

	if err := g.checkout(ctx, "feature/x", true); err != nil {
		t.Fatal(err)
	}
	br, err := g.branches(ctx)
	if err != nil || len(br) != 2 {
		t.Fatalf("branches = %+v %v", br, err)
	}
	for _, b := range br {
		if b.Name == "feature/x" && !b.Current {
			t.Fatal("new branch not current")
		}
		if b.Name == "main" && b.Upstream != "origin/main" {
			t.Fatalf("main upstream = %q", b.Upstream)
		}
	}
	for _, bad := range []string{"-x", "a..b", "a b", ""} {
		if err := g.checkout(ctx, bad, true); err == nil {
			t.Errorf("checkout %q accepted", bad)
		}
	}
	if err := g.checkout(ctx, "main", false); err != nil {
		t.Fatal(err)
	}
}

func TestGitNotARepo(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	g := newGitRunner(ctx, dir)
	ch, err := g.changes(ctx)
	if err != nil || ch.Repo || ch.Changes == nil {
		t.Fatalf("non-repo changes = %+v %v", ch, err)
	}
	if _, err := g.log(ctx, 0); err != errNotRepo {
		t.Fatalf("non-repo log err = %v", err)
	}
	if err := g.initRepo(ctx); err != nil {
		t.Fatal(err)
	}
	if ch, _ = g.changes(ctx); !ch.Repo {
		t.Fatal("init did not create a repository")
	}
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := g.stage(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	// Unstage before the first commit uses rm --cached.
	if err := g.unstage(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
}

func TestGitRoutes(t *testing.T) {
	repo, _ := gitTestRepo(t)
	store := &fakeStore{list: []SessionSummary{{ID: "s1", Title: "One", MessageCount: 1}}}
	e := startSessionEngine(t, sessionEngineOpts{store: store, repoDir: repo})
	if err := os.WriteFile(filepath.Join(repo, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var ch gitChanges
	resp := e.do(t, http.MethodGet, e.sessionURL("s1", "git/changes"), nil, auth())
	if err := json.NewDecoder(resp.Body).Decode(&ch); err != nil || len(ch.Changes) != 1 || ch.Changes[0].Path != "x.txt" {
		t.Fatalf("changes = %+v %v", ch, err)
	}
	resp = e.do(t, http.MethodGet, e.sessionURL("s1", "git/diff")+"?path=x.txt&staged=0", nil, auth())
	if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), "+x") || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("diff = %q", b)
	}
	post := func(op, body string) (int, string) {
		resp := e.do(t, http.MethodPost, e.sessionURL("s1", "git/"+op), strings.NewReader(body), auth("Content-Type", "application/json"))
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := post("stage", `{"paths":["x.txt"]}`); code != 200 || !strings.Contains(body, `"index":"A"`) {
		t.Fatalf("stage = %d %s", code, body)
	}
	if code, body := post("stage", `{"paths":["../../etc/passwd"]}`); code != 400 {
		t.Fatalf("stage outside = %d %s", code, body)
	}
	if code, body := post("commit", `{"message":""}`); code != 409 || !strings.Contains(body, "Enter a commit message") {
		t.Fatalf("empty commit = %d %s", code, body)
	}
	if code, body := post("commit", `{"message":"Route commit"}`); code != 200 || !strings.Contains(body, `"changes":[]`) {
		t.Fatalf("commit = %d %s", code, body)
	}
	resp = e.do(t, http.MethodGet, e.sessionURL("s1", "git/log"), nil, auth())
	var log []gitCommit
	if err := json.NewDecoder(resp.Body).Decode(&log); err != nil || len(log) == 0 || log[0].Subject != "Route commit" {
		t.Fatalf("log = %+v %v", log, err)
	}
	if code, body := post("push", ``); code != 200 || !strings.Contains(body, "Published main") {
		t.Fatalf("push = %d %s", code, body)
	}
	if code, body := post("pull", ``); code != 200 || !strings.Contains(body, `"message":"Already up to date"`) {
		t.Fatalf("pull = %d %s", code, body)
	}
	resp = e.do(t, http.MethodGet, e.sessionURL("s1", "git/branches"), nil, auth())
	if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), `"name":"main"`) {
		t.Fatalf("branches = %s", b)
	}
	if code, _ := post("checkout", `{"branch":"--force"}`); code != 400 {
		t.Fatalf("checkout bad = %d", code)
	}
	if resp := e.do(t, http.MethodGet, e.sessionURL("s1", "git/show")+"?rev=zz", nil, auth()); resp.StatusCode != 400 {
		t.Fatalf("show bad rev = %d", resp.StatusCode)
	}
	if resp := e.do(t, http.MethodGet, e.sessionURL("missing", "git/changes"), nil, auth()); resp.StatusCode != 404 {
		t.Fatalf("unknown session = %d", resp.StatusCode)
	}
}

func TestGitPushWithoutOrigin(t *testing.T) {
	repo, _ := gitTestRepo(t)
	gitT(t, repo, "remote", "remove", "origin")
	ctx := context.Background()
	if _, err := newGitRunner(ctx, repo).push(ctx); err == nil || err.Error() != "No remote named origin" {
		t.Fatalf("push without origin err = %v", err)
	}
}

// A git call whose helper processes keep the output pipes open (like ssh
// during push) returns soon after its timeout instead of hanging.
func TestGitRunTimeoutKillsHelpers(t *testing.T) {
	repo, _ := gitTestRepo(t)
	g := newGitRunner(context.Background(), repo)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	// An alias runs through a shell child of git that inherits the pipes.
	_, err := g.run(ctx, []string{"-c", "alias.hang=!sleep 30", "hang"})
	if err == nil {
		t.Fatal("hanging git call succeeded")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("git call returned after %v; helpers kept it alive past the timeout", d)
	}
}

// A session root below the work-tree top sees only its own changes, with
// paths relative to it, and stage/diff/commit address those same files.
func TestGitSubfolderRoot(t *testing.T) {
	repo, _ := gitTestRepo(t)
	sub := filepath.Join(repo, "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, c := range map[string]string{filepath.Join(sub, "in.txt"): "in\n", filepath.Join(repo, "out.txt"): "out\n"} {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	g := newGitRunner(ctx, mustReal(t, sub))
	ch, err := g.changes(ctx)
	if err != nil || len(ch.Changes) != 1 || ch.Changes[0].Path != "in.txt" {
		t.Fatalf("subfolder changes = %+v %v", ch.Changes, err)
	}
	if d, err := g.diff(ctx, "in.txt", false); err != nil || !strings.Contains(d, "+in") {
		t.Fatalf("subfolder diff = %q %v", d, err)
	}
	if err := g.stage(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := g.commit(ctx, "only the subfolder", false, false); err != nil {
		t.Fatal(err)
	}
	if out := gitT(t, repo, "status", "--porcelain"); !strings.Contains(out, "out.txt") {
		t.Fatalf("a change outside the session root was committed: %q", out)
	}
}

func TestGitLocksAreReleased(t *testing.T) {
	unlock := gitLock("/x")
	unlock()
	gitLocksMu.Lock()
	n := len(gitLocks)
	gitLocksMu.Unlock()
	if n != 0 {
		t.Fatalf("git locks left = %d", n)
	}
}
