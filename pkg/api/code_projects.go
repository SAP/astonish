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

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/githubclient"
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
	codeGitHubTokenFn     = codeGitHubToken
	codeCommitAndBundleFn = codeCommitAndBundle
	codeHostPushFn        = codeHostPush
	codeHostFetchBundleFn = codeHostFetchBundle
	codeEnvBuildFn        = envbuilder.Build
	codeEnvProveFn        = envbuilder.Prove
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

// CodeProjectResponse is the API view of a project.
type CodeProjectResponse struct {
	ID              string                  `json:"id"`
	Slug            string                  `json:"slug"`
	Name            string                  `json:"name"`
	RepoOwner       string                  `json:"repoOwner"`
	RepoName        string                  `json:"repoName"`
	RepoURL         string                  `json:"repoUrl"`
	CloneURL        string                  `json:"cloneUrl,omitempty"`
	DefaultBranch   string                  `json:"defaultBranch"`
	Private         bool                    `json:"private"`
	CurrentEnv      int                     `json:"currentEnv"`
	Status          store.CodeProjectStatus `json:"status"`
	Steps           []CodeProjectStepView   `json:"steps"`
	OriginSessionID string                  `json:"originSessionId,omitempty"`
	Sessions        []string                `json:"sessions"`
	Env             *CodeProjectEnvView     `json:"env,omitempty"`
	CreatedAt       string                  `json:"createdAt"`
	UpdatedAt       string                  `json:"updatedAt"`
}

func codeProjectView(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject, userID string) CodeProjectResponse {
	out := CodeProjectResponse{
		ID: p.ID, Slug: p.Slug, Name: p.Name, RepoOwner: p.RepoOwner, RepoName: p.RepoName,
		RepoURL: p.RepoURL, CloneURL: p.CloneURL, DefaultBranch: p.DefaultBranch, Private: p.Private,
		CurrentEnv: p.CurrentEnv, Status: p.Status, OriginSessionID: p.OriginSessionID,
		Steps: []CodeProjectStepView{}, Sessions: []string{},
		CreatedAt: p.CreatedAt.Format(time.RFC3339), UpdatedAt: p.UpdatedAt.Format(time.RFC3339),
	}
	for _, s := range codeNormalizedSteps(p.Publish.Steps) {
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
		}
	}
	return out
}

