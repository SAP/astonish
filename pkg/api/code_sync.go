package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Git sync for project sessions (Code Cloud P2).
//
// Every bound session's checkout has `origin` set to the project's GitHub
// URL, so the agent, the terminal and the UI share one repository view
// (`git status`, `git log origin/main..`, …). The GitHub token never enters
// the container: pushes and pulls go through the daemon with the same
// bundle transport Publish uses. A credential helper that only answers with
// a hint (and quit=1) stops raw `git push`/`pull`/`fetch` in the terminal
// before any prompt; a pre-push hook on `origin` is a second guard for
// pushes. After every sync the
// container's refs/remotes/origin/<branch> is updated, so ahead/behind is
// identical in the terminal, the agent and the header.

const (
	codeSyncPushBundle = "/tmp/astonish-push.bundle"
	codeSyncPullBundle = "/tmp/astonish-pull.bundle"
	codeSyncTimeout    = 3 * time.Minute
)

// codePrePushHook refuses raw pushes to origin (there are no credentials in
// the container) and points at the supported path. Other remotes are left
// alone. The hook lives in .git/hooks, so it is never committed.
const codePrePushHook = `#!/bin/sh
# Installed by Astonish Code Cloud.
if [ "$1" = origin ]; then
  echo "astonish: this container has no GitHub credentials." >&2
  echo "astonish: push with the Push button in the session header, or ask the agent to push." >&2
  exit 1
fi
exit 0
`

// codeCredentialHelper answers every credential request for origin by
// explaining the supported path and telling git to stop. Git asks for
// credentials before pre-push runs, so this is what a raw `git push`,
// `git pull` or `git fetch` in the terminal hits. It lives in .git, so it is
// never committed, and it holds no secret.
const codeCredentialHelper = `#!/bin/sh
# Installed by Astonish Code Cloud.
if [ "$1" = get ]; then
  echo "astonish: this container has no GitHub credentials (by design)." >&2
  echo "astonish: use Push / Pull in the session header, or ask the agent to push or pull." >&2
  echo quit=1
fi
exit 0
`

