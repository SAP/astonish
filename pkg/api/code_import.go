package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/session"
)

// Code Cloud import (P3): bring an existing GitHub repository in as a
// project. The import pipeline clones the default branch into an onboarding
// session, makes the environment reproducible (existing recipe, deterministic
// detection, or one agent turn), pushes only .astonish/ to an onboarding
// branch, proves it in a clean container, opens a pull request and waits for
// it to be merged before the project becomes ready.

const (
	codeOnboardingBranch  = "astonish/onboarding"
	codeImportBundlePath  = "/tmp/astonish-import.bundle"
	codeOnboardTurnBudget = 20 * time.Minute
	codeMergeCheckEvery   = 15 * time.Second
)

var codeBranchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

// codeValidBranch reports whether b is a safe branch name.
func codeValidBranch(b string) bool {
	return codeBranchRe.MatchString(b) && !strings.HasPrefix(b, "-") && !strings.Contains(b, "..") &&
		!strings.HasPrefix(b, "/") && !strings.HasSuffix(b, "/")
}

// codeOnboardTurnFn runs one agent turn in the onboarding session (test seam).
var codeOnboardTurnFn = codeRunAgentTurn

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
	tok, err := codeGitHubTokenFn(r)
	if err != nil || tok == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
		return
	}
	gh := codeGitHubConfig().WithToken(tok)
	owner := strings.TrimSpace(r.URL.Query().Get("owner"))
	if owner != "" && !codeGitHubLoginRe.MatchString(owner) {
		respondError(w, http.StatusBadRequest, "Invalid GitHub owner")
		return
	}
	isUser := true
	if owner != "" {
		owners, err := gh.Owners(r.Context())
		if errors.Is(err, githubclient.ErrUnauthorized) {
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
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
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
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
	token, err := codeGitHubTokenFn(r)
	if err != nil || token == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
		return
	}
	if codeProjectExistsFor(r.Context(), ps, req.Owner, req.Name) {
		respondError(w, http.StatusConflict, "A project for "+req.Owner+"/"+req.Name+" already exists")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if req.Branch == "" {
		// Default to the repository's default branch; an unreachable repo
		// fails the connect step with a clear message.
		if repo, err := codeGitHubConfig().WithToken(token).GetRepo(r.Context(), req.Owner, req.Name); err == nil && codeValidBranch(repo.DefaultBranch) {
			req.Branch = repo.DefaultBranch
		}
	}
	userID := effectiveUserID(r)
	p := &store.CodeProject{
		Name: req.Name, RepoOwner: req.Owner, RepoName: req.Name,
		DefaultBranch: req.Branch, Private: true, Status: store.CodeProjectPublishing,
		Source: store.CodeSourceImport, CreatedBy: userID,
		Publish: store.CodePublishState{Kind: store.CodeJobImport, Steps: codePendingSteps(store.CodeJobImport), TargetVersion: 1, Reason: "Initial (import)"},
	}
	if err := codeCreateProjectWithSlug(r.Context(), ps, p); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrCodeProjectExists) {
			status = http.StatusConflict
		}
		respondError(w, status, err.Error())
		return
	}
	meta, err := codeCreateChatSession(r, "Onboard "+req.Owner+"/"+req.Name)
	if err != nil {
		_ = ps.DeleteProject(r.Context(), p.ID)
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := ps.BindSession(r.Context(), &store.CodeSessionBinding{SessionID: meta.ID, ProjectID: p.ID, Role: store.CodeSessionOrigin, UserID: userID}); err != nil {
		_ = ps.DeleteProject(r.Context(), p.ID)
		codeDeleteChatSession(r, meta.ID)
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	p.OriginSessionID = meta.ID
	if err := ps.UpdateProject(r.Context(), p); err != nil {
		_ = ps.DeleteProject(r.Context(), p.ID)
		codeDeleteChatSession(r, meta.ID)
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jctx, started := codeJobStart(p.ID, r.Context())
	if !started {
		respondError(w, http.StatusConflict, errCodeJobRunning.Error())
		return
	}
	job := codeNewJob(r, ps, pool, p.ID, token)
	job.kind = store.CodeJobImport
	go job.run(jctx)
	respondJSON(w, http.StatusAccepted, codeProjectView(r.Context(), ps, p, userID))
}

// codeDeleteChatSession removes a chat session created for a failed import.
func codeDeleteChatSession(r *http.Request, id string) {
	svc, _ := codeSessionServices(r)
	if svc == nil {
		return
	}
	if err := svc.Delete(r.Context(), &session.DeleteRequest{AppName: CodeCloudAppName, UserID: effectiveUserID(r), SessionID: id}); err != nil {
		slog.Warn("code import: delete onboarding session", "session", id, "error", err)
	}
}

// codeMergeChecks rate-limits merge-gate checks triggered by project polls.
var codeMergeChecks sync.Map // project ID -> time.Time

// codeMaybeCheckMergeGate checks an awaiting project's PR in the
// background, at most every codeMergeCheckEvery, when the caller created it.
func codeMaybeCheckMergeGate(r *http.Request, ps store.CodeProjectStore, p *store.CodeProject) {
	if p.Status != store.CodeProjectAwaitingMerge || p.CreatedBy == "" || p.CreatedBy != effectiveUserID(r) || codeJobRunning(p.ID) {
		return
	}
	now := time.Now()
	if last, ok := codeMergeChecks.Load(p.ID); ok && now.Sub(last.(time.Time)) < codeMergeCheckEvery {
		return
	}
	codeMergeChecks.Store(p.ID, now)
	token, err := codeGitHubTokenFn(r)
	if err != nil || token == "" {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	go func() {
		ctx, cancel := context.WithTimeout(ctx, codeShortStepTimeout)
		defer cancel()
		if err := codeCheckMergeGate(ctx, ps, pool, p, token, p.CreatedBy); err != nil && !errors.Is(err, errCodeJobRunning) {
			slog.Info("code import: merge check", "project", p.ID, "error", codeScrub(err.Error(), token))
		}
	}()
}

// codeCheckMergeGate resumes an awaiting_merge project once its onboarding PR
// is merged (only merge and publish then run), fails it when the PR was
// closed without merging, and does nothing while the PR is open.
func codeCheckMergeGate(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, token, author string) error {
	if p.Status != store.CodeProjectAwaitingMerge {
		return nil
	}
	if codeJobRunning(p.ID) {
		return errCodeJobRunning
	}
	if p.Publish.PRNumber > 0 {
		pr, err := codeGitHubConfig().WithToken(token).GetPull(ctx, p.RepoOwner, p.RepoName, p.Publish.PRNumber)
		if err != nil {
			return fmt.Errorf("check PR #%d: %w", p.Publish.PRNumber, err)
		}
		if !pr.Merged {
			if pr.State != "closed" {
				return nil
			}
			now := time.Now().UTC()
			cur, err := ps.GetProject(ctx, p.ID)
			if err != nil {
				return err
			}
			cur.Publish.Steps = codeNormalizedSteps(store.CodeJobImport, cur.Publish.Steps)
			for i := range cur.Publish.Steps {
				if cur.Publish.Steps[i].ID == store.CodeStepMerge {
					cur.Publish.Steps[i].Status, cur.Publish.Steps[i].FinishedAt, cur.Publish.Steps[i].Error = store.CodeStepFailed, &now, codePRClosedMsg
				}
			}
			cur.Status = store.CodeProjectFailed
			return ps.UpdateProject(ctx, cur)
		}
	}
	jctx, started := codeJobStart(p.ID, ctx)
	if !started {
		return errCodeJobRunning
	}
	job := codeNewJobCtx(ctx, ps, pool, p.ID, token, author)
	job.kind = store.CodeJobImport
	go job.run(jctx)
	return nil
}

// CodeProjectCheckHandler handles POST /api/code/projects/{id}/check: check
// the onboarding PR of an awaiting project, or the default branch of a
// published one (rebuilding when its recipe or lockfiles changed), now.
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
	if p.Status == store.CodeProjectAwaitingMerge || codeRebuildable(p) {
		token, err := codeGitHubTokenFn(r)
		if err != nil || token == "" {
			respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
			return
		}
		pool, err := codeSandboxPool(r)
		if err != nil {
			respondError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if p.Status == store.CodeProjectAwaitingMerge {
			codeMergeChecks.Store(p.ID, time.Now())
			err = codeCheckMergeGate(r.Context(), ps, pool, p, token, effectiveUserID(r))
		} else {
			codeRefreshEvaluated.Delete(p.ID)
			err = codeRefreshProject(r.Context(), ps, pool, p, token)
		}
		if err != nil && !errors.Is(err, errCodeJobRunning) {
			respondError(w, http.StatusBadGateway, codeScrub(err.Error(), token))
			return
		}
	}
	if cur, err := ps.GetProject(r.Context(), p.ID); err == nil && cur != nil {
		p = cur
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

const codePRClosedMsg = "The onboarding PR was closed without merging. Reopen it or delete the project."

// stepConnect resolves the repository and records its URLs.
func (j *codeJob) stepConnect(ctx context.Context, p *store.CodeProject, log func(string)) error {
	repo, err := j.gh.WithToken(j.token).GetRepo(ctx, p.RepoOwner, p.RepoName)
	if errors.Is(err, githubclient.ErrNotFound) {
		return fmt.Errorf("repository %s/%s not found or no access", p.RepoOwner, p.RepoName)
	}
	if err != nil {
		return fmt.Errorf("check repository: %w", err)
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = repo.DefaultBranch
	}
	if branch == "" {
		branch = "main"
	}
	_, err = j.update(ctx, func(cur *store.CodeProject) {
		cur.RepoURL, cur.CloneURL, cur.Private, cur.DefaultBranch = repo.HTMLURL, repo.CloneURL, repo.Private, branch
	})
	log("Connected " + repo.FullName + " (" + branch + ")")
	return err
}

// stepClone boots the onboarding session from @base and checks out the
// default branch from a daemon-fetched bundle (no credentials in the
// container).
func (j *codeJob) stepClone(ctx context.Context, p *store.CodeProject, log func(string)) error {
	if j.req == nil {
		return errors.New("the onboarding session can only be started from a request; Retry from the project page")
	}
	if p.OriginSessionID == "" {
		return errors.New("project has no onboarding session")
	}
	log("Starting the onboarding session")
	if err := codeProvision(ctx, j.req, j.pool, p.OriginSessionID); err != nil {
		return fmt.Errorf("start onboarding session: %w", err)
	}
	branch := j.branch(p)
	log("Fetching " + p.RepoOwner + "/" + p.RepoName + " (" + branch + ")")
	bundle, sha, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, j.token)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", branch, err)
	}
	defer os.Remove(bundle)
	f, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := j.backend.PushFile(ctx, p.OriginSessionID, codeImportBundlePath, f, 0o600); err != nil {
		return fmt.Errorf("copy the checkout into the session: %w", err)
	}
	b := shellQuote(branch)
	script := "set -e\ncd " + shellQuote(j.ws) + "\n" +
		"git init -q\n" +
		"git fetch -q " + codeImportBundlePath + " \"+refs/heads/\"" + b + "\":refs/remotes/origin/\"" + b + "\n" +
		"git checkout -q -B " + b + " \"refs/remotes/origin/\"" + b + "\n" +
		"rm -f " + codeImportBundlePath + "\n"
	out, code, err := j.execOut(ctx, p.OriginSessionID, script)
	if err != nil {
		return fmt.Errorf("check out %s: %w", branch, err)
	}
	if code != 0 {
		return fmt.Errorf("check out %s failed (exit %d): %s", branch, code, strings.TrimSpace(out))
	}
	t := codeSyncTarget{backend: j.backend, ws: j.ws, sessionID: p.OriginSessionID, project: p}
	if err := t.link(ctx); err != nil {
		log("Could not link the checkout to origin: " + err.Error())
	}
	_, err = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.CommitSHA = sha })
	log("Checked out " + branch + " at " + sha)
	return err
}

// ensureOrigin resumes the onboarding session container when the job was
// started from a request (retry after a pause or daemon restart).
func (j *codeJob) ensureOrigin(ctx context.Context, p *store.CodeProject) error {
	if j.req == nil || j.pool == nil || p.OriginSessionID == "" {
		return nil
	}
	if err := codeProvision(ctx, j.req, j.pool, p.OriginSessionID); err != nil {
		return fmt.Errorf("resume the onboarding session: %w", err)
	}
	return nil
}

// codeWorkspaceFiles lists the onboarding checkout (tracked, untracked and
// everything under .astonish) and returns a reader for workspace paths.
func (j *codeJob) codeWorkspaceFiles(ctx context.Context, sessionID string) (map[string]bool, func(string) ([]byte, error), error) {
	script := "cd " + shellQuote(j.ws) + " && { git ls-files -co --exclude-standard 2>/dev/null; ls -1A .astonish 2>/dev/null | sed 's|^|.astonish/|'; }"
	out, code, err := j.execOut(ctx, sessionID, script)
	if err != nil {
		return nil, nil, err
	}
	if code != 0 {
		return nil, nil, fmt.Errorf("list the workspace (exit %d)", code)
	}
	files := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files[line] = true
		}
	}
	read := func(path string) ([]byte, error) {
		rc, err := j.backend.PullFile(ctx, sessionID, j.ws+"/"+path)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(io.LimitReader(rc, codeBundleFileLimit))
	}
	return files, read, nil
}

