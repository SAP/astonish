package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud import: bring an existing GitHub repository in as a project.
// Import is connect-only and synchronous: it resolves the repository, maps
// it from a host-fetched bundle (no build, no agent) and saves the project
// ready with no environment. Sessions start from the base image with the
// repository checked out; building an environment is an optional setup step.

// codeSeedBundlePath is where a checkout bundle is copied in a session.
const codeSeedBundlePath = "/tmp/astonish-seed.bundle"

var codeBranchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

// codeValidBranch reports whether b is a safe branch name.
func codeValidBranch(b string) bool {
	return codeBranchRe.MatchString(b) && !strings.HasPrefix(b, "-") && !strings.Contains(b, "..") &&
		!strings.HasPrefix(b, "/") && !strings.HasSuffix(b, "/")
}

// codeCreateProjectWithSlug creates p, disambiguating its slug with a numeric
// suffix when different repositories normalize to the same slug.
func codeCreateProjectWithSlug(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject) error {
	base := codeProjectSlug(p.RepoOwner, p.RepoName)
	for i := 1; i <= 9; i++ {
		p.Slug = base
		if i > 1 {
			p.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		err := ps.CreateProject(ctx, p)
		if err == nil {
			return nil
		}
		if !errors.Is(err, store.ErrCodeProjectExists) {
			return err
		}
	}
	return fmt.Errorf("%w: could not allocate a project slug for %s/%s", store.ErrCodeProjectExists, p.RepoOwner, p.RepoName)
}

// codeProjectExistsFor reports whether a project for owner/name exists.
func codeProjectExistsFor(ctx context.Context, ps store.CodeProjectStore, owner, name string) bool {
	existing, err := ps.ListProjects(ctx)
	if err != nil {
		return false
	}
	for _, e := range existing {
		if strings.EqualFold(e.RepoOwner, owner) && strings.EqualFold(e.RepoName, name) {
			return true
		}
	}
	return false
}

// CodeGitHubRepoView is one repository offered for import.
type CodeGitHubRepoView struct {
	FullName      string `json:"fullName"`
	Name          string `json:"name"`
	Owner         string `json:"owner"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"defaultBranch"`
	HTMLURL       string `json:"htmlUrl"`
}

// CodeGitHubReposHandler handles GET /api/code/github/repos?owner=.
func CodeGitHubReposHandler(w http.ResponseWriter, r *http.Request) {
	host, err := codeRequestGitHost(r.URL.Query().Get("host"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	tok, err := codeGitHubTokenFn(r, host)
	if err != nil || tok == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
		return
	}
	gh := codeGitHostConfig(host).WithToken(tok)
	owner := strings.TrimSpace(r.URL.Query().Get("owner"))
	if owner != "" && !codeGitHubLoginRe.MatchString(owner) {
		respondError(w, http.StatusBadRequest, "Invalid GitHub owner")
		return
	}
	isUser := true
	if owner != "" {
		owners, err := gh.Owners(r.Context())
		if errors.Is(err, githubclient.ErrUnauthorized) {
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
			return
		}
		if err != nil {
			slog.Warn("code github: owners", "error", err)
			respondError(w, http.StatusBadGateway, "could not list GitHub accounts")
			return
		}
		isUser = len(owners) > 0 && strings.EqualFold(owners[0].Login, owner)
	}
	repos, err := gh.ListRepos(r.Context(), owner, isUser)
	if errors.Is(err, githubclient.ErrUnauthorized) {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
		return
	}
	if err != nil {
		slog.Warn("code github: repos", "error", err)
		respondError(w, http.StatusBadGateway, "could not list GitHub repositories")
		return
	}
	out := make([]CodeGitHubRepoView, 0, len(repos))
	for _, rp := range repos {
		out = append(out, CodeGitHubRepoView{FullName: rp.FullName, Name: rp.Name, Owner: rp.Owner.Login, Private: rp.Private, DefaultBranch: rp.DefaultBranch, HTMLURL: rp.HTMLURL})
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeProjectImportHandler handles POST /api/code/projects/import.
func CodeProjectImportHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	var req struct {
		Owner  string `json:"owner"`
		Name   string `json:"name"`
		Branch string `json:"branch"`
		// Host is the GitHub server of the repository (default: the
		// server's default host).
		Host string `json:"host"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Owner, req.Name, req.Branch = strings.TrimSpace(req.Owner), strings.TrimSpace(req.Name), strings.TrimSpace(req.Branch)
	if !codeGitHubLoginRe.MatchString(req.Owner) {
		respondError(w, http.StatusBadRequest, "Invalid GitHub owner")
		return
	}
	if !codeRepoNameRe.MatchString(req.Name) || req.Name == "." || req.Name == ".." {
		respondError(w, http.StatusBadRequest, "Repository names may use letters, digits, '.', '-' and '_' (max 100)")
		return
	}
	if req.Branch != "" && !codeValidBranch(req.Branch) {
		respondError(w, http.StatusBadRequest, "Invalid branch name")
		return
	}
	host, err := codeRequestGitHost(req.Host)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	token, err := codeGitHubTokenFn(r, host)
	if err != nil || token == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
		return
	}
	if codeProjectExistsFor(r.Context(), ps, req.Owner, req.Name) {
		respondError(w, http.StatusConflict, "A project for "+req.Owner+"/"+req.Name+" already exists")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	repo, err := codeGitHostConfig(host).WithToken(token).GetRepo(ctx, req.Owner, req.Name)
	if errors.Is(err, githubclient.ErrUnauthorized) {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
		return
	}
	if errors.Is(err, githubclient.ErrNotFound) {
		respondError(w, http.StatusNotFound, "repository "+req.Owner+"/"+req.Name+" not found or no access")
		return
	}
	if err != nil {
		respondError(w, http.StatusBadGateway, "check repository: "+codeScrub(err.Error(), token))
		return
	}
	if err := codeValidCloneURL(host, repo.CloneURL); err != nil {
		slog.Warn("code import: unexpected clone URL", "host", host, "repo", req.Owner+"/"+req.Name)
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	branch := req.Branch
	if branch == "" && codeValidBranch(repo.DefaultBranch) {
		branch = repo.DefaultBranch
	}
	if branch == "" {
		branch = "main"
	}
	p := &store.CodeProject{
		Name: req.Name, RepoOwner: req.Owner, RepoName: req.Name,
		RepoURL: repo.HTMLURL, CloneURL: repo.CloneURL, Private: repo.Private,
		DefaultBranch: branch, Status: store.CodeProjectReady, CurrentEnv: 0,
		Source: store.CodeSourceImport, CreatedBy: effectiveUserID(r),
		Setup: store.CodeSetupState{GitHost: host},
	}
	if repo.Owner.Login != "" {
		p.RepoOwner = repo.Owner.Login
	}
	bundle, sha, ferr := codeHostFetchBundleFn(ctx, p.CloneURL, branch, token)
	if ferr != nil {
		p.Setup.RepoMap = &store.CodeRepoMap{Error: "fetch " + branch + ": " + codeScrub(ferr.Error(), token), ComputedAt: time.Now().UTC()}
	} else {
		p.Setup.RepoMap = codeRepoMapFromBundle(ctx, bundle, sha)
		_ = os.Remove(bundle)
		p.RemoteSHA = sha
		now := time.Now().UTC()
		p.CheckedAt = &now
	}
	if err := codeCreateProjectWithSlug(r.Context(), ps, p); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrCodeProjectExists) {
			status = http.StatusConflict
		}
		respondError(w, status, err.Error())
		return
	}
	respondJSON(w, http.StatusCreated, codeProjectView(r.Context(), ps, p, p.CreatedBy))
}

// codeSeedCheckout checks out p's default branch in a session that has no
// repository yet, from a daemon-fetched bundle (the token never enters the
// container), and links it to origin. A session that already has a
// checkout is left untouched.
func codeSeedCheckout(ctx context.Context, backend sandbox.Backend, ws string, p *store.CodeProject, sessionID, token string) error {
	if p.CloneURL == "" {
		return errors.New("project has no repository URL")
	}
	run := func(script string) (string, int, error) {
		res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
		if err != nil {
			return "", -1, err
		}
		if res == nil {
			return "", -1, errors.New("no exec result")
		}
		return string(res.Stdout) + string(res.Stderr), res.ExitCode, nil
	}
	if _, code, err := run("cd " + shellQuote(ws) + " 2>/dev/null && git rev-parse -q --verify HEAD >/dev/null 2>&1"); err == nil && code == 0 {
		return nil
	}
	if token == "" {
		return errors.New("Connect GitHub to check out the repository")
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	bundle, _, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, token)
	if err != nil {
		return fmt.Errorf("fetch %s: %s", branch, codeScrub(err.Error(), token))
	}
	defer os.Remove(bundle)
	f, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := backend.PushFile(ctx, sessionID, codeSeedBundlePath, f, 0o600); err != nil {
		return fmt.Errorf("copy the checkout into the session: %w", err)
	}
	b := shellQuote(branch)
	script := "set -e\nmkdir -p " + shellQuote(ws) + "\ncd " + shellQuote(ws) + "\n" +
		"git init -q\n" +
		"git fetch -q " + codeSeedBundlePath + " \"+refs/heads/\"" + b + "\":refs/remotes/origin/\"" + b + "\n" +
		"git checkout -q -B " + b + " \"refs/remotes/origin/\"" + b + "\n" +
		"rm -f " + codeSeedBundlePath + "\n"
	out, code, err := run(script)
	if err != nil {
		return fmt.Errorf("check out %s: %w", branch, err)
	}
	if code != 0 {
		return fmt.Errorf("check out %s failed (exit %d): %s", branch, code, strings.TrimSpace(out))
	}
	t := codeSyncTarget{backend: backend, ws: ws, sessionID: sessionID, project: p}
	if err := t.link(ctx); err != nil {
		slog.Info("code seed checkout: link origin", "session", sessionID, "error", err)
	}
	return nil
}

// CodeProjectCheckHandler handles POST /api/code/projects/{id}/check: check
// the default branch of a project with an environment now (rebuilding when
// its recipe or lockfiles changed).
func CodeProjectCheckHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	if !codeRequireProjectActor(w, r, p, true) {
		return
	}
	if codeRebuildable(p) {
		token, err := codeProjectToken(r, p)
		if err != nil || token == "" {
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(codeProjectGitHost(p)).Error())
			return
		}
		pool, err := codeSandboxPool(r)
		if err != nil {
			respondError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if err := codeRefreshProject(r.Context(), ps, pool, p, token); err != nil && !errors.Is(err, errCodeJobRunning) {
			respondError(w, http.StatusBadGateway, codeScrub(err.Error(), token))
			return
		}
	}
	if cur, err := ps.GetProject(r.Context(), p.ID); err == nil && cur != nil {
		p = cur
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}
