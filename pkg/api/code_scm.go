package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
)

// Source control for Code Cloud sessions: the Git tab of the sandbox panel.
//
// Everything runs as plain git inside the session container, on the same
// checkout the terminal and the agent use, so the three always agree. No
// credentials are involved: push/pull stay in code_sync.go (daemon
// mediated). Paths are validated with codeWorkspacePath and always passed
// after `--`, quoted.

const (
	codeDiffMax      = 512 * 1024
	codeLogDefault   = 50
	codeLogMax       = 200
	codeChangesMax   = 2000
	codeDefaultName  = "Astonish"
	codeDefaultEmail = "astonish@users.noreply.github.com"
)

var (
	codeBranchNameRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	codeRevRe        = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)
)

// CodeGitChange is one changed path. Index/Worktree are the porcelain
// status letters (" " when unchanged on that side, "?" untracked).
type CodeGitChange struct {
	Path     string `json:"path"`
	OrigPath string `json:"origPath,omitempty"`
	Index    string `json:"index"`
	Worktree string `json:"worktree"`
}

// CodeGitChanges is GET /git/changes.
type CodeGitChanges struct {
	Repo      bool            `json:"repo"`
	Branch    string          `json:"branch,omitempty"`
	Head      string          `json:"head,omitempty"`
	Changes   []CodeGitChange `json:"changes"`
	Truncated bool            `json:"truncated,omitempty"`
}