// codeOnboardedRecipe returns the workspace recipe when both env.yaml and the
// start script are present and valid.
func codeOnboardedRecipe(files map[string]bool, read func(string) ([]byte, error)) (*envbuilder.Recipe, error) {
	if !files[envbuilder.RecipePath] {
		return nil, fmt.Errorf("%s is missing", envbuilder.RecipePath)
	}
	raw, err := read(envbuilder.RecipePath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", envbuilder.RecipePath, err)
	}
	r, err := envbuilder.ParseRecipe(raw)
	if err != nil {
		return nil, err
	}
	start := r.Start
	if start == "" {
		start = envbuilder.StartScript
	}
	if !files[start] {
		return nil, fmt.Errorf("%s is missing", start)
	}
	return r, nil
}

// stepOnboard makes the environment reproducible: an existing recipe is
// used as is; a start script alone is codified deterministically; otherwise
// the onboarding agent writes .astonish/env.yaml and the start script.
func (j *codeJob) stepOnboard(ctx context.Context, p *store.CodeProject, log func(string)) error {
	if err := j.ensureOrigin(ctx, p); err != nil {
		return err
	}
	files, read, err := j.codeWorkspaceFiles(ctx, p.OriginSessionID)
	if err != nil {
		return err
	}
	if _, err := codeOnboardedRecipe(files, read); err == nil {
		log("Repository already defines its environment (" + envbuilder.RecipePath + ")")
		return nil
	}
	if files[envbuilder.StartScript] {
		r := envbuilder.Detect(files, read)
		if envbuilder.DetectRunnable(r) {
			raw, err := r.Marshal()
			if err != nil {
				return err
			}
			if err := j.backend.PushFile(ctx, p.OriginSessionID, j.ws+"/"+envbuilder.RecipePath, bytes.NewReader(raw), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", envbuilder.RecipePath, err)
			}
			log("Synthesized " + envbuilder.RecipePath + " from the repository (no agent needed)")
			log(string(raw))
			return nil
		}
	}
	if j.req == nil {
		return errors.New("the onboarding agent can only run from a request; Retry from the project page")
	}
	log("Asking the onboarding agent to set up the environment (open the onboarding session to watch)")
	reply, err := codeOnboardTurnFn(ctx, j.req, p.OriginSessionID, CodeCloudOnboardingPrompt(p.RepoOwner+"/"+p.RepoName, j.branch(p)))
	note := codeTailString(j.scrub(reply))
	_, _ = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.OnboardNote = note })
	if err != nil {
		return fmt.Errorf("onboarding agent: %w", err)
	}
	if note != "" {
		log(note)
	}
	files, read, err = j.codeWorkspaceFiles(ctx, p.OriginSessionID)
	if err != nil {
		return err
	}
	if _, err := codeOnboardedRecipe(files, read); err != nil {
		return fmt.Errorf("The onboarding agent did not produce a valid %s: %v", envbuilder.RecipePath, err)
	}
	log("The onboarding agent wrote " + envbuilder.RecipePath)
	return nil
}

