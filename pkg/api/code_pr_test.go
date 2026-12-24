package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/githubclient"
)

// codePRFakeGH is a GitHub pulls API for one repository (o/r).
type codePRFakeGH struct {
	mu      sync.Mutex
	token   string
	calls   []string
	pulls   []map[string]any
	status  int // forced status for POST /pulls (0 = normal)
	message string
}

func (g *codePRFakeGH) handler(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+g.token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
		out := []map[string]any{}
		for _, p := range g.pulls {
			if "o:"+p["head"].(map[string]any)["ref"].(string) == r.URL.Query().Get("head") && p["state"] == "open" {
				out = append(out, p)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls":
		if g.status != 0 {
			w.WriteHeader(g.status)
			_, _ = fmt.Fprintf(w, `{"message":%q}`, g.message)
			return
		}
		var body struct {
			Head, Base, Title, Body string
			Draft                   bool
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := len(g.pulls) + 1
		p := map[string]any{"number": n, "html_url": fmt.Sprintf("https://gh.example/o/r/pull/%d", n), "state": "open",
			"title": body.Title, "draft": body.Draft, "head": map[string]any{"ref": body.Head}, "base": map[string]any{"ref": body.Base}}
		g.pulls = append(g.pulls, p)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(p)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newCodePRFixture(t *testing.T) (*codeSyncFixture, *codePRFakeGH) {
	t.Helper()
	f := newCodeSyncFixture(t)
	gh := &codePRFakeGH{token: "pr-token"}
	srv := httptest.NewServer(http.HandlerFunc(gh.handler))
	t.Cleanup(srv.Close)
	old := codeGitHubConfig
	codeGitHubConfig = func() githubclient.Config {
		return githubclient.Config{WebURL: srv.URL, APIURL: srv.URL, HTTP: srv.Client()}
	}
	t.Cleanup(func() { codeGitHubConfig = old })
	f.target.project.RepoOwner, f.target.project.RepoName = "o", "r"
	f.target.token = gh.token
	if err := f.target.link(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f, gh
}

func TestCodePRPushesBranchOpensAndReusesPR(t *testing.T) {
	f, gh := newCodePRFixture(t)
	ctx := context.Background()
	runGitT(t, f.ws, "switch", "-q", "-c", "feature/x")
	if err := os.WriteFile(filepath.Join(f.ws, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pr, err := f.target.createPR(ctx, CodeGitPRRequest{Title: "Add x", Body: "Adds x", Draft: true})
	if err != nil {
		t.Fatal(err)
	}
	if !pr.Created || pr.Number != 1 || pr.Head != "feature/x" || pr.Base != "main" || !pr.Draft || pr.URL == "" {
		t.Fatalf("pr = %+v", pr)
	}
	// The branch (with the pending change committed under the title) is on GitHub.
	if msg := strings.TrimSpace(runGitT(t, f.ws, "--git-dir", f.bare, "log", "-1", "--format=%s", "feature/x")); msg != "Add x" {
		t.Fatalf("remote feature/x head = %q", msg)
	}
	again, err := f.target.createPR(ctx, CodeGitPRRequest{Title: "Add x again"})
	if err != nil || again.Created || again.Number != 1 {
		t.Fatalf("second create = %+v %v, want the existing PR", again, err)
	}
	posts := 0
	for _, c := range gh.calls {
		if strings.HasPrefix(c, "POST ") {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("POST /pulls calls = %d, want 1: %v", posts, gh.calls)
	}
}

func TestCodePRTitleDefaultsToLastCommit(t *testing.T) {
	f, _ := newCodePRFixture(t)
	runGitT(t, f.ws, "switch", "-q", "-c", "fix-y")
	runGitT(t, f.ws, "commit", "-q", "--allow-empty", "-m", "Fix y")
	pr, err := f.target.createPR(context.Background(), CodeGitPRRequest{})
	if err != nil || pr.Title != "Fix y" {
		t.Fatalf("pr = %+v %v", pr, err)
	}
}

func TestCodePRRefusals(t *testing.T) {
	f, gh := newCodePRFixture(t)
	ctx := context.Background()
	// On the default branch: refused, nothing pushed or opened.
	if _, err := f.target.createPR(ctx, CodeGitPRRequest{Title: "t"}); err == nil || !strings.Contains(err.Error(), "create a branch") {
		t.Fatalf("default branch = %v", err)
	}
	if _, err := f.target.createPR(ctx, CodeGitPRRequest{Base: "--upload-pack=x"}); err == nil || !strings.Contains(err.Error(), "invalid base") {
		t.Fatalf("bad base = %v", err)
	}
	if _, err := f.target.createPR(ctx, CodeGitPRRequest{Title: strings.Repeat("a", codePRTitleMax+1)}); err == nil {
		t.Fatal("overlong title accepted")
	}
	if len(gh.calls) != 0 {
		t.Fatalf("GitHub called on refusals: %v", gh.calls)
	}
	// GitHub forbids (org policy): a clear 403, token never in the message.
	runGitT(t, f.ws, "switch", "-q", "-c", "feat")
	runGitT(t, f.ws, "commit", "-q", "--allow-empty", "-m", "c")
	gh.status, gh.message = http.StatusForbidden, "Resource not accessible by integration pr-token"
	_, err := f.target.createPR(ctx, CodeGitPRRequest{})
	var pe *codePRError
	if err == nil || !errors.As(err, &pe) || pe.status != http.StatusForbidden || strings.Contains(err.Error(), "pr-token") {
		t.Fatalf("forbidden = %v", err)
	}
	// A revoked token reads as an auth failure (the handler then asks to reconnect).
	gh.status = 0
	f.target.token = "revoked"
	if _, err := f.target.createPR(ctx, CodeGitPRRequest{}); !codeGitAuthFailed(err) {
		t.Fatalf("revoked token = %v", err)
	}
}

// Only the session's owner can open (or look up) a pull request for it:
// another user gets 404 and GitHub is never called with anyone's token.
func TestCodePRRequiresSessionOwner(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil))
	env.gh.mu.Lock()
	before := len(env.gh.calls)
	env.gh.mu.Unlock()
	for _, m := range []string{http.MethodPost, http.MethodGet} {
		if rec := env.asUser(t, "intruder", m, "/api/code/sessions/"+s.ID+"/git/pr"); rec.Code != http.StatusNotFound {
			t.Fatalf("%s by another platform user = %d %s", m, rec.Code, rec.Body.String())
		}
		// Same session store, different authenticated subject.
		req := httptest.NewRequest(m, "/api/code/sessions/"+s.ID+"/git/pr", strings.NewReader(`{"title":"x"}`))
		ctx, err := execution.WithPrincipal(req.Context(), execution.Principal{Kind: execution.PrincipalKindLocal, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: "intruder", Authenticated: true})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s by another subject = %d %s", m, rec.Code, rec.Body.String())
		}
	}
	env.gh.mu.Lock()
	after := env.gh.calls[before:]
	env.gh.mu.Unlock()
	for _, c := range after {
		if strings.Contains(c, "/pulls") {
			t.Fatalf("GitHub pulls API called for another user's request: %v", after)
		}
	}
	// The owner reaches the handler (here: the mock container has no git
	// branch, so it is refused by the checks, not by authorization).
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/git/pr", map[string]string{}); rec.Code == http.StatusNotFound {
		t.Fatalf("owner = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodePRStandaloneSessionNeedsPublish(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/git/pr", map[string]string{"title": "t"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Publish") {
		t.Fatalf("standalone = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeGitToolsIncludeCreatePR(t *testing.T) {
	ts, err := CodeGitTools(&CodeGitAgentSync{})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tl := range ts {
		names = append(names, tl.Name())
	}
	if strings.Join(names, ",") != "git_push,git_pull,git_create_pr" {
		t.Fatalf("tools = %v", names)
	}
	if _, err := (&CodeGitAgentSync{}).CreatePR(context.Background(), CodeGitPRRequest{}); err == nil || !strings.Contains(err.Error(), "Publish to GitHub") {
		t.Fatalf("unpublished = %v", err)
	}
}

// Every per-session Code Cloud route (git, PR, services, make, terminal,
// files, docker, publish, …) must treat another user's session as missing.
func TestCodeSessionRoutesRejectOtherUsers(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil))
	checked := 0
	err := env.router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || !strings.HasPrefix(tpl, "/api/code/sessions/{id}") {
			return nil
		}
		methods, _ := route.GetMethods()
		path := strings.NewReplacer("{id}", s.ID, "{name}", "web", "{target}", "build", "{action:start|stop|restart}", "start", "{action:content}", "content", "{gid}", "G-1").Replace(tpl)
		for _, m := range methods {
			rec := env.asUser(t, "intruder", m, path)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s by another user = %d %s", m, tpl, rec.Code, rec.Body.String())
			}
			checked++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 20 {
		t.Fatalf("only %d session routes checked", checked)
	}
}
