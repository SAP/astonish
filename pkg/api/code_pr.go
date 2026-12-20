package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
)

// Pull requests for project sessions.
//
// Like Push and Pull, the GitHub call runs on the daemon with the session
// owner's own token for the project's GitHub server; the container never
// sees it. Who may act:
//   - only the owner of the session (getCodeSessionMeta lists the caller's
//     own sessions; anyone else gets 404, the same as a missing session);
//   - only on the repository the session is bound to (owner/name come from
//     the project record, never from the request);
//   - only with the caller's token, so GitHub enforces the caller's own
//     permissions on that repository.
// The head branch is the container's checked-out branch, so a request
// cannot open a PR for a branch the session did not push.

const (
	codePRTitleMax = 256
	codePRBodyMax  = 64 << 10
)

// CodeGitPR is a pull request of a session's branch.
type CodeGitPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
	State  string `json:"state"`
	Draft  bool   `json:"draft,omitempty"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	// Created is true when this call opened the PR (false: it already existed).
	Created bool `json:"created"`
}

// CodeGitPRRequest is the body of POST /git/pr and the git_create_pr tool.
type CodeGitPRRequest struct {
	Title string `json:"title,omitempty" jsonschema:"Pull request title. Defaults to the last commit's subject."`
	Body  string `json:"body,omitempty" jsonschema:"Pull request description (markdown)."`
	Base  string `json:"base,omitempty" jsonschema:"Branch to merge into. Defaults to the project's default branch."`
	Draft bool   `json:"draft,omitempty" jsonschema:"Open the pull request as a draft."`
}

// codePRError is a pull request failure whose message is safe to show.
type codePRError struct {
	status int
	msg    string
}

func (e *codePRError) Error() string { return e.msg }

func codeValidPRBranch(b string) bool {
	return codeBranchNameRe.MatchString(b) && !strings.Contains(b, "..") && !strings.HasPrefix(b, "-") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".lock")
}

func (t codeSyncTarget) gh() *githubclient.Client {
	return codeGitHostConfig(codeProjectGitHost(t.project)).WithToken(t.token)
}

func codePRView(p *githubclient.Pull, created bool) *CodeGitPR {
	return &CodeGitPR{Number: p.Number, URL: p.HTMLURL, Title: p.Title, State: p.State, Draft: p.Draft, Head: p.Head.Ref, Base: p.Base.Ref, Created: created}
}

// findPR returns the open pull request whose head is branch of the project
// repository, or nil.
func (t codeSyncTarget) findPR(ctx context.Context, branch string) (*CodeGitPR, error) {
	pulls, err := t.gh().ListPulls(ctx, t.project.RepoOwner, t.project.RepoName, t.project.RepoOwner+":"+branch, "open")
	if err != nil {
		return nil, codeGitHubPRError(err, t.token)
	}
	for i := range pulls {
		if pulls[i].Head.Ref == branch {
			return codePRView(&pulls[i], false), nil
		}
	}
	return nil, nil
}

// codeGitHubPRError turns a GitHub API error into a user-facing one. A 401
// is returned as an auth failure (codeGitAuthFailed matches it).
func codeGitHubPRError(err error, token string) error {
	if errors.Is(err, githubclient.ErrUnauthorized) {
		return errors.New("GitHub: Authentication failed")
	}
	var ae *githubclient.APIError
	if errors.As(err, &ae) {
		msg := codeScrub(ae.Message, token)
		switch ae.Status {
		case http.StatusForbidden:
			return &codePRError{status: http.StatusForbidden, msg: "GitHub refused to open the pull request: " + msg + ". Your GitHub token, or the organization's access policy, does not allow this."}
		case http.StatusNotFound:
			return &codePRError{status: http.StatusForbidden, msg: "GitHub did not let your account open pull requests on this repository (not found or no access)."}
		case http.StatusUnprocessableEntity:
			return &codePRError{status: http.StatusConflict, msg: "GitHub rejected the pull request: " + msg}
		}
		return fmt.Errorf("GitHub: HTTP %d: %s", ae.Status, msg)
	}
	return fmt.Errorf("GitHub: %s", codeScrub(err.Error(), token))
}

// lastSubject is the subject of HEAD's commit ("" when unknown).
func (t codeSyncTarget) lastSubject(ctx context.Context) string {
	out, _, code, err := t.exec(ctx, "cd "+shellQuote(t.ws)+" && git log -1 --format=%s 2>/dev/null")
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// createPR pushes the current branch when needed (committing pending
// changes with the title) and opens a pull request into base, or returns
// the open one that already exists for the branch.
func (t codeSyncTarget) createPR(ctx context.Context, req CodeGitPRRequest) (*CodeGitPR, error) {
	title := strings.TrimSpace(req.Title)
	if len([]rune(title)) > codePRTitleMax {
		return nil, &codePRError{status: http.StatusBadRequest, msg: fmt.Sprintf("the title is longer than %d characters", codePRTitleMax)}
	}
	if len(req.Body) > codePRBodyMax {
		return nil, &codePRError{status: http.StatusBadRequest, msg: "the description is too long"}
	}
	base := strings.TrimSpace(req.Base)
	if base == "" {
		base = t.defaultBranch()
	}
	if !codeValidPRBranch(base) {
		return nil, &codePRError{status: http.StatusBadRequest, msg: "invalid base branch"}
	}
	st, err := t.status(ctx)
	if err != nil {
		return nil, err
	}
	branch := st.Branch
	if branch == "" || branch == "HEAD" {
		return nil, &codePRError{status: http.StatusConflict, msg: "check out a branch first (HEAD is detached)"}
	}
	if !codeValidPRBranch(branch) {
		return nil, &codePRError{status: http.StatusConflict, msg: "the current branch name cannot be used for a pull request"}
	}
	if branch == base {
		return nil, &codePRError{status: http.StatusConflict, msg: fmt.Sprintf("you are on %s: create a branch for your changes first, then open the pull request", base)}
	}
	if st.Dirty > 0 || st.Ahead > 0 || !st.Tracking {
		msg := title
		if msg == "" {
			msg = "Update from Astonish Code"
		}
		if _, err := t.push(ctx, msg); err != nil {
			return nil, err
		}
	}
	if existing, err := t.findPR(ctx, branch); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	if title == "" {
		title = t.lastSubject(ctx)
	}
	if title == "" {
		title = branch
	}
	p, err := t.gh().OpenPull(ctx, t.project.RepoOwner, t.project.RepoName, githubclient.NewPull{Head: branch, Base: base, Title: title, Body: req.Body, Draft: req.Draft})
	if err != nil {
		perr := codeGitHubPRError(err, t.token)
		var pe *codePRError
		if errors.As(perr, &pe) && pe.status == http.StatusConflict && strings.Contains(pe.msg, "already exists") {
			if existing, ferr := t.findPR(ctx, branch); ferr == nil && existing != nil {
				return existing, nil
			}
		}
		return nil, perr
	}
	return codePRView(p, true), nil
}

// codePRTarget resolves the caller's own session bound to a GitHub project.
func codePRTarget(w http.ResponseWriter, r *http.Request, needToken bool) (codeSyncTarget, bool) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return codeSyncTarget{}, false
	}
	t, ok := codeSyncTargetFor(w, r, m.ID, needToken)
	if !ok {
		return t, false
	}
	if t.project == nil || t.project.CloneURL == "" || t.project.RepoOwner == "" || t.project.RepoName == "" {
		respondError(w, http.StatusConflict, "Publish this session to GitHub first")
		return t, false
	}
	return t, true
}

// CodeGitPRGetHandler handles GET /api/code/sessions/{id}/git/pr: the open
// pull request of the session's current branch ({"pr": null} when none or
// GitHub is not connected).
func CodeGitPRGetHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := codePRTarget(w, r, false)
	if !ok {
		return
	}
	if tok, err := codeProjectToken(r, t.project); err == nil && tok != "" {
		t.token = tok
	} else {
		respondJSON(w, http.StatusOK, map[string]any{"pr": nil})
		return
	}
	if state, _ := t.backend.SessionState(r.Context(), t.sessionID); state != sandbox.SessionStateRunning {
		respondJSON(w, http.StatusOK, map[string]any{"pr": nil})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeExecTimeout)
	defer cancel()
	st, err := t.status(ctx)
	if err != nil || st.Branch == "" || st.Branch == "HEAD" || st.Branch == t.defaultBranch() || !codeValidPRBranch(st.Branch) {
		respondJSON(w, http.StatusOK, map[string]any{"pr": nil})
		return
	}
	pr, err := t.findPR(ctx, st.Branch)
	if err != nil {
		respondJSON(w, http.StatusOK, map[string]any{"pr": nil, "error": err.Error()})
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"pr": pr})
}

// CodeGitPRCreateHandler handles POST /api/code/sessions/{id}/git/pr.
func CodeGitPRCreateHandler(w http.ResponseWriter, r *http.Request) {
	var req CodeGitPRRequest
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codePRBodyMax+8<<10)).Decode(&req); err != nil && err.Error() != "EOF" {
			respondError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	t, ok := codePRTarget(w, r, true)
	if !ok {
		return
	}
	if !codeRequireRunning(w, r, t) {
		return
	}
	codeTouchActivity(r, t.sessionID)
	ctx, cancel := context.WithTimeout(r.Context(), codeSyncTimeout)
	defer cancel()
	unlock := codeSyncLock(t.sessionID)
	defer unlock()
	if err := t.link(ctx); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	pr, err := t.createPR(ctx, req)
	if err != nil {
		if codeGitAuthFailed(err) {
			host := codeProjectGitHost(t.project)
			codeGitHubClearHost(r.Context(), codeGitHubCredStore(r), host)
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
			return
		}
		var pe *codePRError
		if errors.As(err, &pe) {
			respondError(w, pe.status, pe.msg)
			return
		}
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	status := http.StatusOK
	if pr.Created {
		status = http.StatusCreated
	}
	respondJSON(w, status, map[string]any{"pr": pr})
}

// CreatePR is the git_create_pr tool.
func (s *CodeGitAgentSync) CreatePR(ctx context.Context, req CodeGitPRRequest) (*CodeGitPR, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if s.target.project.RepoOwner == "" || s.target.project.RepoName == "" {
		return nil, errors.New("this session's project has no GitHub repository")
	}
	unlock := codeSyncLock(s.target.sessionID)
	defer unlock()
	if err := s.target.link(ctx); err != nil {
		return nil, err
	}
	pr, err := s.target.createPR(ctx, req)
	if err != nil && codeGitAuthFailed(err) {
		return nil, errors.New("GitHub rejected the saved sign-in. Tell the user to click Connect GitHub in the session header, then ask again")
	}
	return pr, err
}