// stepBranch commits only .astonish/ onto the onboarding branch and pushes
// it from the host. When the repository already has everything, the default
// branch tip is built as is and no PR is opened.
func (j *codeJob) stepBranch(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if err := j.ensureOrigin(ctx, p); err != nil {
		return err
	}
	base := j.branch(p)
	bundle, sha, err := codeCommitPathsAndBundleFn(ctx, j.backend, p.OriginSessionID, j.ws, codeOnboardingBranch, base, []string{".astonish"}, "Add Astonish environment (.astonish/)")
	if errors.Is(err, errCodeNoChanges) {
		log("No changes to .astonish/; building " + base + " as is (no onboarding PR needed)")
		bundle, sha, err = codeHostFetchBundleFn(ctx, p.CloneURL, base, j.token)
		if err != nil {
			return fmt.Errorf("fetch %s: %w", base, err)
		}
		st.setBundle(bundle)
		_, err = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.CommitSHA, cur.Publish.PRBranch = sha, "" })
		p.Publish.CommitSHA = sha
		return err
	}
	if err != nil {
		return err
	}
	st.setBundle(bundle)
	log("Commit " + sha)
	log("Pushing " + codeOnboardingBranch + " to " + p.RepoOwner + "/" + p.RepoName)
	// Force only on the branch Astonish owns.
	if err := codeHostPushFn(ctx, bundle, p.CloneURL, codeOnboardingBranch, j.token, true); err != nil {
		return err
	}
	_, err = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.CommitSHA, cur.Publish.PRBranch = sha, codeOnboardingBranch })
	p.Publish.CommitSHA, p.Publish.PRBranch = sha, codeOnboardingBranch
	return err
}