// CodeGitCommit is one log entry.
type CodeGitCommit struct {
	SHA     string `json:"sha"`
	Short   string `json:"short"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	Refs    string `json:"refs,omitempty"`
}

// CodeGitBranch is one local branch.
type CodeGitBranch struct {
	Name     string `json:"name"`
	Current  bool   `json:"current"`
	Upstream string `json:"upstream,omitempty"`
}

var errCodeNotRepo = errors.New("the workspace is not a git repository")

// codeGitError is a git failure whose message is safe to show the user.
type codeGitError struct{ msg string }

func (e *codeGitError) Error() string { return e.msg }

// git runs a git script in the workspace. Exit 4 means "not a repository".
func (t codeSyncTarget) git(ctx context.Context, script string) (string, error) {
	full := "cd " + shellQuote(t.ws) + " 2>/dev/null || exit 4\n" +
		"git rev-parse --git-dir >/dev/null 2>&1 || exit 4\n" + script
	out, stderr, code, err := t.exec(ctx, full)
	if err != nil {
		return "", err
	}
	switch code {
	case 0:
		return out, nil
	case 4:
		return "", errCodeNotRepo
	default:
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(out)
		}
		if msg == "" {
			msg = fmt.Sprintf("git exited %d", code)
		}
		return out, &codeGitError{msg: codeTailString(msg)}
	}
}

func codeQuotePaths(paths []string) (string, error) {
	if len(paths) == 0 {
		return "", errors.New("no paths given")
	}
	q := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, ok := codeWorkspacePath(p)
		if !ok || rel == "" {
			return "", fmt.Errorf("invalid path %q", p)
		}
		q = append(q, shellQuote(rel))
	}
	return strings.Join(q, " "), nil
}

// parseCodePorcelain parses `git status --porcelain=v1 -z`.
func parseCodePorcelain(raw string) []CodeGitChange {
	out := []CodeGitChange{}
	fields := strings.Split(raw, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		c := CodeGitChange{Index: f[0:1], Worktree: f[1:2], Path: f[3:]}
		if (c.Index == "R" || c.Index == "C") && i+1 < len(fields) {
			c.OrigPath = fields[i+1]
			i++
		}
		out = append(out, c)
	}
	return out
}

func (t codeSyncTarget) changes(ctx context.Context) (CodeGitChanges, error) {
	out, err := t.git(ctx, `printf 'branch=%s\nhead=%s\n' "$(git symbolic-ref --short -q HEAD || echo HEAD)" "$(git rev-parse -q --verify HEAD || true)"
printf '\036'
git status --porcelain=v1 -z --untracked-files=all
`)
	if errors.Is(err, errCodeNotRepo) {
		return CodeGitChanges{Changes: []CodeGitChange{}}, nil
	}
	if err != nil {
		return CodeGitChanges{}, err
	}
	head, porcelain, _ := strings.Cut(out, "\x1e")
	res := CodeGitChanges{Repo: true}
	for _, line := range strings.Split(head, "\n") {
		if v, ok := strings.CutPrefix(line, "branch="); ok {
			res.Branch = v
		} else if v, ok := strings.CutPrefix(line, "head="); ok {
			res.Head = v
		}
	}
	res.Changes = parseCodePorcelain(porcelain)
	if len(res.Changes) > codeChangesMax {
		res.Changes, res.Truncated = res.Changes[:codeChangesMax], true
	}
	return res, nil
}

// diff returns a unified diff of one path: staged (index vs HEAD) or
// working tree (worktree vs index; untracked files diff against nothing).
func (t codeSyncTarget) diff(ctx context.Context, path string, staged bool) (string, error) {
	q, err := codeQuotePaths([]string{path})
	if err != nil {
		return "", err
	}
	var script string
	if staged {
		script = "git diff --no-color --no-ext-diff --cached -M -- " + q
	} else {
		script = "if git ls-files --error-unmatch -- " + q + " >/dev/null 2>&1; then git diff --no-color --no-ext-diff -- " + q +
			"; else git diff --no-color --no-ext-diff --no-index -- /dev/null " + q + "; [ $? -le 1 ]; fi"
	}
	out, err := t.git(ctx, script+" | head -c "+strconv.Itoa(codeDiffMax))
	return out, err
}

func (t codeSyncTarget) log(ctx context.Context, limit int) ([]CodeGitCommit, error) {
	if limit <= 0 {
		limit = codeLogDefault
	}
	if limit > codeLogMax {
		limit = codeLogMax
	}
	out, err := t.git(ctx, "git rev-parse -q --verify HEAD >/dev/null || exit 0\n"+
		"git log -n "+strconv.Itoa(limit)+" --format='%H%x1f%h%x1f%s%x1f%an%x1f%aI%x1f%D%x1e'")
	if err != nil {
		return nil, err
	}
	commits := []CodeGitCommit{}
	for _, rec := range strings.Split(out, "\x1e") {
		p := strings.Split(strings.TrimLeft(rec, "\n"), "\x1f")
		if len(p) < 6 {
			continue
		}
		commits = append(commits, CodeGitCommit{SHA: p[0], Short: p[1], Subject: p[2], Author: p[3], Date: p[4], Refs: p[5]})
	}
	return commits, nil
}

func (t codeSyncTarget) show(ctx context.Context, rev string) (string, error) {
	if !codeRevRe.MatchString(rev) {
		return "", errors.New("invalid commit")
	}
	return t.git(ctx, "git show --no-color --no-ext-diff -M --format='commit %H%nAuthor: %an <%ae>%nDate:   %aI%n%n%w(0,4,4)%B' "+shellQuote(rev)+" | head -c "+strconv.Itoa(codeDiffMax))
}

func (t codeSyncTarget) stage(ctx context.Context, paths []string, all bool) error {
	if all {
		_, err := t.git(ctx, "git add -A")
		return err
	}
	q, err := codeQuotePaths(paths)
	if err != nil {
		return err
	}
	_, err = t.git(ctx, "git add -A -- "+q)
	return err
}

func (t codeSyncTarget) unstage(ctx context.Context, paths []string, all bool) error {
	target := "."
	if !all {
		q, err := codeQuotePaths(paths)
		if err != nil {
			return err
		}
		target = q
	}
	// Before the first commit there is no HEAD to reset to.
	_, err := t.git(ctx, "if git rev-parse -q --verify HEAD >/dev/null; then git reset -q -- "+target+"; else git rm -r -q --cached -- "+target+"; fi")
	return err
}

// discard drops working-tree changes: tracked paths are restored from the
// index, untracked paths are removed.
func (t codeSyncTarget) discard(ctx context.Context, paths []string) error {
	q, err := codeQuotePaths(paths)
	if err != nil {
		return err
	}
	_, err = t.git(ctx, "for p in "+q+"; do\n"+
		"  if git ls-files --error-unmatch -- \"$p\" >/dev/null 2>&1; then git checkout -q -- \"$p\"; else git clean -q -f -- \"$p\"; fi\n"+
		"done")
	return err
}

// commit commits the index; with all (or nothing staged) it stages every
// change first, like a smart commit. Refuses .env files.
func (t codeSyncTarget) commit(ctx context.Context, message string, all, amend bool) error {
	message = strings.TrimSpace(message)
	if message == "" && !amend {
		return &codeGitError{msg: "Enter a commit message"}
	}
	var b strings.Builder
	if all {
		b.WriteString("git add -A\n")
	} else {
		b.WriteString("git diff --cached --quiet && git add -A\n")
	}
	b.WriteString("if git diff --cached --name-only | grep -E '(^|/)\\.env($|\\.)' | grep -v '\\.env\\.example$' >&2; then echo 'refusing to commit .env files (add them to .gitignore)' >&2; exit 3; fi\n")
	if !amend {
		b.WriteString("if git diff --cached --quiet; then echo 'nothing to commit' >&2; exit 3; fi\n")
	}
	b.WriteString("n=$(git config user.name || echo " + shellQuote(codeDefaultName) + "); e=$(git config user.email || echo " + shellQuote(codeDefaultEmail) + ")\n")
	b.WriteString("git -c user.name=\"$n\" -c user.email=\"$e\" -c commit.gpgsign=false commit -q")
	if amend {
		b.WriteString(" --amend")
		if message == "" {
			b.WriteString(" --no-edit")
		}
	}
	if message != "" {
		b.WriteString(" -m " + shellQuote(message))
	}
	b.WriteString("\n")
	_, err := t.git(ctx, b.String())
	return err
}

func (t codeSyncTarget) branches(ctx context.Context) ([]CodeGitBranch, error) {
	out, err := t.git(ctx, "git for-each-ref --format='%(HEAD)%1f%(refname:short)%1f%(upstream:short)' refs/heads")
	if err != nil {
		return nil, err
	}
	list := []CodeGitBranch{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		p := strings.Split(line, "\x1f")
		if len(p) < 3 || p[1] == "" {
			continue
		}
		list = append(list, CodeGitBranch{Name: p[1], Current: p[0] == "*", Upstream: p[2]})
	}
	return list, nil
}

func (t codeSyncTarget) checkout(ctx context.Context, branch string, create bool) error {
	if !codeBranchNameRe.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "-") {
		return &codeGitError{msg: "invalid branch name"}
	}
	b := shellQuote(branch)
	script := "git check-ref-format --branch " + b + " >/dev/null || { echo 'invalid branch name' >&2; exit 3; }\n"
	if create {
		script += "git switch -q -c " + b
	} else {
		script += "git switch -q " + b
	}
	_, err := t.git(ctx, script)
	return err
}

func (t codeSyncTarget) initRepo(ctx context.Context) error {
	script := "cd " + shellQuote(t.ws) + " || exit 1\n" +
		"[ -d .git ] && exit 0\n" +
		"git init -q -b main 2>/dev/null || { git init -q && git symbolic-ref HEAD refs/heads/main; }\n" +
		"[ -f .gitignore ] || printf '%s\\n' 'node_modules/' '.codegraph/' 'dist/' 'build/' '.venv/' '__pycache__/' '*.log' '.env' '.env.*' '!.env.example' > .gitignore\n"
	_, stderr, code, err := t.exec(ctx, script)
	if err != nil {
		return err
	}
	if code != 0 {
		return &codeGitError{msg: strings.TrimSpace(stderr)}
	}
	return nil
}

// --- HTTP ---

// codeSCMTarget resolves a running session's checkout for a Git tab call.
func codeSCMTarget(w http.ResponseWriter, r *http.Request) (codeSyncTarget, bool) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return codeSyncTarget{}, false
	}
	t, ok := codeSyncTargetFor(w, r, m.ID, false)
	if !ok {
		return t, false
	}
	if !codeRequireRunning(w, r, t) {
		return t, false
	}
	return t, true
}

func codeSCMRespondErr(w http.ResponseWriter, err error) {
	var ge *codeGitError
	switch {
	case errors.Is(err, errCodeNotRepo):
		respondError(w, http.StatusConflict, err.Error())
	case errors.As(err, &ge):
		respondError(w, http.StatusConflict, ge.msg)
	case err != nil && strings.HasPrefix(err.Error(), "invalid path"), err != nil && err.Error() == "no paths given", err != nil && err.Error() == "invalid commit":
		respondError(w, http.StatusBadRequest, err.Error())
	default:
		respondError(w, http.StatusBadGateway, err.Error())
	}
}

// codeSCMRead runs a read-only op with the exec timeout.
func codeSCMRead(w http.ResponseWriter, r *http.Request, op func(context.Context, codeSyncTarget) (any, error)) {
	t, ok := codeSCMTarget(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeExecTimeout)
	defer cancel()
	v, err := op(ctx, t)
	if err != nil {
		codeSCMRespondErr(w, err)
		return
	}
	if s, ok := v.(string); ok {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(s))
		return
	}
	respondJSON(w, http.StatusOK, v)
}

type codeSCMRequest struct {
	Paths   []string `json:"paths"`
	All     bool     `json:"all"`
	Message string   `json:"message"`
	Amend   bool     `json:"amend"`
	Branch  string   `json:"branch"`
	Create  bool     `json:"create"`
}

// codeSCMWrite runs a mutating op under the session's git lock and returns
// the fresh change list.
func codeSCMWrite(w http.ResponseWriter, r *http.Request, op func(context.Context, codeSyncTarget, codeSCMRequest) error) {
	var req codeSCMRequest
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	}
	t, ok := codeSCMTarget(w, r)
	if !ok {
		return
	}
	codeTouchActivity(r, t.sessionID)
	ctx, cancel := context.WithTimeout(r.Context(), codeExecTimeout)
	defer cancel()
	unlock := codeSyncLock(t.sessionID)
	defer unlock()
	if err := op(ctx, t, req); err != nil {
		codeSCMRespondErr(w, err)
		return
	}
	ch, err := t.changes(ctx)
	if err != nil {
		codeSCMRespondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, ch)
}

func registerCodeSCMRoutes(router *mux.Router) {
	base := "/api/code/sessions/{id}/git"
	router.HandleFunc(base+"/changes", func(w http.ResponseWriter, r *http.Request) {
		codeSCMRead(w, r, func(ctx context.Context, t codeSyncTarget) (any, error) { return t.changes(ctx) })
	}).Methods("GET")
	router.HandleFunc(base+"/diff", func(w http.ResponseWriter, r *http.Request) {
		codeSCMRead(w, r, func(ctx context.Context, t codeSyncTarget) (any, error) {
			return t.diff(ctx, r.URL.Query().Get("path"), r.URL.Query().Get("staged") == "1")
		})
	}).Methods("GET")
	router.HandleFunc(base+"/log", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		codeSCMRead(w, r, func(ctx context.Context, t codeSyncTarget) (any, error) { return t.log(ctx, limit) })
	}).Methods("GET")
	router.HandleFunc(base+"/show", func(w http.ResponseWriter, r *http.Request) {
		codeSCMRead(w, r, func(ctx context.Context, t codeSyncTarget) (any, error) { return t.show(ctx, r.URL.Query().Get("rev")) })
	}).Methods("GET")
	router.HandleFunc(base+"/branches", func(w http.ResponseWriter, r *http.Request) {
		codeSCMRead(w, r, func(ctx context.Context, t codeSyncTarget) (any, error) { return t.branches(ctx) })
	}).Methods("GET")
	router.HandleFunc(base+"/stage", func(w http.ResponseWriter, r *http.Request) {
		codeSCMWrite(w, r, func(ctx context.Context, t codeSyncTarget, q codeSCMRequest) error {
			return t.stage(ctx, q.Paths, q.All)
		})
	}).Methods("POST")
	router.HandleFunc(base+"/unstage", func(w http.ResponseWriter, r *http.Request) {
		codeSCMWrite(w, r, func(ctx context.Context, t codeSyncTarget, q codeSCMRequest) error {
			return t.unstage(ctx, q.Paths, q.All)
		})
	}).Methods("POST")
	router.HandleFunc(base+"/discard", func(w http.ResponseWriter, r *http.Request) {
		codeSCMWrite(w, r, func(ctx context.Context, t codeSyncTarget, q codeSCMRequest) error { return t.discard(ctx, q.Paths) })
	}).Methods("POST")
	router.HandleFunc(base+"/commit", func(w http.ResponseWriter, r *http.Request) {
		codeSCMWrite(w, r, func(ctx context.Context, t codeSyncTarget, q codeSCMRequest) error {
			return t.commit(ctx, q.Message, q.All, q.Amend)
		})
	}).Methods("POST")
	router.HandleFunc(base+"/checkout", func(w http.ResponseWriter, r *http.Request) {
		codeSCMWrite(w, r, func(ctx context.Context, t codeSyncTarget, q codeSCMRequest) error {
			return t.checkout(ctx, strings.TrimSpace(q.Branch), q.Create)
		})
	}).Methods("POST")
	router.HandleFunc(base+"/init", func(w http.ResponseWriter, r *http.Request) {
		codeSCMWrite(w, r, func(ctx context.Context, t codeSyncTarget, _ codeSCMRequest) error { return t.initRepo(ctx) })
	}).Methods("POST")
}
