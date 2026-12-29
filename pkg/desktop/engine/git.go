package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Git for the desktop Git tab. Unlike Code Cloud (pkg/api/code_scm.go, shell
// scripts inside a container) git runs directly on the user's machine, with
// an argument vector and never a shell, in the user's login environment so
// their own credential helpers, SSH agent and identity apply. The JSON shapes
// match Code Cloud's so web/src/code/GitPane renders both.

const (
	gitOpTimeout   = 20 * time.Second
	gitSyncTimeout = 120 * time.Second
	gitDiffMax     = 512 << 10
	gitChangesMax  = 2000
	gitLogDefault  = 50
	gitLogMax      = 200
	gitErrTail     = 2 << 10
)

// gitAuthMessage replaces git's own text when it could not authenticate.
const gitAuthMessage = "Git could not authenticate. Run `git push` once in the Terminal tab to set up your credentials, then try again."

var (
	gitRevRe    = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)
	gitBranchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	gitAuthRe   = regexp.MustCompile(`(?i)Authentication failed|could not read Username|could not read Password|Permission denied \(publickey|Host key verification failed|terminal prompts disabled`)
)

// errNotRepo means the session folder is not inside a git repository.
var errNotRepo = errors.New("the session folder is not a git repository")

// gitError is a git failure whose message is safe to show (409).
type gitError struct{ msg string }

func (e *gitError) Error() string { return e.msg }

// gitBadRequest is invalid input (400).
type gitBadRequest struct{ msg string }

func (e *gitBadRequest) Error() string { return e.msg }

// gitChange, gitChanges, gitCommit and gitBranchEntry mirror pkg/api CodeGit*.
type gitChange struct {
	Path     string `json:"path"`
	OrigPath string `json:"origPath,omitempty"`
	Index    string `json:"index"`
	Worktree string `json:"worktree"`
}

type gitChanges struct {
	Repo      bool        `json:"repo"`
	Branch    string      `json:"branch,omitempty"`
	Head      string      `json:"head,omitempty"`
	Changes   []gitChange `json:"changes"`
	Truncated bool        `json:"truncated,omitempty"`
	// Upstream, Ahead and Behind are desktop additions (push/pull).
	Upstream string `json:"upstream,omitempty"`
	Ahead    int    `json:"ahead"`
	Behind   int    `json:"behind"`
}