// codeNormalizedSteps returns the steps in canonical order, filling any
// missing step as pending.
func codeNormalizedSteps(steps []store.CodePublishStep) []store.CodePublishStep {
	byID := map[store.CodeStepID]store.CodePublishStep{}
	for _, s := range steps {
		byID[s.ID] = s
	}
	out := make([]store.CodePublishStep, 0, len(store.CodePublishSteps))
	for _, id := range store.CodePublishSteps {
		s, ok := byID[id]
		if !ok {
			s = store.CodePublishStep{ID: id, Status: store.CodeStepPending}
		}
		out = append(out, s)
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
	return p, true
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

// codeJob is the snapshot a background publish job needs; it never touches
// the originating request after the handler returns.
type codeJob struct {
	projectID string
	store     store.CodeProjectStore
	backend   sandbox.Backend
	ws        string
	token     string
	gh        githubclient.Config
	org, team string
	baseChain []string
	image     string
	ownerType string
	author    string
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
	token, err := codeGitHubTokenFn(r)
	if err != nil || token == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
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
	if b, _ := ps.GetBinding(r.Context(), m.ID); b != nil {
		respondError(w, http.StatusConflict, "This session already belongs to a project")
		return
	}
	userID := effectiveUserID(r)
	steps := make([]store.CodePublishStep, 0, len(store.CodePublishSteps))
	for _, id := range store.CodePublishSteps {
		steps = append(steps, store.CodePublishStep{ID: id, Status: store.CodeStepPending})
	}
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
		Publish:         store.CodePublishState{Steps: steps, TargetVersion: 1},
		OriginSessionID: m.ID, CreatedBy: userID,
	}
	// Different repos can normalize to the same slug (my.app / my_app, long
	// names): disambiguate with a suffix instead of reporting a false dup.
	base := codeProjectSlug(req.Owner, req.Name)
	created := false
	for i := 1; i <= 9 && !created; i++ {
		p.Slug = base
		if i > 1 {
			p.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		err := ps.CreateProject(r.Context(), p)
		switch {
		case err == nil:
			created = true
		case errors.Is(err, store.ErrCodeProjectExists):
			continue
		default:
			respondError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if !created {
		respondError(w, http.StatusConflict, "Could not allocate a project slug for "+req.Owner+"/"+req.Name)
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

func codeNewJob(r *http.Request, ps store.CodeProjectStore, pool sandbox.ToolNodePool, projectID, token string) *codeJob {
	org, team := codeTenantSlugs(r.Context())
	return &codeJob{
		projectID: projectID, store: ps, backend: &codeScopedBackend{Backend: pool.GetBackend(), pool: pool, org: org, team: team}, ws: codeWorkspace(pool),
		token: token, gh: codeGitHubConfig(), org: org, team: team,
		baseChain: resolveBaseLayerChain(r.Context()), image: resolveBaseImage(r.Context()),
		ownerType: "user", author: effectiveUserID(r),
	}
}

// codeScopedBackend registers the tenant scope of every builder/prover
// session before creating it, so the tenant-scoped sandbox registry accepts
// sessions the publish job creates directly on the backend.
type codeScopedBackend struct {
	sandbox.Backend
	pool      sandbox.ToolNodePool
	org, team string
}

func (b *codeScopedBackend) CreateSession(ctx context.Context, spec sandbox.SessionSpec) (*sandbox.Session, error) {
	if b.pool != nil && (b.org != "" || b.team != "") {
		b.pool.SetSessionScope(spec.SessionID, b.org, b.team)
	}
	if spec.OrgSlug == "" {
		spec.OrgSlug = b.org
	}
	if spec.TeamSlug == "" {
		spec.TeamSlug = b.team
	}
	return b.Backend.CreateSession(store.WithTeamSlug(store.WithOrgSlug(ctx, b.org), b.team), spec)
}

// AliasLayer forwards to the underlying backend when it supports naming
// captured layers (Docker).
func (b *codeScopedBackend) AliasLayer(name, layerID string) error {
	if a, ok := b.Backend.(interface {
		AliasLayer(name, layerID string) error
	}); ok {
		return a.AliasLayer(name, layerID)
	}
	return nil
}

// codeTailString keeps the last CodeStepLogLimit bytes.
func codeTailString(s string) string {
	if len(s) > store.CodeStepLogLimit {
		return s[len(s)-store.CodeStepLogLimit:]
	}
	return s
}

func (j *codeJob) scrub(s string) string { return codeScrub(s, j.token) }

// update applies fn to the freshly loaded project and persists it.
func (j *codeJob) update(ctx context.Context, fn func(p *store.CodeProject)) (*store.CodeProject, error) {
	p, err := j.store.GetProject(ctx, j.projectID)
	if err != nil {
		return nil, err
	}
	p.Publish.Steps = codeNormalizedSteps(p.Publish.Steps)
	fn(p)
	if err := j.store.UpdateProject(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

func (j *codeJob) setStep(ctx context.Context, id store.CodeStepID, fn func(s *store.CodePublishStep)) {
	_, err := j.update(ctx, func(p *store.CodeProject) {
		for i := range p.Publish.Steps {
			if p.Publish.Steps[i].ID == id {
				fn(&p.Publish.Steps[i])
			}
		}
	})
	if err != nil {
		slog.Warn("code publish: persist step", "project", j.projectID, "step", id, "error", err)
	}
}

// stepLog accumulates a step's log and periodically persists the tail.
type codeStepLog struct {
	mu   sync.Mutex
	b    strings.Builder
	last time.Time
}

func (l *codeStepLog) add(line string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.WriteString(line)
	if !strings.HasSuffix(line, "\n") {
		l.b.WriteString("\n")
	}
	if time.Since(l.last) > 2*time.Second {
		l.last = time.Now()
		return true
	}
	return false
}

func (l *codeStepLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type codeStepFunc func(ctx context.Context, p *store.CodeProject, log func(string)) error

// run executes the pipeline from the first non-done step.
func (j *codeJob) run(ctx context.Context) {
	defer codeJobDone(j.projectID)
	// State writes must survive cancellation, so the UI sees "Cancelled".
	persist := context.WithoutCancel(ctx)
	st := &codePublishScratch{}
	defer st.cleanup()
	steps := map[store.CodeStepID]codeStepFunc{
		store.CodeStepCreateRepo: j.stepCreateRepo,
		store.CodeStepPush: func(ctx context.Context, p *store.CodeProject, log func(string)) error {
			return j.stepPush(ctx, p, log, st)
		},
		store.CodeStepCodify: func(ctx context.Context, p *store.CodeProject, log func(string)) error {
			return j.stepCodify(ctx, p, log, st)
		},
		store.CodeStepBuild: func(ctx context.Context, p *store.CodeProject, log func(string)) error {
			return j.stepBuild(ctx, p, log, st)
		},
		store.CodeStepCapture: func(ctx context.Context, p *store.CodeProject, log func(string)) error {
			return j.stepCapture(ctx, p, log, st)
		},
		store.CodeStepProve: func(ctx context.Context, p *store.CodeProject, log func(string)) error {
			return j.stepProve(ctx, p, log, st)
		},
		store.CodeStepPublish: func(ctx context.Context, p *store.CodeProject, log func(string)) error {
			return j.stepPublish(ctx, p, log, st)
		},
	}
	if _, err := j.update(ctx, func(p *store.CodeProject) { p.Status = store.CodeProjectPublishing }); err != nil {
		slog.Warn("code publish: start", "project", j.projectID, "error", err)
		return
	}
	// Once a step runs, every later step runs too: a later "done" step was
	// computed from the previous run's outputs (e.g. Prove checked the old
	// layer), so skipping it would publish something it never verified.
	forceRest := false
	for _, id := range store.CodePublishSteps {
		if ctx.Err() != nil {
			_, _ = j.update(persist, func(p *store.CodeProject) { p.Status = store.CodeProjectFailed })
			return
		}
		p, err := j.store.GetProject(ctx, j.projectID)
		if err != nil {
			slog.Warn("code publish: load project", "project", j.projectID, "error", err)
			return
		}
		var cur store.CodePublishStep
		for _, s := range codeNormalizedSteps(p.Publish.Steps) {
			if s.ID == id {
				cur = s
			}
		}
		// Done steps are skipped on retry, except those whose output lives
		// only in this job's memory (bundle / recipe / build artifacts).
		if cur.Status == store.CodeStepDone && !forceRest && !st.needsRerun(id) {
			continue
		}
		forceRest = true
		now := time.Now().UTC()
		j.setStep(ctx, id, func(s *store.CodePublishStep) {
			s.Status, s.StartedAt, s.FinishedAt, s.Log, s.Error = store.CodeStepRunning, &now, nil, "", ""
		})
		sl := &codeStepLog{}
		logf := func(line string) {
			if sl.add(j.scrub(line)) {
				tail := codeTailString(sl.String())
				j.setStep(ctx, id, func(s *store.CodePublishStep) { s.Log = tail })
			}
		}
		timeout := codeStepTimeout
		if id == store.CodeStepCreateRepo || id == store.CodeStepCodify || id == store.CodeStepPublish {
			timeout = codeShortStepTimeout
		}
		sctx, cancel := context.WithTimeout(ctx, timeout)
		err = steps[id](sctx, p, logf)
		cancel()
		done := time.Now().UTC()
		tail := codeTailString(sl.String())
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			msg := j.scrub(err.Error())
			if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
				msg = codeCancelledMsg
			}
			slog.Warn("code publish: step failed", "project", j.projectID, "step", id, "error", msg)
			j.setStep(persist, id, func(s *store.CodePublishStep) {
				s.Status, s.FinishedAt, s.Log, s.Error = store.CodeStepFailed, &done, codeTailString(tail+msg+"\n"), msg
			})
			_, _ = j.update(persist, func(p *store.CodeProject) { p.Status = store.CodeProjectFailed })
			return
		}
		st.markRan(id)
		j.setStep(persist, id, func(s *store.CodePublishStep) {
			s.Status, s.FinishedAt, s.Log, s.Error = store.CodeStepDone, &done, tail, ""
		})
	}
}

// codePublishScratch holds in-memory intermediate results of one job run.
type codePublishScratch struct {
	ran      map[store.CodeStepID]bool
	bundle   string
	recipe   *envbuilder.Recipe
	envHash  string
	artifact *sandbox.TemplateArtifact
	chain    []string
	proof    string
}

func (s *codePublishScratch) markRan(id store.CodeStepID) {
	if s.ran == nil {
		s.ran = map[store.CodeStepID]bool{}
	}
	s.ran[id] = true
}

// needsRerun reports whether a done step must run again because a later
// step needs its in-memory output and this run has not produced it yet.
// Capture is included because it records the layer Build just produced:
// skipping it on retry would leave the env version pointing at the previous
// run's layer, so Prove would re-check the stale layer.
func (s *codePublishScratch) needsRerun(id store.CodeStepID) bool {
	switch id {
	case store.CodeStepPush, store.CodeStepCodify, store.CodeStepBuild, store.CodeStepCapture:
		return true
	}
	return false
}

func (s *codePublishScratch) cleanup() {
	if s.bundle != "" {
		_ = os.Remove(s.bundle)
	}
}

func (j *codeJob) stepCreateRepo(ctx context.Context, p *store.CodeProject, log func(string)) error {
	if p.CloneURL != "" {
		log("Repository " + p.RepoOwner + "/" + p.RepoName + " already linked")
		return nil
	}
	gh := j.gh.WithToken(j.token)
	repo, err := gh.GetRepo(ctx, p.RepoOwner, p.RepoName)
	switch {
	case err == nil:
		return fmt.Errorf("repository %s/%s already exists on GitHub; choose another name", p.RepoOwner, p.RepoName)
	case errors.Is(err, githubclient.ErrNotFound):
	default:
		return fmt.Errorf("check repository: %w", err)
	}
	repo, err = gh.CreateRepo(ctx, p.RepoOwner, j.ownerType != "org", p.RepoName, p.Private)
	if err != nil {
		return fmt.Errorf("create repository: %w", err)
	}
	log("Created " + repo.FullName)
	_, err = j.update(ctx, func(cur *store.CodeProject) {
		cur.RepoURL, cur.CloneURL = repo.HTMLURL, repo.CloneURL
		if repo.DefaultBranch != "" {
			cur.DefaultBranch = repo.DefaultBranch
		}
		if repo.Owner.Login != "" {
			cur.RepoOwner = repo.Owner.Login
		}
		cur.Private = repo.Private
	})
	p.RepoURL, p.CloneURL = repo.HTMLURL, repo.CloneURL
	return err
}

func (j *codeJob) branch(p *store.CodeProject) string {
	if p.DefaultBranch != "" {
		return p.DefaultBranch
	}
	return "main"
}

func (j *codeJob) stepPush(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if p.CloneURL == "" {
		cur, err := j.store.GetProject(ctx, j.projectID)
		if err != nil {
			return err
		}
		p = cur
	}
	if _, err := codeHostGitPath(); err != nil {
		return err
	}
	log("Committing the workspace in the session container")
	bundle, sha, err := codeCommitAndBundleFn(ctx, j.backend, p.OriginSessionID, j.ws, "Astonish", "astonish@users.noreply.github.com", "Publish from Astonish Code")
	if err != nil {
		return err
	}
	st.bundle = bundle
	log("Commit " + sha)
	alreadyPushed := false
	for _, s := range p.Publish.Steps {
		if s.ID == store.CodeStepPush && s.Status == store.CodeStepDone {
			alreadyPushed = true
		}
	}
	if !alreadyPushed || p.Publish.CommitSHA != sha {
		log("Pushing to " + p.RepoOwner + "/" + p.RepoName + " (" + j.branch(p) + ")")
		// Force only on the repository this job created and owns.
		if err := codeHostPushFn(ctx, bundle, p.CloneURL, j.branch(p), j.token, true); err != nil {
			return err
		}
	}
	_, err = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.CommitSHA = sha })
	p.Publish.CommitSHA = sha
	// Link the origin checkout to GitHub so the terminal, the agent and the
	// UI share one repository view from now on.
	t := codeSyncTarget{backend: j.backend, ws: j.ws, sessionID: p.OriginSessionID, project: p}
	if lerr := t.link(ctx); lerr != nil {
		log("Could not link the checkout to origin: " + lerr.Error())
	} else {
		_, _, _, _ = t.exec(ctx, "cd "+shellQuote(j.ws)+" && git update-ref \"refs/remotes/origin/\""+shellQuote(j.branch(p))+" "+shellQuote(sha))
		log("Linked the session checkout to origin " + p.CloneURL)
	}
	return err
}

func (j *codeJob) execOut(ctx context.Context, sessionID, script string) (string, int, error) {
	res, err := j.backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
	if err != nil {
		return "", -1, err
	}
	if res == nil {
		return "", -1, errors.New("no exec result")
	}
	return string(res.Stdout), res.ExitCode, nil
}

func (j *codeJob) stepCodify(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	recipePath := j.ws + "/" + envbuilder.RecipePath
	out, code, err := j.execOut(ctx, p.OriginSessionID, "cat "+shellQuote(recipePath)+" 2>/dev/null")
	if err != nil {
		return fmt.Errorf("read %s: %w", envbuilder.RecipePath, err)
	}
	if code == 0 && strings.TrimSpace(out) != "" {
		r, err := envbuilder.ParseRecipe([]byte(out))
		if err != nil {
			return fmt.Errorf("%s is invalid: %w", envbuilder.RecipePath, err)
		}
		st.recipe = r
		log("Using " + envbuilder.RecipePath + " from the workspace")
	} else {
		listing, _, err := j.execOut(ctx, p.OriginSessionID, "cd "+shellQuote(j.ws)+" && ls -A")
		if err != nil {
			return fmt.Errorf("list workspace: %w", err)
		}
		files := map[string]bool{}
		for _, f := range strings.Fields(listing) {
			files[f] = true
		}
		read := func(rel string) ([]byte, error) {
			rc, err := j.backend.PullFile(ctx, p.OriginSessionID, j.ws+"/"+rel)
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 1<<20))
		}
		st.recipe = envbuilder.Detect(files, read)
		log("No " + envbuilder.RecipePath + " found; detected the environment from the workspace files")
	}
	if raw, err := st.recipe.Marshal(); err == nil {
		log(string(raw))
	}
	st.envHash = st.recipe.Hash()
	return nil
}

func (j *codeJob) templateSlug(p *store.CodeProject) string {
	return fmt.Sprintf("code-%s-env-v%d", p.Slug, p.Publish.TargetVersion)
}

func (j *codeJob) envOptions(p *store.CodeProject, st *codePublishScratch, log func(string)) envbuilder.Options {
	origin := p.CloneURL
	if !strings.HasPrefix(origin, "http") && p.RepoURL != "" {
		origin = strings.TrimSuffix(p.RepoURL, "/") + ".git"
	}
	return envbuilder.Options{
		Backend: j.backend, BaseChain: j.baseChain, Image: j.image, Workspace: j.ws,
		BundlePath: st.bundle, RepoHTTPSURL: origin, Recipe: st.recipe,
		Forbidden: []string{j.token},
		Labels:    map[string]string{"astonish.io/template-slug": j.templateSlug(p)},
		Log:       func(step, line string) { log(line) },
		OrgSlug:   j.org, TeamSlug: j.team,
	}
}

func (j *codeJob) stepBuild(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if st.bundle == "" || st.recipe == nil {
		return errors.New("internal: build needs the pushed bundle and recipe")
	}
	res, err := codeEnvBuildFn(ctx, j.envOptions(p, st, log))
	if err != nil {
		return err
	}
	st.artifact, st.chain = res.Artifact, res.Chain
	return nil
}

func (j *codeJob) stepCapture(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if st.artifact == nil {
		return errors.New("internal: no captured layer")
	}
	slug := j.templateSlug(p)
	if err := codePersistTemplateFn(ctx, store.SandboxTemplateScopeTeam, j.team, slug, p.Name+" Env v"+fmt.Sprint(p.Publish.TargetVersion), st.artifact); err != nil {
		return fmt.Errorf("save template %s: %w", slug, err)
	}
	log(fmt.Sprintf("Layer %s (%d bytes) saved as %s", st.artifact.LayerID, st.artifact.SizeBytes, slug))
	return j.store.PutEnvVersion(ctx, &store.CodeEnvVersion{
		ProjectID: p.ID, Version: p.Publish.TargetVersion, TemplateSlug: slug,
		LayerID: st.artifact.LayerID, LayerChain: st.chain, CommitSHA: p.Publish.CommitSHA,
		EnvYAMLHash: st.envHash, SizeBytes: st.artifact.SizeBytes, Status: store.CodeEnvBuilding,
	})
}

func (j *codeJob) stepProve(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	env, err := j.store.GetEnvVersion(ctx, p.ID, p.Publish.TargetVersion)
	if err != nil {
		return fmt.Errorf("load env version: %w", err)
	}
	if st.recipe == nil {
		return errors.New("internal: no recipe")
	}
	proof, err := codeEnvProveFn(ctx, j.envOptions(p, st, log), env.LayerChain)
	env.ProofLog = codeTailString(j.scrub(proof))
	if err != nil {
		env.Status = store.CodeEnvFailed
		_ = j.store.PutEnvVersion(context.WithoutCancel(ctx), env)
		return err
	}
	st.proof = proof
	return j.store.PutEnvVersion(ctx, env)
}

func (j *codeJob) stepPublish(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	env, err := j.store.GetEnvVersion(ctx, p.ID, p.Publish.TargetVersion)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	env.Status, env.ProvenAt = store.CodeEnvProven, &now
	if err := j.store.PutEnvVersion(ctx, env); err != nil {
		return err
	}
	_, err = j.update(ctx, func(cur *store.CodeProject) {
		cur.CurrentEnv = env.Version
		cur.Status = store.CodeProjectReady
	})
	log(fmt.Sprintf("Env v%d is ready", env.Version))
	return err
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
	if p.OriginSessionID != "" {
		codeBindScope(r, pool, p.OriginSessionID)
		if state, _ := pool.GetBackend().SessionState(r.Context(), p.OriginSessionID); state != sandbox.SessionStateRunning {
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
	steps := codeNormalizedSteps(p.Publish.Steps)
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
	go job.run(jctx)
	respondJSON(w, http.StatusAccepted, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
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
	if p.CurrentEnv <= 0 {
		respondError(w, http.StatusConflict, "Available after the first environment is proven")
		return
	}
	var req struct {
		Title string `json:"title"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = p.Name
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
	if err := ps.BindSession(r.Context(), &store.CodeSessionBinding{SessionID: meta.ID, ProjectID: p.ID, EnvVersion: p.CurrentEnv, Role: store.CodeSessionProject, UserID: meta.UserID}); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	provErr := codeProvision(r.Context(), r, pool, meta.ID)
	if provErr == nil {
		codeFastForward(r, pool, p, meta.ID)
		t := codeSyncTarget{backend: pool.GetBackend(), ws: codeWorkspace(pool), sessionID: meta.ID, project: p}
		if err := t.link(r.Context()); err != nil {
			slog.Info("code project session: link origin", "session", meta.ID, "error", err)
		}
		codeRunBootstrap(r.Context(), pool, meta.ID)
	}
	resp := codeSessionView(r.Context(), r, pool, meta)
	if provErr != nil {
		slog.Warn("code project session provisioning failed", "session", meta.ID, "error", provErr)
		resp.Status, resp.Error = CodeSessionError, provErr.Error()
	}
	respondJSON(w, http.StatusCreated, resp)
}

// codeFastForward brings the template checkout up to the default branch tip
// via a daemon-fetched bundle. Best effort: failures are only logged.
func codeFastForward(r *http.Request, pool sandbox.ToolNodePool, p *store.CodeProject, sessionID string) {
	if p.CloneURL == "" {
		return
	}
	token, _ := codeGitHubTokenFn(r)
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	bundle, _, err := codeHostFetchBundleFn(ctx, p.CloneURL, p.DefaultBranch, token)
	if err != nil {
		slog.Info("code project session: fast-forward skipped", "session", sessionID, "error", codeScrub(err.Error(), token))
		return
	}
	defer os.Remove(bundle)
	f, err := os.Open(bundle)
	if err != nil {
		return
	}
	defer f.Close()
	backend := pool.GetBackend()
	const remote = "/tmp/astonish-ff.bundle"
	if err := backend.PushFile(ctx, sessionID, remote, f, 0o600); err != nil {
		slog.Info("code project session: push bundle", "session", sessionID, "error", err)
		return
	}
	ws := codeWorkspace(pool)
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	script := "cd " + shellQuote(ws) + " && git fetch -q " + remote + " \"+refs/heads/\"" + shellQuote(branch) + "\":refs/remotes/origin/\"" + shellQuote(branch) + " && git merge -q --ff-only \"refs/remotes/origin/\"" + shellQuote(branch) + "; rc=$?; rm -f " + remote + "; exit $rc"
	if res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}}); err != nil || (res != nil && res.ExitCode != 0) {
		slog.Info("code project session: fast-forward failed", "session", sessionID, "error", err)
	}
}

// CodeProjectDeleteHandler handles DELETE /api/code/projects/{id}. Template
// rows and layers are kept (no template GC in P2).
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
		steps := codeNormalizedSteps(p.Publish.Steps)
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
	router.HandleFunc("/api/code/projects/{id}", CodeProjectGetHandler).Methods("GET")
	router.HandleFunc("/api/code/projects/{id}", CodeProjectDeleteHandler).Methods("DELETE")
	router.HandleFunc("/api/code/projects/{id}/retry", CodeProjectRetryHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/cancel", CodeProjectCancelHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/sessions", CodeProjectSessionCreateHandler).Methods("POST")
	registerCodeGitRoutes(router)
}
