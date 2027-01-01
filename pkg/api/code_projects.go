package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud projects (P2): publish a standalone session to GitHub, build and
// prove a project environment template, and start project sessions from it.
//
// The publish pipeline is a server-side job. Every step transition is
// persisted to CodeProject.Publish; the UI polls GET /api/code/projects/{id}.
// The GitHub token stays on the daemon: containers only ever see git bundles.

const (
	codeProjectStoreMissing = "Code projects require a team store"
	codeStepTimeout         = 25 * time.Minute
	codeShortStepTimeout    = 2 * time.Minute
)

var (
	codeRepoNameRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	codeGitHubLoginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
)

// Test seams. Production values are the real implementations.
var (
	codeGitHubTokenFn     = codeGitHubTokenForHost
	codeCommitAndBundleFn = codeCommitAndBundle
	codeHostPushFn        = codeHostPush
	codeHostFetchBundleFn = codeHostFetchBundle
	codePersistTemplateFn = func(ctx context.Context, scope store.SandboxTemplateScope, owner, slug, name string, art *sandbox.TemplateArtifact) error {
		pb := getPlatformBackend()
		if pb == nil || art == nil {
			return nil
		}
		_, err := persistTemplateArtifact(ctx, pb, scope, owner, slug, name, art)
		return err
	}
)

// codeProjectJobs tracks running publish jobs (one per project).
var codeProjectJobs = struct {
	sync.Mutex
	running map[string]*codeRunningJob
}{running: map[string]*codeRunningJob{}}