type gitCommit struct {
	SHA     string `json:"sha"`
	Short   string `json:"short"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	Refs    string `json:"refs,omitempty"`
}

type gitBranchEntry struct {
	Name     string `json:"name"`
	Current  bool   `json:"current"`
	Upstream string `json:"upstream,omitempty"`
}

// gitRunner runs git in one session folder.
type gitRunner struct {
	root string
	env  []string
}

func newGitRunner(ctx context.Context, root string) gitRunner {
	env := withEnv(LoginEnv(ctx), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	if envValue(env, "GIT_SSH_COMMAND") == "" {
		env = withEnv(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	return gitRunner{root: root, env: env}
}

// run executes `git -C root args...` and returns stdout. okCodes lists exit
// codes (besides 0) that are not failures.
func (g gitRunner) run(ctx context.Context, args []string, okCodes ...int) (string, error) {
	full := append([]string{"-C", g.root}, args...)
	cmd := exec.CommandContext(ctx, "git", full...) // #nosec G204 -- argv, no shell; paths are confined
	cmd.Env = g.env
	// git push/pull start ssh, remote helpers and credential helpers that
	// inherit the output pipes: on timeout, kill the whole process group and
	// stop waiting for the pipes shortly after, so the per-folder git lock is
	// released.
	killGroupOnCancel(cmd)
	cmd.WaitDelay = subprocessWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		for _, c := range okCodes {
			if exit.ExitCode() == c {
				return stdout.String(), nil
			}
		}
		return stdout.String(), &gitError{msg: gitErrorMessage(stderr.String(), stdout.String(), exit.ExitCode())}
	}
	if ctx.Err() != nil {
		return "", &gitError{msg: "git timed out"}
	}
	return "", fmt.Errorf("run git: %w", err)
}

// gitErrorMessage turns git's stderr into the message shown to the user.
func gitErrorMessage(stderr, stdout string, code int) string {
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = strings.TrimSpace(stdout)
	}
	if gitAuthRe.MatchString(msg) {
		return gitAuthMessage
	}
	if msg == "" {
		return fmt.Sprintf("git exited %d", code)
	}
	if len(msg) > gitErrTail {
		msg = "…" + msg[len(msg)-gitErrTail:]
	}
	return msg
}

// isRepo reports whether the root is inside a work tree.
func (g gitRunner) isRepo(ctx context.Context) bool {
	out, err := g.run(ctx, []string{"rev-parse", "--is-inside-work-tree"})
	return err == nil && strings.TrimSpace(out) == "true"
}

// hasHead reports whether the repository has a commit.
func (g gitRunner) hasHead(ctx context.Context) bool {
	_, err := g.run(ctx, []string{"rev-parse", "-q", "--verify", "HEAD"})
	return err == nil
}

// relPaths confines each path to the root and returns them relative to it.
func (g gitRunner) relPaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, &gitBadRequest{msg: "no paths given"}
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		abs, err := confine(g.root, p)
		if err != nil {
			return nil, &gitBadRequest{msg: fmt.Sprintf("invalid path %q", p)}
		}
		rel := relTo(g.root, abs)
		if rel == "" {
			return nil, &gitBadRequest{msg: fmt.Sprintf("invalid path %q", p)}
		}
		out = append(out, rel)
	}
	return out, nil
}

// parsePorcelainZ parses `git status --porcelain=v1 -z -b`: the optional
// "## branch...upstream [ahead N, behind M]" header and the entries. A rename
// or copy consumes the next field (its original path).
func parsePorcelainZ(raw string) (header string, changes []gitChange) {
	changes = []gitChange{}
	fields := strings.Split(raw, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if strings.HasPrefix(f, "## ") {
			header = f[3:]
			continue
		}
		if len(f) < 4 {
			continue
		}
		c := gitChange{Index: f[0:1], Worktree: f[1:2], Path: f[3:]}
		if (c.Index == "R" || c.Index == "C") && i+1 < len(fields) {
			c.OrigPath = fields[i+1]
			i++
		}
		changes = append(changes, c)
	}
	return header, changes
}

var aheadBehindRe = regexp.MustCompile(`\[(?:ahead (\d+))?(?:, )?(?:behind (\d+))?(?:gone)?\]$`)

// parseBranchHeader reads branch, upstream, ahead and behind from a status
// header such as "main...origin/main [ahead 1, behind 2]".
func parseBranchHeader(h string) (branch, upstream string, ahead, behind int) {
	h = strings.TrimSpace(h)
	if m := aheadBehindRe.FindStringSubmatch(h); m != nil {
		ahead, _ = strconv.Atoi(m[1])
		behind, _ = strconv.Atoi(m[2])
		h = strings.TrimSpace(strings.TrimSuffix(h, m[0]))
	}
	if strings.HasPrefix(h, "No commits yet on ") {
		h = strings.TrimPrefix(h, "No commits yet on ")
	} else if strings.HasPrefix(h, "Initial commit on ") {
		h = strings.TrimPrefix(h, "Initial commit on ")
	}
	branch, upstream, _ = strings.Cut(h, "...")
	if branch == "HEAD (no branch)" {
		branch = "HEAD"
	}
	return branch, upstream, ahead, behind
}

func (g gitRunner) changes(ctx context.Context) (gitChanges, error) {
	if !g.isRepo(ctx) {
		return gitChanges{Changes: []gitChange{}}, nil
	}
	out, err := g.run(ctx, []string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "-b", "--", "."})
	if err != nil {
		return gitChanges{}, err
	}
	header, changes := parsePorcelainZ(out)
	// Porcelain paths are relative to the work-tree top; a session root may be
	// a subfolder of it. Keep only changes inside the root, relative to it,
	// so diff/stage/discard (run with -C root) address the same files.
	if prefix := g.prefix(ctx); prefix != "" {
		changes = scopeChanges(changes, prefix)
	}
	res := gitChanges{Repo: true, Changes: changes}
	res.Branch, res.Upstream, res.Ahead, res.Behind = parseBranchHeader(header)
	if head, err := g.run(ctx, []string{"rev-parse", "-q", "--verify", "HEAD"}); err == nil {
		res.Head = strings.TrimSpace(head)
	}
	if len(res.Changes) > gitChangesMax {
		res.Changes, res.Truncated = res.Changes[:gitChangesMax], true
	}
	return res, nil
}

// prefix is the root's path below the work-tree top ("" at the top), with a
// trailing slash.
func (g gitRunner) prefix(ctx context.Context) string {
	out, err := g.run(ctx, []string{"rev-parse", "--show-prefix"})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// scopeChanges keeps the changes under prefix, with paths relative to it.
func scopeChanges(changes []gitChange, prefix string) []gitChange {
	out := []gitChange{}
	for _, c := range changes {
		p, ok := strings.CutPrefix(c.Path, prefix)
		if !ok {
			continue
		}
		c.Path = p
		if c.OrigPath != "" {
			c.OrigPath = strings.TrimPrefix(c.OrigPath, prefix)
		}
		out = append(out, c)
	}
	return out
}

func capText(s string) string {
	if len(s) > gitDiffMax {
		return s[:gitDiffMax]
	}
	return s
}

func (g gitRunner) requireRepo(ctx context.Context) error {
	if !g.isRepo(ctx) {
		return errNotRepo
	}
	return nil
}

func (g gitRunner) diff(ctx context.Context, path string, staged bool) (string, error) {
	if err := g.requireRepo(ctx); err != nil {
		return "", err
	}
	rel, err := g.relPaths([]string{path})
	if err != nil {
		return "", err
	}
	p := rel[0]
	if staged {
		out, err := g.run(ctx, []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--cached", "-M", "--", p})
		return capText(out), err
	}
	if _, err := g.run(ctx, []string{"ls-files", "--error-unmatch", "--", p}); err == nil {
		out, err := g.run(ctx, []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--", p})
		return capText(out), err
	}
	// Untracked: diff against nothing (exit 1 means "differences").
	out, err := g.run(ctx, []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-index", "--", "/dev/null", p}, 1)
	return capText(out), err
}

func (g gitRunner) log(ctx context.Context, limit int) ([]gitCommit, error) {
	if err := g.requireRepo(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = gitLogDefault
	}
	if limit > gitLogMax {
		limit = gitLogMax
	}
	commits := []gitCommit{}
	if !g.hasHead(ctx) {
		return commits, nil
	}
	out, err := g.run(ctx, []string{"log", "-n", strconv.Itoa(limit), "--format=%H%x1f%h%x1f%s%x1f%an%x1f%aI%x1f%D%x1e"})
	if err != nil {
		return nil, err
	}
	for _, rec := range strings.Split(out, "\x1e") {
		p := strings.Split(strings.TrimLeft(rec, "\n"), "\x1f")
		if len(p) < 6 {
			continue
		}
		commits = append(commits, gitCommit{SHA: p[0], Short: p[1], Subject: p[2], Author: p[3], Date: p[4], Refs: p[5]})
	}
	return commits, nil
}

func (g gitRunner) show(ctx context.Context, rev string) (string, error) {
	if !gitRevRe.MatchString(rev) {
		return "", &gitBadRequest{msg: "invalid commit"}
	}
	if err := g.requireRepo(ctx); err != nil {
		return "", err
	}
	out, err := g.run(ctx, []string{"show", "--no-color", "--no-ext-diff", "--no-textconv", "-M",
		"--format=commit %H%nAuthor: %an <%ae>%nDate:   %aI%n%n%w(0,4,4)%B", rev, "--"})
	return capText(out), err
}

func (g gitRunner) branches(ctx context.Context) ([]gitBranchEntry, error) {
	if err := g.requireRepo(ctx); err != nil {
		return nil, err
	}
	out, err := g.run(ctx, []string{"for-each-ref", "--format=%(HEAD)%1f%(refname:short)%1f%(upstream:short)", "refs/heads"})
	if err != nil {
		return nil, err
	}
	list := []gitBranchEntry{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		p := strings.Split(line, "\x1f")
		if len(p) < 3 || p[1] == "" {
			continue
		}
		list = append(list, gitBranchEntry{Name: p[1], Current: p[0] == "*", Upstream: p[2]})
	}
	return list, nil
}

func (g gitRunner) stage(ctx context.Context, paths []string, all bool) error {
	if all {
		_, err := g.run(ctx, []string{"add", "-A", "--", "."})
		return err
	}
	rel, err := g.relPaths(paths)
	if err != nil {
		return err
	}
	_, err = g.run(ctx, append([]string{"add", "-A", "--"}, rel...))
	return err
}

func (g gitRunner) unstage(ctx context.Context, paths []string, all bool) error {
	target := []string{"."}
	if !all {
		rel, err := g.relPaths(paths)
		if err != nil {
			return err
		}
		target = rel
	}
	if g.hasHead(ctx) {
		_, err := g.run(ctx, append([]string{"reset", "-q", "--"}, target...))
		return err
	}
	// Before the first commit there is no HEAD to reset to.
	_, err := g.run(ctx, append([]string{"rm", "-r", "-q", "--cached", "--"}, target...))
	return err
}

// discard drops working-tree changes: tracked paths are restored from the
// index, untracked paths are removed.
func (g gitRunner) discard(ctx context.Context, paths []string) error {
	rel, err := g.relPaths(paths)
	if err != nil {
		return err
	}
	for _, p := range rel {
		if _, err := g.run(ctx, []string{"ls-files", "--error-unmatch", "--", p}); err == nil {
			if _, err := g.run(ctx, []string{"checkout", "-q", "--", p}); err != nil {
				return err
			}
			continue
		}
		if _, err := g.run(ctx, []string{"clean", "-q", "-f", "--", p}); err != nil {
			return err
		}
	}
	return nil
}

// commit commits the index; with all (or nothing staged) it stages every
// change first, like a smart commit. It uses the user's own git identity.
func (g gitRunner) commit(ctx context.Context, message string, all, amend bool) error {
	message = strings.TrimSpace(message)
	if message == "" && !amend {
		return &gitError{msg: "Enter a commit message"}
	}
	if err := g.requireRepo(ctx); err != nil {
		return err
	}
	_, stagedErr := g.run(ctx, []string{"diff", "--cached", "--quiet"})
	if all || stagedErr == nil {
		if _, err := g.run(ctx, []string{"add", "-A", "--", "."}); err != nil {
			return err
		}
	}
	if !amend {
		if _, err := g.run(ctx, []string{"diff", "--cached", "--quiet"}); err == nil {
			return &gitError{msg: "nothing to commit"}
		}
	}
	args := []string{"commit", "-q"}
	if amend {
		args = append(args, "--amend")
		if message == "" {
			args = append(args, "--no-edit")
		}
	}
	if message != "" {
		args = append(args, "-m", message)
	}
	_, err := g.run(ctx, args)
	return err
}

func (g gitRunner) checkout(ctx context.Context, branch string, create bool) error {
	branch = strings.TrimSpace(branch)
	if !gitBranchRe.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "-") {
		return &gitBadRequest{msg: "invalid branch name"}
	}
	if _, err := g.run(ctx, []string{"check-ref-format", "--branch", branch}); err != nil {
		return &gitBadRequest{msg: "invalid branch name"}
	}
	if create {
		_, err := g.run(ctx, []string{"switch", "-q", "-c", branch})
		return err
	}
	_, err := g.run(ctx, []string{"switch", "-q", branch})
	return err
}

func (g gitRunner) initRepo(ctx context.Context) error {
	if g.isRepo(ctx) {
		return nil
	}
	if _, err := g.run(ctx, []string{"init", "-q", "-b", "main"}); err != nil {
		_, err = g.run(ctx, []string{"init", "-q"})
		return err
	}
	return nil
}

func (g gitRunner) remoteExists(ctx context.Context, name string) bool {
	_, err := g.run(ctx, []string{"remote", "get-url", name})
	return err == nil
}

// push pushes the current branch; without an upstream it publishes it to
// origin and sets the upstream.
func (g gitRunner) push(ctx context.Context) (string, error) {
	if err := g.requireRepo(ctx); err != nil {
		return "", err
	}
	ch, err := g.changes(ctx)
	if err != nil {
		return "", err
	}
	if ch.Branch == "" || ch.Branch == "HEAD" {
		return "", &gitError{msg: "Check out a branch before pushing"}
	}
	if ch.Upstream != "" {
		if _, err := g.run(ctx, []string{"push"}); err != nil {
			return "", err
		}
		return "Pushed " + ch.Branch + " to " + ch.Upstream, nil
	}
	if !g.remoteExists(ctx, "origin") {
		return "", &gitError{msg: "No remote named origin"}
	}
	if _, err := g.run(ctx, []string{"push", "-u", "origin", "HEAD"}); err != nil {
		return "", err
	}
	return "Published " + ch.Branch + " to origin", nil
}

func (g gitRunner) pull(ctx context.Context) (string, error) {
	if err := g.requireRepo(ctx); err != nil {
		return "", err
	}
	out, err := g.run(ctx, []string{"pull", "--ff-only"})
	if err != nil {
		return "", err
	}
	if strings.Contains(out, "Already up to date") {
		return "Already up to date", nil
	}
	return "Pulled", nil
}

// --- HTTP ---

// gitLocks serializes git writes per session folder. Entries are reference
// counted and removed when no call holds or waits for them.
var (
	gitLocksMu sync.Mutex
	gitLocks   = map[string]*gitFolderLock{}
)

type gitFolderLock struct {
	mu   sync.Mutex
	refs int
}

func gitLock(root string) func() {
	gitLocksMu.Lock()
	l := gitLocks[root]
	if l == nil {
		l = &gitFolderLock{}
		gitLocks[root] = l
	}
	l.refs++
	gitLocksMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		gitLocksMu.Lock()
		l.refs--
		if l.refs == 0 && gitLocks[root] == l {
			delete(gitLocks, root)
		}
		gitLocksMu.Unlock()
	}
}

func writeGitError(w http.ResponseWriter, err error) {
	var ge *gitError
	var br *gitBadRequest
	switch {
	case errors.Is(err, errNotRepo):
		writeError(w, http.StatusConflict, err.Error())
	case errors.As(err, &br):
		writeError(w, http.StatusBadRequest, br.msg)
	case errors.As(err, &ge):
		writeError(w, http.StatusConflict, ge.msg)
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func writeText(w http.ResponseWriter, s string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(s))
}

// gitRead runs a read-only git op.
func gitRead(op func(ctx context.Context, g gitRunner, r *http.Request) (any, error)) func(http.ResponseWriter, *http.Request, string) {
	return func(w http.ResponseWriter, r *http.Request, root string) {
		ctx, cancel := context.WithTimeout(r.Context(), gitOpTimeout)
		defer cancel()
		v, err := op(ctx, newGitRunner(ctx, root), r)
		if err != nil {
			writeGitError(w, err)
			return
		}
		if s, ok := v.(string); ok {
			writeText(w, s)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

// gitWriteRequest is the body of the mutating git routes.
type gitWriteRequest struct {
	Paths   []string `json:"paths"`
	All     bool     `json:"all"`
	Message string   `json:"message"`
	Amend   bool     `json:"amend"`
	Branch  string   `json:"branch"`
	Create  bool     `json:"create"`
}

// gitWrite runs a mutating op under the folder's git lock and answers the
// fresh change list.
func gitWrite(op func(ctx context.Context, g gitRunner, q gitWriteRequest) error) func(http.ResponseWriter, *http.Request, string) {
	return func(w http.ResponseWriter, r *http.Request, root string) {
		var q gitWriteRequest
		if err := decodeBody(r, &q); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), gitOpTimeout)
		defer cancel()
		unlock := gitLock(root)
		defer unlock()
		g := newGitRunner(ctx, root)
		if err := op(ctx, g, q); err != nil {
			writeGitError(w, err)
			return
		}
		ch, err := g.changes(ctx)
		if err != nil {
			writeGitError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ch)
	}
}

// gitSync runs push or pull (longer timeout) and answers {changes, message}.
func gitSync(op func(ctx context.Context, g gitRunner) (string, error)) func(http.ResponseWriter, *http.Request, string) {
	return func(w http.ResponseWriter, r *http.Request, root string) {
		ctx, cancel := context.WithTimeout(r.Context(), gitSyncTimeout)
		defer cancel()
		unlock := gitLock(root)
		defer unlock()
		g := newGitRunner(ctx, root)
		msg, err := op(ctx, g)
		if err != nil {
			writeGitError(w, err)
			return
		}
		ch, err := g.changes(ctx)
		if err != nil {
			writeGitError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"changes": ch, "message": msg})
	}
}

func (s *server) registerGitRoutes(mux *http.ServeMux) {
	base := pathRepoSession + "/git/"
	get := func(op string, h func(http.ResponseWriter, *http.Request, string)) {
		mux.HandleFunc("GET "+base+op, s.withSessionRoot(h))
	}
	post := func(op string, h func(http.ResponseWriter, *http.Request, string)) {
		mux.HandleFunc("POST "+base+op, s.withSessionRoot(h))
	}
	get("changes", gitRead(func(ctx context.Context, g gitRunner, _ *http.Request) (any, error) { return g.changes(ctx) }))
	get("diff", gitRead(func(ctx context.Context, g gitRunner, r *http.Request) (any, error) {
		return g.diff(ctx, r.URL.Query().Get("path"), r.URL.Query().Get("staged") == "1")
	}))
	get("log", gitRead(func(ctx context.Context, g gitRunner, r *http.Request) (any, error) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		return g.log(ctx, limit)
	}))
	get("show", gitRead(func(ctx context.Context, g gitRunner, r *http.Request) (any, error) {
		return g.show(ctx, r.URL.Query().Get("rev"))
	}))
	get("branches", gitRead(func(ctx context.Context, g gitRunner, _ *http.Request) (any, error) { return g.branches(ctx) }))
	post("stage", gitWrite(func(ctx context.Context, g gitRunner, q gitWriteRequest) error { return g.stage(ctx, q.Paths, q.All) }))
	post("unstage", gitWrite(func(ctx context.Context, g gitRunner, q gitWriteRequest) error { return g.unstage(ctx, q.Paths, q.All) }))
	post("discard", gitWrite(func(ctx context.Context, g gitRunner, q gitWriteRequest) error { return g.discard(ctx, q.Paths) }))
	post("commit", gitWrite(func(ctx context.Context, g gitRunner, q gitWriteRequest) error {
		return g.commit(ctx, q.Message, q.All, q.Amend)
	}))
	post("checkout", gitWrite(func(ctx context.Context, g gitRunner, q gitWriteRequest) error {
		return g.checkout(ctx, q.Branch, q.Create)
	}))
	post("init", gitWrite(func(ctx context.Context, g gitRunner, _ gitWriteRequest) error { return g.initRepo(ctx) }))
	post("push", gitSync(func(ctx context.Context, g gitRunner) (string, error) { return g.push(ctx) }))
	post("pull", gitSync(func(ctx context.Context, g gitRunner) (string, error) { return g.pull(ctx) }))
}