// CodeGitStatus is the shared repository view of a bound session.
type CodeGitStatus struct {
	Linked   bool   `json:"linked"`
	RepoURL  string `json:"repoUrl,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Head     string `json:"head,omitempty"`
	Ahead    int    `json:"ahead"`
	Behind   int    `json:"behind"`
	Dirty    int    `json:"dirty"`
	Tracking bool   `json:"tracking"`
	Message  string `json:"message,omitempty"`
	// GitHubConnected reports whether the caller has a stored GitHub
	// sign-in, so the header can offer Connect before a push fails.
	GitHubConnected bool `json:"githubConnected"`
	// GitHost is the GitHub server of the project (normalized web URL), so
	// the header connects the right host.
	GitHost string `json:"gitHost,omitempty"`
	// DefaultBranch is the project's default branch (the usual PR base).
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

// codeSyncTarget is what a sync needs; captured from a request so the agent
// tool can use it after the request returns.
type codeSyncTarget struct {
	backend   sandbox.Backend
	ws        string
	sessionID string
	project   *store.CodeProject
	token     string
}

var codeSyncLocks sync.Map // sessionID -> *sync.Mutex

func codeSyncLock(sessionID string) func() {
	v, _ := codeSyncLocks.LoadOrStore(sessionID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (t codeSyncTarget) exec(ctx context.Context, script string) (string, string, int, error) {
	res, err := t.backend.Exec(ctx, t.sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
	if err != nil {
		return "", "", -1, err
	}
	if res == nil {
		return "", "", -1, errors.New("no exec result")
	}
	return string(res.Stdout), string(res.Stderr), res.ExitCode, nil
}

func (t codeSyncTarget) defaultBranch() string {
	if t.project != nil && t.project.DefaultBranch != "" {
		return t.project.DefaultBranch
	}
	return "main"
}

// link sets origin, a commit identity when none is configured, and the
// pre-push hook. Idempotent; safe on every status call.
func (t codeSyncTarget) link(ctx context.Context) error {
	if t.project == nil || t.project.CloneURL == "" {
		return errors.New("this session is not linked to a GitHub repository yet")
	}
	ws, url := shellQuote(t.ws), shellQuote(t.project.CloneURL)
	script := "set -e\ncd " + ws + "\n" +
		"[ -d .git ] || exit 4\n" +
		"if git remote get-url origin >/dev/null 2>&1; then git remote set-url origin " + url + "; else git remote add origin " + url + "; fi\n" +
		"git config --get user.name >/dev/null || git config user.name 'Astonish'\n" +
		"git config --get user.email >/dev/null || git config user.email 'astonish@users.noreply.github.com'\n" +
		"mkdir -p .git/hooks\n" +
		"cat > .git/hooks/pre-push <<'ASTONISH_HOOK'\n" + codePrePushHook + "ASTONISH_HOOK\n" +
		"chmod 0755 .git/hooks/pre-push\n" +
		"cat > .git/astonish-credential <<'ASTONISH_HELPER'\n" + codeCredentialHelper + "ASTONISH_HELPER\n" +
		"chmod 0755 .git/astonish-credential\n" +
		// An empty entry resets inherited helpers; then only ours answers.
		"git config --unset-all credential.helper 2>/dev/null || true\n" +
		"git config --add credential.helper ''\n" +
		"git config --add credential.helper \"$(pwd)/.git/astonish-credential\"\n"
	_, stderr, code, err := t.exec(ctx, script)
	if err != nil {
		return err
	}
	if code == 4 {
		return errors.New("the workspace is not a git repository")
	}
	if code != 0 {
		return fmt.Errorf("link checkout: %s", strings.TrimSpace(stderr))
	}
	return nil
}

func (t codeSyncTarget) status(ctx context.Context) (CodeGitStatus, error) {
	st := CodeGitStatus{Linked: true}
	if t.project != nil {
		st.RepoURL = t.project.RepoURL
	}
	script := "cd " + shellQuote(t.ws) + " || exit 0\n" +
		`b=$(git symbolic-ref --short -q HEAD || echo HEAD)
h=$(git rev-parse -q --verify HEAD || true)
d=$(git status --porcelain 2>/dev/null | wc -l | tr -d ' ')
r=$(git rev-parse -q --verify "refs/remotes/origin/$b" || true)
if [ -n "$r" ] && [ -n "$h" ]; then set -- $(git rev-list --left-right --count "$r...HEAD"); be=$1; ah=$2
elif [ -n "$h" ]; then be=0; ah=$(git rev-list --count HEAD); else be=0; ah=0; fi
printf 'branch=%s\nhead=%s\ndirty=%s\ntracking=%s\nahead=%s\nbehind=%s\n' "$b" "$h" "$d" "$r" "$ah" "$be"
`
	out, _, _, err := t.exec(ctx, script)
	if err != nil {
		return st, err
	}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "branch":
			st.Branch = v
		case "head":
			st.Head = v
		case "dirty":
			st.Dirty, _ = strconv.Atoi(v)
		case "tracking":
			st.Tracking = v != ""
		case "ahead":
			st.Ahead, _ = strconv.Atoi(v)
		case "behind":
			st.Behind, _ = strconv.Atoi(v)
		}
	}
	return st, nil
}

// fetch updates refs/remotes/origin/<branch> from GitHub via the daemon;
// with merge, it also fast-forwards the checked-out branch.
func (t codeSyncTarget) fetch(ctx context.Context, branch string, merge bool) error {
	bundle, _, err := codeHostFetchBundleFn(ctx, t.project.CloneURL, branch, t.token)
	if err != nil {
		return fmt.Errorf("fetch from GitHub: %s", codeScrub(err.Error(), t.token))
	}
	defer os.Remove(bundle)
	f, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := t.backend.PushFile(ctx, t.sessionID, codeSyncPullBundle, f, 0o600); err != nil {
		return fmt.Errorf("copy fetched commits into the container: %w", err)
	}
	b := shellQuote(branch)
	script := "cd " + shellQuote(t.ws) + " && git fetch -q " + codeSyncPullBundle + " \"+refs/heads/\"" + b + "\":refs/remotes/origin/\"" + b
	if merge {
		script += " && { [ \"$(git symbolic-ref --short -q HEAD)\" != " + b + " ] || git merge -q --ff-only \"refs/remotes/origin/\"" + b + "; }"
	}
	script = "( " + script + " ); rc=$?; rm -f " + codeSyncPullBundle + "; exit $rc"
	_, stderr, code, err := t.exec(ctx, script)
	if err != nil {
		return err
	}
	if code != 0 {
		msg := strings.TrimSpace(stderr)
		if merge && (strings.Contains(msg, "Not possible to fast-forward") || strings.Contains(msg, "fast-forward")) {
			return fmt.Errorf("this session and GitHub have diverged; origin/%s is updated, so merge or rebase it in the terminal (git merge origin/%s)", branch, branch)
		}
		if strings.Contains(msg, "would be overwritten") {
			return errors.New("uncommitted changes would be overwritten; commit them first, then pull")
		}
		return fmt.Errorf("update checkout: %s", msg)
	}
	return nil
}

// prepare commits pending changes (when the tree is dirty) on the current
// branch and copies a bundle of it to a host temp file (the caller removes
// it). It never needs credentials.
func (t codeSyncTarget) prepare(ctx context.Context, message string) (branch, head, bundle string, err error) {
	if message == "" {
		message = "Update from Astonish Code"
	}
	script := "set -e\ncd " + shellQuote(t.ws) + "\n" +
		"b=$(git symbolic-ref --short -q HEAD) || { echo 'detached HEAD: check out a branch first' >&2; exit 5; }\n" +
		"if [ -n \"$(git status --porcelain)\" ]; then\n" +
		"  git add -A\n" +
		"  if git diff --cached --name-only | grep -E '(^|/)\\.env($|\\.)' | grep -v '\\.env\\.example$' >&2; then exit 3; fi\n" +
		"  git -c commit.gpgsign=false commit -q -m " + shellQuote(message) + "\n" +
		"fi\n" +
		"git rev-parse -q --verify HEAD >/dev/null || { echo 'nothing committed yet' >&2; exit 5; }\n" +
		"rm -f " + codeSyncPushBundle + "\n" +
		"git bundle create -q " + codeSyncPushBundle + " HEAD \"$b\" >/dev/null 2>&1 || git bundle create " + codeSyncPushBundle + " HEAD \"$b\" >/dev/null\n" +
		"echo \"branch=$b\"\necho \"head=$(git rev-parse HEAD)\"\n"
	out, stderr, code, err := t.exec(ctx, script)
	if err != nil {
		return "", "", "", err
	}
	switch code {
	case 0:
	case 3:
		return "", "", "", errors.New("refusing to push: .env files would be committed")
	default:
		return "", "", "", fmt.Errorf("prepare push: %s", strings.TrimSpace(stderr))
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "branch="); ok {
			branch = v
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "head="); ok {
			head = v
		}
	}
	defer func() {
		_, _, _, _ = t.exec(context.WithoutCancel(ctx), "rm -f "+codeSyncPushBundle)
	}()
	rc, err := t.backend.PullFile(ctx, t.sessionID, codeSyncPushBundle)
	if err != nil {
		return branch, head, "", fmt.Errorf("read commits from the container: %w", err)
	}
	f, err := codeBundleTempFile()
	if err != nil {
		rc.Close()
		return branch, head, "", err
	}
	_, copyErr := f.ReadFrom(rc)
	rc.Close()
	f.Close()
	if copyErr != nil {
		os.Remove(f.Name())
		return branch, head, "", copyErr
	}
	return branch, head, f.Name(), nil
}

// upload pushes a prepared bundle's branch to GitHub through the daemon
// (never forced) and records the new remote-tracking ref in the checkout.
func (t codeSyncTarget) upload(ctx context.Context, bundle, branch, head string) error {
	if err := codeHostPushFn(ctx, bundle, t.project.CloneURL, branch, t.token, false); err != nil {
		msg := codeScrub(err.Error(), t.token)
		if strings.Contains(msg, "non-fast-forward") || strings.Contains(msg, "fetch first") || strings.Contains(msg, "rejected") {
			return errors.New("GitHub has commits this session does not have; pull first, then push")
		}
		return fmt.Errorf("push to GitHub: %s", msg)
	}
	_, _, _, _ = t.exec(ctx, "cd "+shellQuote(t.ws)+" && git update-ref \"refs/remotes/origin/\""+shellQuote(branch)+" "+shellQuote(head))
	return nil
}

// push commits pending changes (when the tree is dirty), then pushes the
// current branch to GitHub through the daemon.
func (t codeSyncTarget) push(ctx context.Context, message string) (string, error) {
	branch, head, bundle, err := t.prepare(ctx, message)
	if err != nil {
		return branch, err
	}
	defer os.Remove(bundle)
	return branch, t.upload(ctx, bundle, branch, head)
}

// codeGitAuthFailed reports whether a host git error is GitHub rejecting
// the stored token.
func codeGitAuthFailed(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Authentication failed") || strings.Contains(msg, "Invalid username or token") ||
		strings.Contains(msg, "terminal prompts disabled")
}

// codeSyncTargetFor resolves the bound project of a session, or writes an
// error and returns false.
func codeSyncTargetFor(w http.ResponseWriter, r *http.Request, sessionID string, needToken bool) (codeSyncTarget, bool) {
	ps := codeProjectStore(r)
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return codeSyncTarget{}, false
	}
	t := codeSyncTarget{backend: pool.GetBackend(), ws: codeWorkspace(pool), sessionID: sessionID}
	if ps == nil {
		return t, true
	}
	b, _ := ps.GetBinding(r.Context(), sessionID)
	if b == nil || b.ProjectID == "" {
		return t, true
	}
	p, err := ps.GetProject(r.Context(), b.ProjectID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return codeSyncTarget{}, false
	}
	t.project = p
	if needToken {
		tok, err := codeProjectToken(r, p)
		if err != nil || tok == "" {
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(codeProjectGitHost(p)).Error())
			return codeSyncTarget{}, false
		}
		t.token = tok
	}
	return t, true
}

func codeRequireRunning(w http.ResponseWriter, r *http.Request, t codeSyncTarget) bool {
	if state, _ := t.backend.SessionState(r.Context(), t.sessionID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "Resume the session to use git sync")
		return false
	}
	return true
}

// CodeGitStatusHandler handles GET /api/code/sessions/{id}/git.
func CodeGitStatusHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	t, ok := codeSyncTargetFor(w, r, m.ID, false)
	if !ok {
		return
	}
	if t.project == nil || t.project.CloneURL == "" {
		respondJSON(w, http.StatusOK, CodeGitStatus{Message: "Publish this session to GitHub to sync it with a repository."})
		return
	}
	if state, _ := t.backend.SessionState(r.Context(), m.ID); state != sandbox.SessionStateRunning {
		respondJSON(w, http.StatusOK, CodeGitStatus{Linked: true, RepoURL: t.project.RepoURL, Message: "Container stopped"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeSyncTimeout)
	defer cancel()
	unlock := codeSyncLock(m.ID)
	defer unlock()
	if err := t.link(ctx); err != nil {
		respondJSON(w, http.StatusOK, CodeGitStatus{Linked: true, RepoURL: t.project.RepoURL, Message: err.Error()})
		return
	}
	st, err := t.status(ctx)
	if err == nil && !st.Tracking && st.Branch == t.defaultBranch() {
		// First link (e.g. sessions published before git sync): learn the
		// remote state once so ahead/behind is correct everywhere.
		if tok, terr := codeProjectToken(r, t.project); terr == nil && tok != "" {
			t.token = tok
			if ferr := t.fetch(ctx, st.Branch, false); ferr != nil {
				slog.Info("code git: initial fetch", "session", m.ID, "error", ferr)
			} else {
				st, err = t.status(ctx)
			}
		}
	}
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	if tok, terr := codeProjectToken(r, t.project); terr == nil && tok != "" {
		st.GitHubConnected = true
	}
	st.GitHost = codeProjectGitHost(t.project)
	st.DefaultBranch = t.defaultBranch()
	respondJSON(w, http.StatusOK, st)
}

// CodeGitPushHandler handles POST /api/code/sessions/{id}/git/push {message?}.
func CodeGitPushHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	t, ok := codeSyncTargetFor(w, r, m.ID, true)
	if !ok {
		return
	}
	codeTouchActivity(r, m.ID)
	codeSyncRespond(w, r, t, func(ctx context.Context) error {
		_, err := t.push(ctx, strings.TrimSpace(req.Message))
		return err
	})
}

// CodeGitPullHandler handles POST /api/code/sessions/{id}/git/pull.
func CodeGitPullHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	t, ok := codeSyncTargetFor(w, r, m.ID, true)
	if !ok {
		return
	}
	codeTouchActivity(r, m.ID)
	codeSyncRespond(w, r, t, func(ctx context.Context) error {
		st, err := t.status(ctx)
		if err != nil {
			return err
		}
		branch := st.Branch
		if branch == "" || branch == "HEAD" {
			branch = t.defaultBranch()
		}
		return t.fetch(ctx, branch, true)
	})
}

func codeSyncRespond(w http.ResponseWriter, r *http.Request, t codeSyncTarget, op func(context.Context) error) {
	if t.project == nil || t.project.CloneURL == "" {
		respondError(w, http.StatusConflict, "Publish this session to GitHub first")
		return
	}
	if !codeRequireRunning(w, r, t) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeSyncTimeout)
	defer cancel()
	unlock := codeSyncLock(t.sessionID)
	defer unlock()
	if err := t.link(ctx); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	if err := op(ctx); err != nil {
		if codeGitAuthFailed(err) {
			// The stored token was revoked or expired: drop it so the UI
			// offers the device flow again instead of failing repeatedly.
			host := codeProjectGitHost(t.project)
			codeGitHubClearHost(r.Context(), codeGitHubCredStore(r), host)
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
			return
		}
		st, _ := t.status(ctx)
		st.Message = err.Error()
		st.GitHubConnected = true
		respondJSON(w, http.StatusConflict, st)
		return
	}
	st, err := t.status(ctx)
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	st.GitHubConnected = true
	respondJSON(w, http.StatusOK, st)
}

// CodeGitAgentSync is what the agent's git tools call. It is captured per
// chat turn from the request (token, project, container), so the tool works
// after the HTTP request returns and the token never enters the container.
type CodeGitAgentSync struct {
	target codeSyncTarget
}

// NewCodeGitAgentSync returns nil when the session is not bound to a
// published project or GitHub is not connected; the tools then explain how
// to publish instead of failing obscurely.
func NewCodeGitAgentSync(r *http.Request, pool sandbox.ToolNodePool, sessionID string) *CodeGitAgentSync {
	if pool == nil || pool.GetBackend() == nil {
		return nil
	}
	t := codeSyncTarget{backend: pool.GetBackend(), ws: codeWorkspace(pool), sessionID: sessionID}
	if ps := codeProjectStore(r); ps != nil {
		if b, _ := ps.GetBinding(r.Context(), sessionID); b != nil && b.ProjectID != "" {
			if p, err := ps.GetProject(r.Context(), b.ProjectID); err == nil {
				t.project = p
			}
		}
	}
	t.token, _ = codeProjectToken(r, t.project)
	return &CodeGitAgentSync{target: t}
}

func (s *CodeGitAgentSync) ready() error {
	if s == nil || s.target.project == nil || s.target.project.CloneURL == "" {
		return errors.New("this session is not published to GitHub yet; ask the user to click Publish to GitHub in the session header")
	}
	if s.target.token == "" {
		return errors.New("GitHub sign-in is needed: the commit is saved locally. Tell the user to click Connect GitHub in the session header; Astonish pushes the pending commits automatically once they approve")
	}
	return nil
}

// Push commits pending changes and pushes the current branch.
func (s *CodeGitAgentSync) Push(ctx context.Context, message string) (CodeGitStatus, error) {
	if err := s.ready(); err != nil {
		return CodeGitStatus{}, err
	}
	unlock := codeSyncLock(s.target.sessionID)
	defer unlock()
	if err := s.target.link(ctx); err != nil {
		return CodeGitStatus{}, err
	}
	if _, err := s.target.push(ctx, message); err != nil {
		if codeGitAuthFailed(err) {
			return CodeGitStatus{}, errors.New("GitHub rejected the saved sign-in: the commit is saved locally. Tell the user to click Connect GitHub in the session header; Astonish pushes the pending commits automatically once they approve")
		}
		return CodeGitStatus{}, err
	}
	return s.target.status(ctx)
}

// Pull fetches from GitHub and fast-forwards the current branch.
func (s *CodeGitAgentSync) Pull(ctx context.Context) (CodeGitStatus, error) {
	if err := s.ready(); err != nil {
		return CodeGitStatus{}, err
	}
	unlock := codeSyncLock(s.target.sessionID)
	defer unlock()
	if err := s.target.link(ctx); err != nil {
		return CodeGitStatus{}, err
	}
	st, err := s.target.status(ctx)
	if err != nil {
		return st, err
	}
	branch := st.Branch
	if branch == "" || branch == "HEAD" {
		branch = s.target.defaultBranch()
	}
	if err := s.target.fetch(ctx, branch, true); err != nil {
		if codeGitAuthFailed(err) {
			return st, errors.New("GitHub rejected the saved sign-in. Tell the user to click Connect GitHub in the session header, then pull again")
		}
		return st, err
	}
	return s.target.status(ctx)
}

func registerCodeGitRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/sessions/{id}/git", CodeGitStatusHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/git/push", CodeGitPushHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/git/pull", CodeGitPullHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/git/pr", CodeGitPRGetHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/git/pr", CodeGitPRCreateHandler).Methods("POST")
	registerCodeSCMRoutes(router)
}

// CodeGitPushArgs are the arguments of the git_push tool.
type CodeGitPushArgs struct {
	Message string `json:"message,omitempty" jsonschema:"Commit message for uncommitted changes (they are committed first). Omit when everything is already committed."`
}

// CodeGitPullArgs are the arguments of the git_pull tool (none).
type CodeGitPullArgs struct{}

func codeGitToolResult(st CodeGitStatus, err error, verb string) map[string]any {
	if err != nil {
		return map[string]any{"status": "error", "error": err.Error()}
	}
	return map[string]any{
		"status": "ok", "message": fmt.Sprintf("%s %s on %s (ahead %d, behind %d)", verb, st.RepoURL, st.Branch, st.Ahead, st.Behind),
		"branch": st.Branch, "head": st.Head, "ahead": st.Ahead, "behind": st.Behind, "repo": st.RepoURL,
	}
}

// CodeGitTools returns the agent's git_push / git_pull tools for a Code
// Cloud session. They run on the daemon (credentials never enter the
// container) and act on the same checkout the terminal and UI use.
func CodeGitTools(s *CodeGitAgentSync) ([]tool.Tool, error) {
	push, err := functiontool.New(functiontool.Config{
		Name:        "git_push",
		Description: "Push this session's current git branch to its GitHub repository (origin). Commits uncommitted changes first with the given message. Use this instead of `git push` in the shell: the container has no GitHub credentials.",
	}, func(ctx tool.Context, args CodeGitPushArgs) (map[string]any, error) {
		c, cancel := context.WithTimeout(ctx, codeSyncTimeout)
		defer cancel()
		st, err := s.Push(c, strings.TrimSpace(args.Message))
		return codeGitToolResult(st, err, "Pushed to"), nil
	})
	if err != nil {
		return nil, err
	}
	pull, err := functiontool.New(functiontool.Config{
		Name:        "git_pull",
		Description: "Fetch this session's GitHub repository (origin) and fast-forward the current branch. Use this instead of `git pull`/`git fetch origin` in the shell: the container has no GitHub credentials.",
	}, func(ctx tool.Context, _ CodeGitPullArgs) (map[string]any, error) {
		c, cancel := context.WithTimeout(ctx, codeSyncTimeout)
		defer cancel()
		st, err := s.Pull(c)
		return codeGitToolResult(st, err, "Pulled from"), nil
	})
	if err != nil {
		return nil, err
	}
	pr, err := functiontool.New(functiontool.Config{
		Name:        "git_create_pr",
		Description: "Open a GitHub pull request for this session's current branch into the project's default branch (or base). Pushes the branch first (committing pending changes with the title) and returns the existing open pull request instead of a duplicate. Only use this when the user asks for a pull request; work on a feature branch (git switch -c <name>), never the default branch. `gh pr create` does not work in the shell: the container has no GitHub credentials.",
	}, func(ctx tool.Context, args CodeGitPRRequest) (map[string]any, error) {
		c, cancel := context.WithTimeout(ctx, codeSyncTimeout)
		defer cancel()
		p, err := s.CreatePR(c, args)
		if err != nil {
			return map[string]any{"status": "error", "error": err.Error()}, nil
		}
		verb := "Opened"
		if !p.Created {
			verb = "Already open:"
		}
		return map[string]any{"status": "ok", "message": fmt.Sprintf("%s pull request #%d %s (%s → %s)", verb, p.Number, p.URL, p.Head, p.Base),
			"number": p.Number, "url": p.URL, "head": p.Head, "base": p.Base, "created": p.Created}, nil
	})
	if err != nil {
		return nil, err
	}
	return []tool.Tool{push, pull, pr}, nil
}
