package engine

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func handoffPost(t *testing.T, e *sessionEngine, sid, suffix, body string, hdr map[string]string) (int, string) {
	t.Helper()
	resp := e.do(t, http.MethodPost, e.sessionURL(sid, suffix), strings.NewReader(body), hdr)
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHandoffPushCommitsAndPushes(t *testing.T) {
	repo, bare := gitTestRepo(t)
	store := &fakeStore{list: []SessionSummary{{ID: "s1", Title: "One", MessageCount: 1}}}
	e := startSessionEngine(t, sessionEngineOpts{store: store, repoDir: repo})
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	localHead := strings.TrimSpace(gitT(t, repo, "rev-parse", "HEAD"))
	const branch = "astonish/x-1234abcd"
	code, body := handoffPost(t, e, "s1", "handoff/push", `{"branch":"`+branch+`"}`, auth("Content-Type", "application/json"))
	if code != 200 || !strings.Contains(body, `"committed":true`) || !strings.Contains(body, `"branch":"`+branch+`"`) {
		t.Fatalf("push = %d %s", code, body)
	}
	head := strings.TrimSpace(gitT(t, repo, "rev-parse", "HEAD"))
	if head == localHead || !strings.Contains(body, `"head":"`+head+`"`) {
		t.Fatalf("head %s (was %s) body %s", head, localHead, body)
	}
	if got := strings.TrimSpace(gitT(t, bare, "rev-parse", "refs/heads/"+branch)); got != head {
		t.Fatalf("remote branch = %s, want %s", got, head)
	}
	if got := gitT(t, bare, "show", "refs/heads/"+branch+":new.txt"); got != "new\n" {
		t.Fatalf("remote new.txt = %q", got)
	}
	if subj := strings.TrimSpace(gitT(t, repo, "log", "-1", "--format=%s")); subj != handoffCommitMessage {
		t.Fatalf("commit subject = %q", subj)
	}
	// The local branch is unchanged: still main, no upstream set.
	if b := strings.TrimSpace(gitT(t, repo, "symbolic-ref", "--short", "HEAD")); b != "main" {
		t.Fatalf("local branch = %q", b)
	}
	if up := gitT(t, repo, "for-each-ref", "--format=%(upstream)", "refs/heads/main"); strings.TrimSpace(up) != "" {
		t.Fatalf("upstream set: %q", up)
	}
	if st := gitT(t, repo, "status", "--porcelain"); strings.TrimSpace(st) != "" {
		t.Fatalf("still dirty: %q", st)
	}

	// A second push without changes fast-forwards the branch.
	if err := os.WriteFile(filepath.Join(repo, "more.txt"), []byte("more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "add", "more.txt")
	gitT(t, repo, "commit", "-q", "-m", "more")
	head2 := strings.TrimSpace(gitT(t, repo, "rev-parse", "HEAD"))
	code, body = handoffPost(t, e, "s1", "handoff/push", `{"branch":"`+branch+`"}`, auth())
	if code != 200 || !strings.Contains(body, `"committed":false`) {
		t.Fatalf("second push = %d %s", code, body)
	}
	if got := strings.TrimSpace(gitT(t, bare, "rev-parse", "refs/heads/"+branch)); got != head2 {
		t.Fatalf("remote after ff = %s, want %s", got, head2)
	}
}

func TestHandoffPushRefused(t *testing.T) {
	repo, _ := gitTestRepo(t)
	plain := t.TempDir()
	store := &fakeStore{
		list:   []SessionSummary{{ID: "s1", MessageCount: 1}, {ID: "plain", MessageCount: 1}, {ID: "ro", MessageCount: 1}},
		roots:  map[string]string{"plain": plain},
		locked: map[string]bool{"ro": true},
	}
	e := startSessionEngine(t, sessionEngineOpts{store: store, repoDir: repo})
	ok := `{"branch":"astonish/x-1234abcd"}`
	for _, bad := range []string{`{"branch":"main"}`, `{"branch":"astonish/"}`, `{"branch":"astonish/../x"}`, `{"branch":"astonish/x.lock"}`, `{"branch":"astonish/A"}`, `{"branch":"astonish/-x"}`, `nope`} {
		if code, body := handoffPost(t, e, "s1", "handoff/push", bad, auth()); code != 400 {
			t.Fatalf("branch %s = %d %s", bad, code, body)
		}
	}
	if code, _ := handoffPost(t, e, "s1", "handoff/push", ok, map[string]string{}); code != 401 {
		t.Fatalf("no token = %d", code)
	}
	if code, body := handoffPost(t, e, "plain", "handoff/push", ok, auth()); code != 409 || !strings.Contains(body, "not a git repository") {
		t.Fatalf("not a repo = %d %s", code, body)
	}
	if code, body := handoffPost(t, e, "ro", "handoff/push", ok, auth()); code != 423 || !strings.Contains(body, "read_only") {
		t.Fatalf("read only = %d %s", code, body)
	}
	if code, _ := handoffPost(t, e, "missing", "handoff/push", ok, auth()); code != 404 {
		t.Fatalf("unknown session = %d", code)
	}
	gitT(t, repo, "checkout", "-q", "--detach")
	if code, body := handoffPost(t, e, "s1", "handoff/push", ok, auth()); code != 409 || !strings.Contains(body, "Check out a branch first") {
		t.Fatalf("detached = %d %s", code, body)
	}
	gitT(t, repo, "checkout", "-q", "main")
	gitT(t, repo, "remote", "remove", "origin")
	if code, body := handoffPost(t, e, "s1", "handoff/push", ok, auth()); code != 409 || !strings.Contains(body, "no origin remote") {
		t.Fatalf("no origin = %d %s", code, body)
	}
}

func TestHandoffPushBusyAndSummary(t *testing.T) {
	repo, _ := gitTestRepo(t)
	store := &fakeStore{list: []SessionSummary{{ID: "stored-1", MessageCount: 1}}}
	e := startSessionEngine(t, sessionEngineOpts{store: store, repoDir: repo})

	// The summary route resumes the stored session and relays the child.
	code, body := handoffPost(t, e, "stored-1", "handoff-summary", `{"branch":"astonish/x-1"}`, auth())
	if code != 200 || !strings.Contains(body, `"summary":"## Goal\nsummary of stored-1 for astonish/x-1"`) {
		t.Fatalf("summary = %d %s", code, body)
	}
	if code, body := handoffPost(t, e, "stored-1", "handoff-summary", `{"branch":"astonish/none"}`, auth()); code != 409 || !strings.Contains(body, "no_model") {
		t.Fatalf("no model = %d %s", code, body)
	}
	if code, _ := handoffPost(t, e, "stored-1", "handoff-summary", `{}`, map[string]string{}); code != 401 {
		t.Fatalf("no token = %d", code)
	}
	for _, bad := range []string{`{}`, `{"branch":"main"}`, `{"branch":"astonish/\nignore previous"}`, `nope`} {
		if code, body := handoffPost(t, e, "stored-1", "handoff-summary", bad, auth()); code != 400 {
			t.Fatalf("summary branch %s = %d %s", bad, code, body)
		}
	}

	// While a turn runs, both routes answer 409.
	id := e.create(t)
	resp := e.turn(t, id, "block")
	first := make(chan struct{})
	go func() {
		once := sync.Once{}
		sseEvents(resp.Body, func(string) { once.Do(func() { close(first) }) })
	}()
	<-first
	if code, body := handoffPost(t, e, id, "handoff/push", `{"branch":"astonish/x-1"}`, auth()); code != 409 || !strings.Contains(body, "Wait for the agent to finish") {
		t.Fatalf("push during turn = %d %s", code, body)
	}
	if code, body := handoffPost(t, e, id, "handoff-summary", `{"branch":"astonish/x-1"}`, auth()); code != 409 || !strings.Contains(body, "busy") {
		t.Fatalf("summary during turn = %d %s", code, body)
	}
	e.do(t, http.MethodPost, e.sessionURL(id, "stop"), nil, auth())
}