// stepPR opens (or finds) the onboarding pull request.
func (j *codeJob) stepPR(ctx context.Context, p *store.CodeProject, log func(string)) error {
	if p.Publish.PRBranch == "" {
		log("No onboarding PR needed")
		return nil
	}
	if p.Publish.PRNumber > 0 {
		log(fmt.Sprintf("Onboarding PR #%d: %s", p.Publish.PRNumber, p.Publish.PRURL))
		return nil
	}
	gh := j.gh.WithToken(j.token)
	body := "Astonish Code Cloud onboarding.\n\nThis PR adds only `.astonish/`:\n\n" +
		"- `.astonish/env.yaml` — how to build this project's environment\n" +
		"- `.astonish/start-services.sh` — how to start its services\n\n" +
		"Astonish built this environment in a clean container from commit " + p.Publish.CommitSHA + " and proved it boots. " +
		"Merge it to finish setting up the project; new sessions start from the proven environment."
	pr, err := gh.CreatePull(ctx, p.RepoOwner, p.RepoName, codeOnboardingBranch, j.branch(p), "Astonish: onboard environment", body)
	var apiErr *githubclient.APIError
	if err != nil && errors.As(err, &apiErr) && apiErr.Status == http.StatusUnprocessableEntity {
		pulls, lerr := gh.ListPulls(ctx, p.RepoOwner, p.RepoName, p.RepoOwner+":"+codeOnboardingBranch, "open")
		if lerr == nil && len(pulls) > 0 {
			pr, err = &pulls[0], nil
		}
	}
	if err != nil {
		return fmt.Errorf("open the onboarding PR: %w", err)
	}
	_, err = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.PRNumber, cur.Publish.PRURL = pr.Number, pr.HTMLURL })
	p.Publish.PRNumber, p.Publish.PRURL = pr.Number, pr.HTMLURL
	log(fmt.Sprintf("Opened PR #%d: %s", pr.Number, pr.HTMLURL))
	return err
}