// codeRunningJob lets Cancel stop a publish and wait for it to unwind.
type codeRunningJob struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// codeJobStart registers a publish job for id and returns its context,
// detached from the request but cancellable through codeJobCancel. The
// cancel func is registered atomically with the job, so a Cancel issued
// right after the handler returns is never lost. Returns false when a job
// for id is already running.
func codeJobStart(id string, parent context.Context) (context.Context, bool) {
	codeProjectJobs.Lock()
	defer codeProjectJobs.Unlock()
	if codeProjectJobs.running[id] != nil {
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	codeProjectJobs.running[id] = &codeRunningJob{cancel: cancel, done: make(chan struct{})}
	return ctx, true
}

func codeJobDone(id string) {
	codeProjectJobs.Lock()
	if j := codeProjectJobs.running[id]; j != nil {
		j.cancel()
		close(j.done)
	}
	delete(codeProjectJobs.running, id)
	codeProjectJobs.Unlock()
}

func codeJobRunning(id string) bool {
	codeProjectJobs.Lock()
	defer codeProjectJobs.Unlock()
	return codeProjectJobs.running[id] != nil
}

// codeJobCancel stops a running publish and waits (up to wait) for it to
// finish cleaning up (builder/prover containers are destroyed by their
// defers). Returns false when no job was running.
func codeJobCancel(id string, wait time.Duration) bool {
	codeProjectJobs.Lock()
	j := codeProjectJobs.running[id]
	codeProjectJobs.Unlock()
	if j == nil {
		return false
	}
	j.cancel()
	select {
	case <-j.done:
	case <-time.After(wait):
	}
	return true
}

const codeCancelledMsg = "Cancelled"

// CodeProjectStepView is the API view of one pipeline step.
type CodeProjectStepView struct {
	ID         store.CodeStepID     `json:"id"`
	Status     store.CodeStepStatus `json:"status"`
	StartedAt  *time.Time           `json:"startedAt,omitempty"`
	FinishedAt *time.Time           `json:"finishedAt,omitempty"`
	Log        string               `json:"log,omitempty"`
	Error      string               `json:"error,omitempty"`
}

// CodeProjectEnvView summarizes the current environment version.
type CodeProjectEnvView struct {
	Version   int        `json:"version"`
	SizeBytes int64      `json:"sizeBytes"`
	ProvenAt  *time.Time `json:"provenAt,omitempty"`
	CommitSHA string     `json:"commitSha,omitempty"`
}

// CodeProjectEnvVersionView is the API view of one env version.
type CodeProjectEnvVersionView struct {
	Version   int                 `json:"version"`
	Status    store.CodeEnvStatus `json:"status"`
	CommitSHA string              `json:"commitSha,omitempty"`
	SizeBytes int64               `json:"sizeBytes"`
	Reason    string              `json:"reason,omitempty"`
	ProvenAt  *time.Time          `json:"provenAt,omitempty"`
	CreatedAt string              `json:"createdAt"`
	// ProofLog is the scrubbed log of the fresh-container proof.
	ProofLog string `json:"proofLog,omitempty"`
}

// CodeProjectSetupView is the setup section of a project: the repo map and
// the optional setup steps.
type CodeProjectSetupView struct {
	RepoMap *store.CodeRepoMap  `json:"repoMap,omitempty"`
	Steps   []CodeSetupStepView `json:"steps"`
}

// CodeSetupStepView is the API view of one setup step.
type CodeSetupStepView struct {
	ID          store.CodeSetupStepID `json:"id"`
	Title       string                `json:"title"`
	Status      store.CodeSetupStatus `json:"status"`
	Advice      string                `json:"advice"`
	Reason      string                `json:"reason"`
	SessionID   string                `json:"sessionId,omitempty"`
	StartedAt   *time.Time            `json:"startedAt,omitempty"`
	CompletedAt *time.Time            `json:"completedAt,omitempty"`
	Note        string                `json:"note,omitempty"`
	// Branch is the step session's own branch; PRURL the pull request
	// Save opened for it.
	Branch   string `json:"branch,omitempty"`
	PRNumber int    `json:"prNumber,omitempty"`
	PRURL    string `json:"prUrl,omitempty"`
}

// CodeProjectResponse is the API view of a project.
type CodeProjectResponse struct {
	ID              string                      `json:"id"`
	Slug            string                      `json:"slug"`
	Name            string                      `json:"name"`
	RepoOwner       string                      `json:"repoOwner"`
	RepoName        string                      `json:"repoName"`
	RepoURL         string                      `json:"repoUrl"`
	CloneURL        string                      `json:"cloneUrl,omitempty"`
	DefaultBranch   string                      `json:"defaultBranch"`
	Private         bool                        `json:"private"`
	CurrentEnv      int                         `json:"currentEnv"`
	Status          store.CodeProjectStatus     `json:"status"`
	Steps           []CodeProjectStepView       `json:"steps"`
	OriginSessionID string                      `json:"originSessionId,omitempty"`
	Sessions        []string                    `json:"sessions"`
	Env             *CodeProjectEnvView         `json:"env,omitempty"`
	Source          store.CodeProjectSource     `json:"source"`
	Pipeline        store.CodeJobKind           `json:"pipeline"`
	Envs            []CodeProjectEnvVersionView `json:"envs"`
	RemoteSHA       string                      `json:"remoteSha,omitempty"`
	// Behind reports that the default branch moved since the current
	// environment's commit (information only; nothing rebuilds).
	Behind    bool                 `json:"behind"`
	CheckedAt *time.Time           `json:"checkedAt,omitempty"`
	Reason    string               `json:"reason,omitempty"`
	Setup     CodeProjectSetupView `json:"setup"`
	// PinnedTargets are the Makefile targets pinned to the session header.
	PinnedTargets []string `json:"pinnedTargets"`
	// GitHost is the GitHub server of the repository (normalized web URL).
	GitHost string `json:"gitHost"`
	// Resources is the project's session sizing.
	Resources CodeProjectResourcesView `json:"resources"`
	// Process is the project's process settings (documents folder).
	Process   CodeProjectProcessView `json:"process"`
	CreatedAt string                 `json:"createdAt"`
	UpdatedAt string                 `json:"updatedAt"`
}

func codeProjectView(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject, userID string) CodeProjectResponse {
	out := CodeProjectResponse{
		ID: p.ID, Slug: p.Slug, Name: p.Name, RepoOwner: p.RepoOwner, RepoName: p.RepoName,
		RepoURL: p.RepoURL, CloneURL: p.CloneURL, DefaultBranch: p.DefaultBranch, Private: p.Private,
		CurrentEnv: p.CurrentEnv, Status: p.Status, OriginSessionID: p.OriginSessionID,
		Steps: []CodeProjectStepView{}, Sessions: []string{}, Envs: []CodeProjectEnvVersionView{},
		Source: p.Source, Pipeline: p.Publish.EffectiveKind(), RemoteSHA: p.RemoteSHA, CheckedAt: p.CheckedAt,
		Reason:    p.Publish.Reason,
		CreatedAt: p.CreatedAt.Format(time.RFC3339), UpdatedAt: p.UpdatedAt.Format(time.RFC3339),
	}
	if out.Source == "" {
		out.Source = store.CodeSourcePublish
	}
	out.Setup = codeSetupView(ctx, ps, p)
	out.PinnedTargets = append([]string{}, codePinnedTargets(p)...)
	out.GitHost = codeProjectGitHost(p)
	out.Resources = codeResourcesView(ctx, p, codeCurrentPool())
	out.Process = codeProjectProcessView(p)
	// Projects that never ran a job (imports) have no pipeline to show.
	var steps []store.CodePublishStep
	if len(p.Publish.Steps) > 0 {
		steps = codeNormalizedSteps(p.Publish.EffectiveKind(), p.Publish.Steps)
	}
	for _, s := range steps {
		out.Steps = append(out.Steps, CodeProjectStepView{ID: s.ID, Status: s.Status, StartedAt: s.StartedAt, FinishedAt: s.FinishedAt, Log: s.Log, Error: s.Error})
	}
	if bindings, err := ps.ListBindings(ctx, p.ID); err == nil {
		for _, b := range bindings {
			// Sessions are personal: list only the caller's own.
			if b.UserID == "" || b.UserID == userID {
				out.Sessions = append(out.Sessions, b.SessionID)
			}
		}
	}
	if p.CurrentEnv > 0 {
		if env, err := ps.GetEnvVersion(ctx, p.ID, p.CurrentEnv); err == nil && env != nil {
			out.Env = &CodeProjectEnvView{Version: env.Version, SizeBytes: env.SizeBytes, ProvenAt: env.ProvenAt, CommitSHA: env.CommitSHA}
			out.Behind = p.RemoteSHA != "" && env.CommitSHA != "" && p.RemoteSHA != env.CommitSHA
		}
	}
	if envs, err := ps.ListEnvVersions(ctx, p.ID); err == nil {
		sort.Slice(envs, func(i, k int) bool { return envs[i].Version > envs[k].Version })
		for _, e := range envs {
			out.Envs = append(out.Envs, CodeProjectEnvVersionView{
				Version: e.Version, Status: e.Status, CommitSHA: e.CommitSHA, SizeBytes: e.SizeBytes,
				Reason: e.Reason, ProvenAt: e.ProvenAt, CreatedAt: e.CreatedAt.Format(time.RFC3339),
				ProofLog: e.ProofLog,
			})
		}
	}
	return out
}

// codeRequireProjectActor allows an action on p only for its creator (or a
// team admin when allowAdmin). Projects are team-visible, but publishing acts
// on the creator's personal origin session, so Retry stays creator-only: it
// would commit and push that workspace with the caller's own GitHub token.
func codeRequireProjectActor(w http.ResponseWriter, r *http.Request, p *store.CodeProject, allowAdmin bool) bool {
	// A project without a recorded creator is acted on by admins only.
	if (p.CreatedBy != "" && p.CreatedBy == effectiveUserID(r)) || (allowAdmin && IsTeamAdmin(r)) {
		return true
	}
	msg := "Only the project creator can do this"
	if allowAdmin {
		msg = "Only the project creator or a team admin can do this"
	}
	respondError(w, http.StatusForbidden, msg)
	return false
}

func codeRequireProjectStore(w http.ResponseWriter, r *http.Request) (store.CodeProjectStore, bool) {
	ps := codeProjectStore(r)
	if ps == nil {
		respondError(w, http.StatusServiceUnavailable, codeProjectStoreMissing)
		return nil, false
	}
	return ps, true
}

func codeGetProject(w http.ResponseWriter, r *http.Request, ps store.CodeProjectStore) (*store.CodeProject, bool) {
	p, err := ps.GetProject(r.Context(), mux.Vars(r)["id"])
	if errors.Is(err, store.ErrCodeProjectNotFound) || (err == nil && p == nil) {
		respondError(w, http.StatusNotFound, "Project not found")
		return nil, false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	return codeNormalizeLegacyProject(r.Context(), ps, p), true
}

var codeSlugInvalid = regexp.MustCompile(`[^a-z0-9-]+`)

func codeProjectSlug(owner, name string) string {
	s := codeSlugInvalid.ReplaceAllString(strings.ToLower(owner+"-"+name), "-")
	s = strings.Trim(s, "-")
	if len(s) > 60 {
		s = strings.Trim(s[:60], "-")
	}
	if s == "" {
		s = "project"
	}
	return s
}

func codeTenantSlugs(ctx context.Context) (org, team string) {
	if tc := store.TenantContextFrom(ctx); tc != nil {
		org, team = tc.OrgSlug, tc.TeamSlug
	}
	if team == "" {
		team = "general"
	}
	return org, team
}

// CodePublishHandler handles POST /api/code/sessions/{id}/publish.
func CodePublishHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	var req struct {
		Owner     string `json:"owner"`
		OwnerType string `json:"ownerType"`
		Name      string `json:"name"`
		Private   *bool  `json:"private"`
		// Host is the GitHub server to publish to (default: the server's
		// default host).
		Host string `json:"host"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Owner, req.Name = strings.TrimSpace(req.Owner), strings.TrimSpace(req.Name)
	if !codeRepoNameRe.MatchString(req.Name) || req.Name == "." || req.Name == ".." {
		respondError(w, http.StatusBadRequest, "Repository names may use letters, digits, '.', '-' and '_' (max 100)")
		return
	}
	if req.Owner == "" {
		respondError(w, http.StatusBadRequest, "owner is required")
		return
	}
	if !codeGitHubLoginRe.MatchString(req.Owner) {
		respondError(w, http.StatusBadRequest, "Invalid GitHub owner")
		return
	}
	if req.OwnerType != "org" {
		req.OwnerType = "user"
	}
	private := true
	if req.Private != nil {
		private = *req.Private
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
	if codeRunnerActive(m.ID) {
		respondError(w, http.StatusConflict, "Wait for the agent to finish before publishing")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if state, _ := pool.GetBackend().SessionState(r.Context(), m.ID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "Resume the session to publish")
		return
	}
	if b, _ := ps.GetBinding(r.Context(), m.ID); b != nil && b.ProjectID != "" {
		respondError(w, http.StatusConflict, "This session already belongs to a project")
		return
	}
	userID := effectiveUserID(r)
	steps := codePendingSteps(store.CodeJobPublish)
	if existing, err := ps.ListProjects(r.Context()); err == nil {
		for _, e := range existing {
			if strings.EqualFold(e.RepoOwner, req.Owner) && strings.EqualFold(e.RepoName, req.Name) {
				respondError(w, http.StatusConflict, "A project for "+req.Owner+"/"+req.Name+" already exists")
				return
			}
		}
	}
	p := &store.CodeProject{
		Name: req.Name, RepoOwner: req.Owner, RepoName: req.Name,
		DefaultBranch: "main", Private: private, Status: store.CodeProjectPublishing,
		Publish:         store.CodePublishState{Kind: store.CodeJobPublish, Steps: steps, TargetVersion: 1},
		Source:          store.CodeSourcePublish,
		OriginSessionID: m.ID, CreatedBy: userID,
		Setup: store.CodeSetupState{GitHost: host},
	}
	// Different repos can normalize to the same slug (my.app / my_app, long
	// names): disambiguate with a suffix instead of reporting a false dup.
	if err := codeCreateProjectWithSlug(r.Context(), ps, p); err != nil {
		if errors.Is(err, store.ErrCodeProjectExists) {
			respondError(w, http.StatusConflict, "Could not allocate a project slug for "+req.Owner+"/"+req.Name)
			return
		}
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := ps.BindSession(r.Context(), &store.CodeSessionBinding{SessionID: m.ID, ProjectID: p.ID, Role: store.CodeSessionOrigin, UserID: userID}); err != nil {
		_ = ps.DeleteProject(r.Context(), p.ID)
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	job := codeNewJob(r, ps, pool, p.ID, token)
	job.ownerType = req.OwnerType
	jctx, started := codeJobStart(p.ID, r.Context())
	if !started {
		respondError(w, http.StatusConflict, "publish already running")
		return
	}
	go job.run(jctx)
	respondJSON(w, http.StatusAccepted, codeProjectView(r.Context(), ps, p, userID))
}

// CodeProjectListHandler handles GET /api/code/projects.
func CodeProjectListHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	list, err := ps.ListProjects(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list, func(i, k int) bool { return list[i].UpdatedAt.After(list[k].UpdatedAt) })
	out := make([]CodeProjectResponse, 0, len(list))
	uid := effectiveUserID(r)
	for _, p := range list {
		p = codeNormalizeLegacyProject(r.Context(), ps, p)
		out = append(out, codeProjectView(r.Context(), ps, p, uid))
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeProjectGetHandler handles GET /api/code/projects/{id}.
func CodeProjectGetHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

// CodeProjectRetryHandler handles POST /api/code/projects/{id}/retry.
func CodeProjectRetryHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	if !codeRequireProjectActor(w, r, p, false) {
		return
	}
	if codeJobRunning(p.ID) {
		respondError(w, http.StatusConflict, "publish is already running")
		return
	}
	if p.Status != store.CodeProjectFailed {
		respondError(w, http.StatusConflict, "nothing to retry")
		return
	}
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
	kind := p.Publish.EffectiveKind()
	steps := codeNormalizedSteps(kind, p.Publish.Steps)
	resume := codeRetryResumeIndex(kind, steps)
	origin := p.OriginSessionID
	if kind == store.CodeJobEnvironment {
		origin = p.Publish.SyncSessionID
	}
	if origin != "" && codeRetryNeedsOrigin(kind, resume) {
		codeBindScope(r, pool, origin)
		if state, _ := pool.GetBackend().SessionState(r.Context(), origin); state != sandbox.SessionStateRunning {
			if kind == store.CodeJobEnvironment {
				respondError(w, http.StatusConflict, "Resume the setup session to retry saving its environment")
				return
			}
			if state == sandbox.SessionStateGone || state == "" {
				respondError(w, http.StatusConflict, "The session this project was published from no longer exists, so publishing can't be retried. Delete the project and publish again from a session.")
				return
			}
			respondError(w, http.StatusConflict, "Resume the origin session to retry publishing")
			return
		}
	}
	// Register the job before writing "publishing" so a concurrent Cancel or
	// Retry always sees it.
	jctx, started := codeJobStart(p.ID, r.Context())
	if !started {
		respondError(w, http.StatusConflict, "publish is already running")
		return
	}
	reset := false
	for i := range steps {
		if steps[i].Status == store.CodeStepFailed {
			reset = true
		}
		if reset {
			steps[i] = store.CodePublishStep{ID: steps[i].ID, Status: store.CodeStepPending}
		}
	}
	p.Publish.Steps = steps
	p.Status = store.CodeProjectPublishing
	if err := ps.UpdateProject(r.Context(), p); err != nil {
		codeJobDone(p.ID)
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	job := codeNewJob(r, ps, pool, p.ID, token)
	job.kind = kind
	go job.run(jctx)
	respondJSON(w, http.StatusAccepted, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

// codeRetryResumeIndex is the index a retry resumes at once failed steps
// (and everything after them) are reset to pending.
func codeRetryResumeIndex(kind store.CodeJobKind, steps []store.CodePublishStep) int {
	reset := make([]store.CodePublishStep, len(steps))
	copy(reset, steps)
	failed := false
	for i := range reset {
		if reset[i].Status == store.CodeStepFailed {
			failed = true
		}
		if failed {
			reset[i].Status = store.CodeStepPending
		}
	}
	return codeResumeIndex(kind, reset)
}

// codeRetryNeedsOrigin reports whether a run resuming at index resume
// executes a step that needs the origin session's container.
func codeRetryNeedsOrigin(kind store.CodeJobKind, resume int) bool {
	var needs []store.CodeStepID
	switch kind {
	case store.CodeJobPublish:
		needs = []store.CodeStepID{store.CodeStepPush}
	case store.CodeJobEnvironment:
		needs = []store.CodeStepID{store.CodeStepSync}
	}
	pipe := store.CodePipeline(kind)
	for i := resume; i < len(pipe); i++ {
		for _, n := range needs {
			if pipe[i] == n {
				return true
			}
		}
	}
	return false
}

// codeRebuildGoneMsg answers the removed rebuild route.
const codeRebuildGoneMsg = "Environments are saved from a session now — open a session and click Save as environment"

// CodeProjectRebuildHandler handles POST /api/code/projects/{id}/rebuild,
// which was removed: environments are snapshots of sessions (410).
func CodeProjectRebuildHandler(w http.ResponseWriter, r *http.Request) {
	respondError(w, http.StatusGone, codeRebuildGoneMsg)
}

// CodeProjectSessionCreateHandler handles POST /api/code/projects/{id}/sessions.
func CodeProjectSessionCreateHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	if p.CurrentEnv <= 0 && p.CloneURL == "" {
		respondError(w, http.StatusConflict, "Available once the repository is created")
		return
	}
	if !codeRequireProjectSecrets(w, r, p) {
		return
	}
	var req struct {
		Title  string `json:"title"`
		Branch string `json:"branch"`
	}
	if r.Body != nil {
		// An absent or empty body is fine; a malformed one is refused.
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			respondError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = p.Name
	}
	branch, ok := codeProjectSessionBranch(w, r, p, req.Branch)
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	meta, err := codeCreateChatSession(r, req.Title)
	if errors.Is(err, errCodeSessionStore) {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := ps.BindSession(r.Context(), &store.CodeSessionBinding{SessionID: meta.ID, ProjectID: p.ID, EnvVersion: p.CurrentEnv, Role: store.CodeSessionProject, UserID: meta.UserID, Branch: branch}); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Sticky start: the session keeps the default it was created with.
	snapshotSessionDefaultModel(r, meta.ID)
	codeStartSessionAsync(r, pool, meta.ID, codeStartupPlan{project: p, branch: branch})
	respondJSON(w, http.StatusCreated, codeSessionView(r.Context(), r, pool, meta))
}

// codeProjectSessionBranch validates the optional branch of a new project
// session and checks it exists on GitHub. It returns "" for the default
// branch. On failure it has answered the request and returns false.
func codeProjectSessionBranch(w http.ResponseWriter, r *http.Request, p *store.CodeProject, raw string) (string, bool) {
	branch := strings.TrimSpace(raw)
	if branch == "" || branch == p.DefaultBranch {
		return "", true
	}
	if !codeValidBranch(branch) {
		respondError(w, http.StatusBadRequest, "Invalid branch name")
		return "", false
	}
	if p.CloneURL == "" {
		respondError(w, http.StatusConflict, "This project has no repository yet")
		return "", false
	}
	token, err := codeProjectToken(r, p)
	if err != nil || token == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(codeProjectGitHost(p)).Error())
		return "", false
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	if _, err := codeHostRemoteHeadFn(ctx, p.CloneURL, branch, token); err != nil {
		if errors.Is(err, errCodeBranchNotFound) {
			respondError(w, http.StatusNotFound, "Branch not found on GitHub")
			return "", false
		}
		slog.Info("code project session: check branch", "project", p.ID, "error", codeScrub(err.Error(), token))
		respondError(w, http.StatusBadGateway, "Could not reach GitHub")
		return "", false
	}
	return branch, true
}

// codeCheckoutScript fetches branch from bundle into refs/remotes/origin,
// checks it out (forced when force) and sets its upstream to origin. The
// origin remote is added with cloneURL when missing so tracking resolves.
func codeCheckoutScript(bundle, branch, cloneURL string, force bool) string {
	b := shellQuote(branch)
	flags := "-q -B "
	if force {
		flags = "-q -f -B "
	}
	return "(git remote get-url origin >/dev/null 2>&1 || git remote add origin " + shellQuote(cloneURL) + ")" +
		" && git fetch -q " + bundle + " \"+refs/heads/\"" + b + "\":refs/remotes/origin/\"" + b +
		" && git checkout " + flags + b + " \"refs/remotes/origin/\"" + b +
		" && git branch -q --set-upstream-to=origin/" + b + " " + b
}

// codeSeedCheckoutFn is a test seam for codeSeedCheckout.
var codeSeedCheckoutFn = codeSeedCheckout

// codeNormalizeLegacyProject turns imports left by the removed onboarding
// pipeline (failed or orphaned while publishing, with no environment) into
// ready projects without an environment.
func codeNormalizeLegacyProject(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject) *store.CodeProject {
	if p == nil || p.Source != store.CodeSourceImport || p.CurrentEnv > 0 || codeJobRunning(p.ID) {
		return p
	}
	legacy := p.Publish.Kind == store.CodeJobImport && (p.Status == store.CodeProjectFailed || p.Status == store.CodeProjectPublishing)
	if !legacy {
		return p
	}
	p.Status = store.CodeProjectReady
	p.Publish = store.CodePublishState{}
	if err := ps.UpdateProject(ctx, p); err != nil {
		slog.Warn("code project: normalize legacy import", "project", p.ID, "error", err)
	}
	return p
}

// codeAlignCheckout puts a new session's checkout (from an environment
// snapshot) on the tip of branch via a daemon-fetched bundle: tracked files
// are replaced, untracked and ignored files (node_modules, builds) are
// kept, and the branch tracks origin. Only new sessions call it; resume
// never does. It is best effort for the default branch; for another branch
// (explicitly requested) a failure is returned so the startup fails.
func codeAlignCheckout(r *http.Request, pool sandbox.ToolNodePool, p *store.CodeProject, sessionID, branch string) error {
	if p.CloneURL == "" {
		return nil
	}
	def := p.DefaultBranch
	if def == "" {
		def = "main"
	}
	if branch == "" {
		branch = def
	}
	fail := func(msg string, err error) error {
		slog.Info("code project session: "+msg, "session", sessionID, "branch", branch, "error", err)
		if branch == def {
			return nil
		}
		if err == nil {
			return fmt.Errorf("%s %s", msg, branch)
		}
		return fmt.Errorf("%s %s: %w", msg, branch, err)
	}
	token, _ := codeProjectToken(r, p)
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	bundle, _, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, token)
	if err != nil {
		return fail("fetch", errors.New(codeScrub(err.Error(), token)))
	}
	defer os.Remove(bundle)
	f, err := os.Open(bundle)
	if err != nil {
		return fail("open the checkout of", err)
	}
	defer f.Close()
	backend := pool.GetBackend()
	const remote = "/tmp/astonish-ff.bundle"
	if err := backend.PushFile(ctx, sessionID, remote, f, 0o600); err != nil {
		return fail("copy the checkout of", err)
	}
	ws := codeWorkspace(pool)
	script := "cd " + shellQuote(ws) + " && " + codeCheckoutScript(remote, branch, p.CloneURL, true) + "; rc=$?; rm -f " + remote + "; exit $rc"
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
	if err != nil {
		return fail("check out", err)
	}
	if res != nil && res.ExitCode != 0 {
		return fail("check out", fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr))))
	}
	return nil
}

// CodeProjectDeleteHandler handles DELETE /api/code/projects/{id}. It stops
// a running pipeline, refuses while project sessions exist, removes every env
// template of the project and then the project itself.
func CodeProjectDeleteHandler(w http.ResponseWriter, r *http.Request) {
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
	// Deleting stops a running publish first (its builder/prover
	// containers are destroyed as the job unwinds).
	codeJobCancel(p.ID, 30*time.Second)
	if codeJobRunning(p.ID) {
		respondError(w, http.StatusConflict, "Publishing is still stopping; try again in a moment")
		return
	}
	if n := codeLiveProjectSessions(r, ps, p.ID); n > 0 {
		respondError(w, http.StatusConflict, fmt.Sprintf("Delete the project's %d session(s) first", n))
		return
	}
	// Remove every env template (row, layer reference, unreferenced layer
	// bytes, Docker alias) first; on failure the project stays so the
	// delete can be retried.
	var backend sandbox.Backend
	if pool, err := codeSandboxPool(r); err == nil {
		backend = pool.GetBackend()
	}
	_, team := codeTenantSlugs(r.Context())
	if err := codeDeleteProjectEnvs(r.Context(), ps, backend, team, p.ID); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The origin session (and bindings of deleted sessions) are dropped
	// with the project; the origin session becomes standalone again.
	if err := ps.DeleteProject(r.Context(), p.ID); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// codeLiveProjectSessions counts project-role sessions that still exist.
// Origin bindings never block deletion, and bindings whose session was
// deleted are stale. Other users' sessions are counted (they can't be
// checked from this request).
func codeLiveProjectSessions(r *http.Request, ps store.CodeProjectStore, projectID string) int {
	bindings, err := ps.ListBindings(r.Context(), projectID)
	if err != nil || len(bindings) == 0 {
		return 0
	}
	mine := map[string]bool{}
	if metas, err := listCodeSessionMetas(r); err == nil {
		for _, m := range metas {
			mine[m.ID] = true
		}
	}
	uid := effectiveUserID(r)
	n := 0
	for _, b := range bindings {
		if b.Role != store.CodeSessionProject {
			continue
		}
		if b.UserID != "" && b.UserID != uid {
			n++
		} else if mine[b.SessionID] {
			n++
		}
	}
	return n
}

// CodeProjectCancelHandler handles POST /api/code/projects/{id}/cancel.
func CodeProjectCancelHandler(w http.ResponseWriter, r *http.Request) {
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
	if !codeJobCancel(p.ID, 30*time.Second) && p.Status == store.CodeProjectPublishing {
		// No job in this process (e.g. the daemon restarted mid-publish):
		// mark the interrupted step so the project is no longer stuck.
		steps := codeNormalizedSteps(p.Publish.EffectiveKind(), p.Publish.Steps)
		now := time.Now().UTC()
		for i := range steps {
			if steps[i].Status == store.CodeStepRunning {
				steps[i].Status, steps[i].FinishedAt, steps[i].Error = store.CodeStepFailed, &now, codeCancelledMsg
			}
		}
		p.Publish.Steps = steps
		p.Status = store.CodeProjectFailed
		if err := ps.UpdateProject(r.Context(), p); err != nil {
			respondError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if cur, err := ps.GetProject(r.Context(), p.ID); err == nil && cur != nil {
		p = cur
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

func registerCodeProjectRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/sessions/{id}/publish", CodePublishHandler).Methods("POST")
	router.HandleFunc("/api/code/projects", CodeProjectListHandler).Methods("GET")
	router.HandleFunc("/api/code/projects/import", CodeProjectImportHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}", CodeProjectGetHandler).Methods("GET")
	router.HandleFunc("/api/code/projects/{id}", CodeProjectDeleteHandler).Methods("DELETE")
	router.HandleFunc("/api/code/projects/{id}/retry", CodeProjectRetryHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/cancel", CodeProjectCancelHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/rebuild", CodeProjectRebuildHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/check", CodeProjectCheckHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/sessions", CodeProjectSessionCreateHandler).Methods("POST")
	registerCodeSetupRoutes(router)
	registerCodeServiceRoutes(router)
	registerCodeResourceRoutes(router)
	registerCodeProcessSettingsRoutes(router)
	registerCodeLibraryRoutes(router)
	registerCodeSecretRoutes(router)
	registerCodeGitRoutes(router)
}