// stepMerge is the required merge gate.
func (j *codeJob) stepMerge(ctx context.Context, p *store.CodeProject, log func(string)) error {
	if p.Publish.PRNumber == 0 {
		log("No onboarding PR to merge")
		return nil
	}
	pr, err := j.gh.WithToken(j.token).GetPull(ctx, p.RepoOwner, p.RepoName, p.Publish.PRNumber)
	if err != nil {
		return fmt.Errorf("check PR #%d: %w", p.Publish.PRNumber, err)
	}
	switch {
	case pr.Merged:
		log(fmt.Sprintf("PR #%d is merged", pr.Number))
		return nil
	case pr.State == "closed":
		return errors.New(codePRClosedMsg)
	default:
		log(fmt.Sprintf("Waiting for PR #%d to be merged: %s", pr.Number, pr.HTMLURL))
		return errCodeAwaitingMerge
	}
}

// codeTurnRecorder captures the SSE stream of an in-process chat turn,
// keeping the tail of the agent's text and the last error event.
type codeTurnRecorder struct {
	header http.Header
	mu     sync.Mutex
	buf    bytes.Buffer
	text   strings.Builder
	errMsg string
}

func (c *codeTurnRecorder) Header() http.Header {
	if c.header == nil {
		c.header = http.Header{}
	}
	return c.header
}
func (c *codeTurnRecorder) WriteHeader(int) {}
func (c *codeTurnRecorder) Flush()          {}

func (c *codeTurnRecorder) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.Write(b)
	for {
		raw := c.buf.Bytes()
		i := bytes.Index(raw, []byte("\n\n"))
		if i < 0 {
			break
		}
		c.event(string(raw[:i]))
		c.buf.Next(i + 2)
	}
	if c.buf.Len() > 1<<20 {
		c.buf.Reset()
	}
	return len(b), nil
}

func (c *codeTurnRecorder) event(block string) {
	var name, data string
	for _, line := range strings.Split(block, "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data += strings.TrimPrefix(line, "data: ")
		}
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(data), &payload)
	switch name {
	case "text":
		if s, ok := payload["text"].(string); ok {
			c.text.WriteString(s)
			if c.text.Len() > 64<<10 {
				tail := c.text.String()[c.text.Len()-32<<10:]
				c.text.Reset()
				c.text.WriteString(tail)
			}
		}
	case "error":
		if s, ok := payload["error"].(string); ok {
			c.errMsg = s
		} else {
			c.errMsg = data
		}
	}
}

func (c *codeTurnRecorder) result() (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String(), c.errMsg
}

// codeRunAgentTurn runs one Code Cloud chat turn in sessionID (as the
// request's user, auto-approving tool calls: the turn executes inside the
// session's isolated container) and returns the tail of the agent's reply.
func codeRunAgentTurn(ctx context.Context, base *http.Request, sessionID, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, codeOnboardTurnBudget)
	defer cancel()
	body, err := json.Marshal(StudioChatRequest{SessionID: sessionID, Message: prompt, AppName: CodeCloudAppName, AutoApprove: true})
	if err != nil {
		return "", err
	}
	req := base.Clone(ctx)
	req.Method = http.MethodPost
	req.URL.Path, req.URL.RawQuery, req.RequestURI = "/api/studio/chat", "", ""
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header = base.Header.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	rec := &codeTurnRecorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		StudioChatHandler(rec, req)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		if runner := getChatRunnerRegistry().Get(sessionID); runner != nil && !runner.IsDone() {
			runner.Stop()
		}
		<-done
	}
	// The handler may return when the request context ends while the
	// runner still works: wait for it to finish within the budget.
	for {
		runner := getChatRunnerRegistry().Get(sessionID)
		if runner == nil || runner.IsDone() || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Second)
	}
	text, errMsg := rec.result()
	if ctx.Err() != nil {
		return text, fmt.Errorf("the onboarding agent did not finish in %s", codeOnboardTurnBudget)
	}
	if errMsg != "" {
		return text, errors.New(errMsg)
	}
	return text, nil
}
