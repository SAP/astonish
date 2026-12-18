package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud pipeline engine. One engine runs every job kind (publish,
// rebuild, environment); store.CodePipeline(kind) gives the step order. Every
// step transition is persisted to CodeProject.Publish so the UI can poll.

var (
	// errCodeJobRunning reports a pipeline already running for a project.
	errCodeJobRunning = errors.New("A pipeline is already running for this project")
	// errCodeNotRebuildable reports a project without a published env.
	errCodeNotRebuildable = errors.New("Rebuild needs a published environment")
)

// Pipeline test seams.
var (
	codeEnvProveWithFn = envbuilder.ProveWith
	// codeAfterPublishFn runs after a successful publish (env GC hook).
	codeAfterPublishFn = func(ctx context.Context, j *codeJob, p *store.CodeProject) {}
)

// codeStepNeeds lists, per step, the steps producing in-memory outputs it
// consumes (bundle, recipe, build artifact). Producers that are not part
// of a kind's pipeline are ignored.
var codeStepNeeds = map[store.CodeStepID][]store.CodeStepID{
	store.CodeStepCodify:  {store.CodeStepPush, store.CodeStepFetch, store.CodeStepSync},
	store.CodeStepBuild:   {store.CodeStepCodify, store.CodeStepPush, store.CodeStepFetch, store.CodeStepSync},
	store.CodeStepCapture: {store.CodeStepBuild},
	store.CodeStepProve:   {store.CodeStepCodify},
}

// codeResumeIndex returns the pipeline index a run of kind starts at: the
// first step that is not done, moved back to the earliest producer of an
// in-memory output that a step from there on needs. Every step from the
// returned index onwards runs, so a recaptured layer is always re-proven.
func codeResumeIndex(kind store.CodeJobKind, steps []store.CodePublishStep) int {
	pipe := store.CodePipeline(kind)
	status := map[store.CodeStepID]store.CodeStepStatus{}
	for _, s := range steps {
		status[s.ID] = s.Status
	}
	pos := map[store.CodeStepID]int{}
	idx := len(pipe)
	for i, id := range pipe {
		pos[id] = i
		if idx == len(pipe) && status[id] != store.CodeStepDone {
			idx = i
		}
	}
	for moved := true; moved; {
		moved = false
		for k := idx; k < len(pipe); k++ {
			for _, need := range codeStepNeeds[pipe[k]] {
				if pi, ok := pos[need]; ok && pi < idx {
					idx, moved = pi, true
				}
			}
		}
	}
	return idx
}

// codeNormalizedSteps returns the steps in kind's pipeline order, filling
// any missing step as pending.
func codeNormalizedSteps(kind store.CodeJobKind, steps []store.CodePublishStep) []store.CodePublishStep {
	byID := map[store.CodeStepID]store.CodePublishStep{}
	for _, s := range steps {
		byID[s.ID] = s
	}
	pipe := store.CodePipeline(kind)
	out := make([]store.CodePublishStep, 0, len(pipe))
	for _, id := range pipe {
		s, ok := byID[id]
		if !ok {
			s = store.CodePublishStep{ID: id, Status: store.CodeStepPending}
		}
		out = append(out, s)
	}
	return out
}

// codePendingSteps returns kind's pipeline with every step pending.
func codePendingSteps(kind store.CodeJobKind) []store.CodePublishStep {
	return codeNormalizedSteps(kind, nil)
}

// codeJob is the snapshot a background pipeline job needs; it never touches
// the originating request after the handler returns (req is a detached
// clone, set only for request-started jobs).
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
	req       *http.Request
	kind      store.CodeJobKind
	pool      sandbox.ToolNodePool
}

// codeNewJobCtx builds a job from a context carrying the tenant scope (a
// request context or a background tenant context).
func codeNewJobCtx(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, projectID, token, author string) *codeJob {
	org, team := codeTenantSlugs(ctx)
	return &codeJob{
		projectID: projectID, store: ps, backend: &codeScopedBackend{Backend: pool.GetBackend(), pool: pool, org: org, team: team}, ws: codeWorkspace(pool),
		token: token, gh: codeGitHubConfig(), org: org, team: team,
		baseChain: resolveBaseLayerChain(ctx), image: resolveBaseImage(ctx),
		ownerType: "user", author: author, pool: pool,
	}
}

func codeNewJob(r *http.Request, ps store.CodeProjectStore, pool sandbox.ToolNodePool, projectID, token string) *codeJob {
	j := codeNewJobCtx(r.Context(), ps, pool, projectID, token, effectiveUserID(r))
	j.req = r.Clone(context.WithoutCancel(r.Context()))
	return j
}

// codeRebuildable reports whether p has a published env and no job state
// that a rebuild would clobber.
func codeRebuildable(p *store.CodeProject) bool {
	return p.CurrentEnv > 0 && (p.Status == store.CodeProjectReady || p.Status == store.CodeProjectFailed)
}

// codeStartRebuild starts a rebuild job building Env v(max+1) from the tip
// of p's default branch. The job is registered before any state is
// written, so a concurrent Cancel or Retry always sees it. Returns
// errCodeJobRunning or errCodeNotRebuildable.
func codeStartRebuild(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, token, author, reason, sourceSHA string) error {
	if codeJobRunning(p.ID) {
		return errCodeJobRunning
	}
	if !codeRebuildable(p) {
		return errCodeNotRebuildable
	}
	jctx, started := codeJobStart(p.ID, ctx)
	if !started {
		return errCodeJobRunning
	}
	versions, err := ps.ListEnvVersions(ctx, p.ID)
	if err != nil {
		codeJobDone(p.ID)
		return err
	}
	target := p.CurrentEnv
	for _, v := range versions {
		if v.Version > target {
			target = v.Version
		}
	}
	target++
	p.Publish = store.CodePublishState{
		Kind: store.CodeJobRebuild, Steps: codePendingSteps(store.CodeJobRebuild),
		TargetVersion: target, Reason: reason, SourceSHA: sourceSHA,
	}
	// A rebuild builds the default branch with the project's current recipe
	// revision (resolved, or imported once, at codify time).
	p.Publish.RecipeRevision = p.RecipeRevision
	p.Status = store.CodeProjectPublishing
	if err := ps.UpdateProject(ctx, p); err != nil {
		codeJobDone(p.ID)
		return err
	}
	job := codeNewJobCtx(ctx, ps, pool, p.ID, token, author)
	job.kind = store.CodeJobRebuild
	go job.run(jctx)
	return nil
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

// PrepareNestedDocker forwards to the underlying backend so builders and
// provers can run Docker (requires: [docker]). The capability flag still
// comes from the wrapped backend's Capabilities.
func (b *codeScopedBackend) PrepareNestedDocker(ctx context.Context, sessionID string) error {
	nd, ok := sandbox.SupportsNestedDocker(b.Backend)
	if !ok {
		return sandbox.ErrNestedDockerUnsupported
	}
	return nd.PrepareNestedDocker(ctx, sessionID)
}

// codeTailString keeps the last CodeStepLogLimit bytes.
func codeTailString(s string) string {
	if len(s) > store.CodeStepLogLimit {
		return s[len(s)-store.CodeStepLogLimit:]
	}
	return s
}

func (j *codeJob) scrub(s string) string { return codeScrub(s, j.token) }

// scrubAll removes the token and pushed secret values from s.
func (j *codeJob) scrubAll(s string, st *codePublishScratch) string {
	s = j.scrub(s)
	for _, v := range st.secretValues {
		if len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "[REDACTED]")
		}
	}
	return s
}

// update applies fn to the freshly loaded project and persists it.
func (j *codeJob) update(ctx context.Context, fn func(p *store.CodeProject)) (*store.CodeProject, error) {
	p, err := j.store.GetProject(ctx, j.projectID)
	if err != nil {
		return nil, err
	}
	p.Publish.Steps = codeNormalizedSteps(p.Publish.EffectiveKind(), p.Publish.Steps)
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
		slog.Warn("code pipeline: persist step", "project", j.projectID, "step", id, "error", err)
	}
}

// codeStepLog accumulates a step's log and periodically persists the tail.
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

// codeShortSteps run under codeShortStepTimeout; the rest get codeStepTimeout.
var codeShortSteps = map[store.CodeStepID]bool{
	store.CodeStepCreateRepo: true, store.CodeStepCodify: true, store.CodeStepPublish: true,
}

func (j *codeJob) stepFuncs(st *codePublishScratch) map[store.CodeStepID]codeStepFunc {
	with := func(f func(context.Context, *store.CodeProject, func(string), *codePublishScratch) error) codeStepFunc {
		return func(ctx context.Context, p *store.CodeProject, log func(string)) error { return f(ctx, p, log, st) }
	}
	return map[store.CodeStepID]codeStepFunc{
		store.CodeStepCreateRepo: j.stepCreateRepo,
		store.CodeStepPush:       with(j.stepPush),
		store.CodeStepFetch:      with(j.stepFetch),
		store.CodeStepSync:       j.stepLegacySync,
		store.CodeStepCodify:     with(j.stepCodify),
		store.CodeStepBuild:      with(j.stepBuild),
		store.CodeStepCapture:    with(j.stepCapture),
		store.CodeStepProve:      with(j.stepProve),
		store.CodeStepPublish:    with(j.stepPublish),
	}
}

// run executes the project's pipeline from codeResumeIndex.
func (j *codeJob) run(ctx context.Context) {
	defer codeJobDone(j.projectID)
	// State writes must survive cancellation, so the UI sees "Cancelled".
	persist := context.WithoutCancel(ctx)
	st := &codePublishScratch{}
	defer st.cleanup()
	steps := j.stepFuncs(st)
	start, err := j.update(ctx, func(p *store.CodeProject) { p.Status = store.CodeProjectPublishing })
	if err != nil {
		slog.Warn("code pipeline: start", "project", j.projectID, "error", err)
		return
	}
	kind := start.Publish.EffectiveKind()
	j.kind = kind
	pipe := store.CodePipeline(kind)
	// Every step from the resume index runs: a later "done" step was
	// computed from the previous run's outputs (e.g. Prove checked the old
	// layer), so skipping it would publish something it never verified.
	resume := codeResumeIndex(kind, start.Publish.Steps)
	for i := resume; i < len(pipe); i++ {
		id := pipe[i]
		if ctx.Err() != nil {
			_, _ = j.update(persist, func(p *store.CodeProject) { p.Status = store.CodeProjectFailed })
			return
		}
		p, err := j.store.GetProject(ctx, j.projectID)
		if err != nil {
			slog.Warn("code pipeline: load project", "project", j.projectID, "error", err)
			return
		}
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
		if codeShortSteps[id] {
			timeout = codeShortStepTimeout
		}
		fn := steps[id]
		if fn == nil {
			fn = func(context.Context, *store.CodeProject, func(string)) error {
				return fmt.Errorf("internal: step %s is not supported", id)
			}
		}
		sctx, cancel := context.WithTimeout(ctx, timeout)
		err = fn(sctx, p, logf)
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
			slog.Warn("code pipeline: step failed", "project", j.projectID, "kind", kind, "step", id, "error", msg)
			j.setStep(persist, id, func(s *store.CodePublishStep) {
				s.Status, s.FinishedAt, s.Log, s.Error = store.CodeStepFailed, &done, codeTailString(tail+msg+"\n"), msg
			})
			_, _ = j.update(persist, func(p *store.CodeProject) { p.Status = store.CodeProjectFailed })
			return
		}
		j.setStep(persist, id, func(s *store.CodePublishStep) {
			s.Status, s.FinishedAt, s.Log, s.Error = store.CodeStepDone, &done, tail, ""
		})
	}
}

// codePublishScratch holds in-memory intermediate results of one job run.
type codePublishScratch struct {
	bundle string
	recipe *envbuilder.Recipe
	// recipeRev is the stored revision the recipe came from.
	recipeRev *store.CodeRecipeRevision
	envHash   string
	lockHash  string
	artifact  *sandbox.TemplateArtifact
	chain     []string
	proof     string
	// secrets go to the prover only; secretValues are forbidden in every
	// layer and log (builders never receive a secret).
	secrets      *envbuilder.Secrets
	secretValues []string
	secretsSkip  []string
	secretsDone  bool
}

// resolveSecrets resolves the project's secrets once per run.
func (s *codePublishScratch) resolveSecrets(ctx context.Context, p *store.CodeProject) {
	if s.secretsDone {
		return
	}
	s.secrets, s.secretValues, s.secretsSkip = codeJobSecrets(ctx, p)
	s.secretsDone = true
}

func (s *codePublishScratch) setBundle(path string) {
	if s.bundle != "" && s.bundle != path {
		_ = os.Remove(s.bundle)
	}
	s.bundle = path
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
	st.setBundle(bundle)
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

// stepFetch (rebuild) fetches the default branch tip as a bundle on the host.
func (j *codeJob) stepFetch(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if p.CloneURL == "" {
		return errors.New("project has no repository URL")
	}
	branch := j.branch(p)
	if p.Publish.SourceBranch != "" {
		branch = p.Publish.SourceBranch
	}
	log("Fetching " + p.RepoOwner + "/" + p.RepoName + " (" + branch + ")")
	bundle, sha, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, j.token)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", branch, err)
	}
	st.setBundle(bundle)
	log("Commit " + sha)
	_, err = j.update(ctx, func(cur *store.CodeProject) { cur.Publish.CommitSHA = sha })
	p.Publish.CommitSHA = sha
	return err
}

// stepCodify resolves the recipe revision the job builds (stored in
// Astonish, never read from the repository) and records the recipe and
// lockfile hashes of the commit.
func (j *codeJob) stepCodify(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if st.bundle == "" {
		return errors.New("internal: codify needs the commit bundle")
	}
	files, read, cleanup, err := codeBundleFilesFn(ctx, st.bundle)
	if err != nil {
		return fmt.Errorf("read the commit: %w", err)
	}
	defer cleanup()
	rev, err := j.codifyRevision(ctx, p, files, read)
	if err != nil {
		return err
	}
	r, err := codeParseRevision(rev)
	if err != nil {
		return err
	}
	st.recipe, st.recipeRev = r, rev
	log(fmt.Sprintf("Using recipe revision %d (%s)", rev.Revision, rev.Source))
	if raw, err := st.recipe.Marshal(); err == nil {
		log(string(raw))
	}
	st.envHash = st.recipe.Hash()
	st.lockHash = codeLockHashFromFiles(files, read)
	return nil
}

// codifyRevision picks the revision: the job's pinned revision, the
// origin session's recipe dir (publish), or the project's current revision
// (imported once from the repo for older projects).
func (j *codeJob) codifyRevision(ctx context.Context, p *store.CodeProject, files map[string]bool, read func(string) ([]byte, error)) (*store.CodeRecipeRevision, error) {
	if n := p.Publish.RecipeRevision; n > 0 {
		return j.store.GetRecipeRevision(ctx, p.ID, n)
	}
	if p.Publish.EffectiveKind() == store.CodeJobPublish && p.OriginSessionID != "" {
		yaml, script, err := codePullRecipeFromSession(ctx, j.backend, p.OriginSessionID, envbuilder.RecipeDirFor(j.ws))
		if err == nil {
			rev, _, err := codeSaveRecipeRevision(ctx, j.store, p, yaml, script, store.CodeRecipeFromSession, p.OriginSessionID, j.author, "published from session")
			if err != nil {
				return nil, err
			}
			return rev, j.pinRevision(ctx, p, rev.Revision)
		}
		if !errors.Is(err, errCodeRecipeInvalid) || !strings.Contains(err.Error(), "No env.yaml") {
			return nil, err
		}
		// No recipe in the session's recipe dir: import the commit's legacy
		// .astonish/env.yaml (older sessions), else detect one from the files.
		yaml, script, found, rerr := codeRecipeFromRepoFiles(files, read)
		if rerr != nil {
			return nil, rerr
		}
		src, note := store.CodeRecipeImported, "imported from the published commit"
		if !found {
			raw, err := envbuilder.Detect(files, read).Marshal()
			if err != nil {
				return nil, err
			}
			yaml, src, note = string(raw), store.CodeRecipeDetected, "detected from the published commit"
		}
		rev, _, err := codeSaveRecipeRevision(ctx, j.store, p, yaml, script, src, p.OriginSessionID, j.author, note)
		if err != nil {
			return nil, err
		}
		return rev, j.pinRevision(ctx, p, rev.Revision)
	}
	rev, err := codeCurrentRecipe(ctx, j.store, p, j.token)
	if err != nil {
		return nil, err
	}
	return rev, j.pinRevision(ctx, p, rev.Revision)
}

// pinRevision records the revision a job builds so a resumed job builds it.
func (j *codeJob) pinRevision(ctx context.Context, p *store.CodeProject, n int) error {
	p.Publish.RecipeRevision = n
	_, err := j.update(ctx, func(cur *store.CodeProject) { cur.Publish.RecipeRevision = n })
	return err
}

// codeLockHashFromFiles hashes the commit's lockfiles.
func codeLockHashFromFiles(files map[string]bool, read func(string) ([]byte, error)) string {
	return envbuilder.LockHash(func(path string) ([]byte, bool) {
		if !files[path] {
			return nil, false
		}
		b, err := read(path)
		return b, err == nil
	})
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
		RecipeDir: envbuilder.RecipeDirFor(j.ws), StartScript: codeRevisionScript(st.recipeRev),
		Forbidden: append([]string{j.token}, st.secretValues...),
		Labels:    map[string]string{"astonish.io/template-slug": j.templateSlug(p)},
		Log:       func(step, line string) { log(line) },
		OrgSlug:   j.org, TeamSlug: j.team,
		Limits: codeProjectLimits(p, j.pool),
	}
}

func codeRevisionScript(r *store.CodeRecipeRevision) string {
	if r == nil {
		return ""
	}
	return r.StartScript
}

func (j *codeJob) stepBuild(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	if st.bundle == "" || st.recipe == nil {
		return errors.New("internal: build needs the commit bundle and recipe")
	}
	st.resolveSecrets(ctx, p)
	o := j.envOptions(p, st, log)
	o.Secrets = nil // builders never receive secrets
	res, err := codeEnvBuildFn(ctx, o)
	if err != nil {
		return err
	}
	st.artifact, st.chain = res.Artifact, res.Chain
	return nil
}

// codeEnvReason returns the reason recorded on a new env version.
func codeEnvReason(p *store.CodeProject) string {
	if r := strings.TrimSpace(p.Publish.Reason); r != "" {
		return r
	}
	return "Initial (published from session)"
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
		EnvYAMLHash: st.envHash, LockHash: st.lockHash, Reason: codeEnvReason(p),
		RecipeRevision: p.Publish.RecipeRevision,
		SizeBytes:      st.artifact.SizeBytes, Status: store.CodeEnvBuilding,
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
	st.resolveSecrets(ctx, p)
	if len(st.secretsSkip) > 0 {
		log("Secrets not available to this proof: " + strings.Join(st.secretsSkip, ", "))
	}
	o := j.envOptions(p, st, log)
	o.Secrets = st.secrets
	res, err := codeEnvProveWithFn(ctx, o, env.LayerChain)
	env.ProofLog = codeTailString(j.scrubAll(res.Log, st))
	env.TestBaseline = codeTailString(j.scrubAll(res.TestBaseline, st))
	if err != nil {
		env.Status = store.CodeEnvFailed
		_ = j.store.PutEnvVersion(context.WithoutCancel(ctx), env)
		return err
	}
	st.proof = res.Log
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
	cur, err := j.store.GetProject(ctx, j.projectID)
	if err != nil {
		return err
	}
	if prev := cur.CurrentEnv; prev > 0 && prev != env.Version {
		if old, err := j.store.GetEnvVersion(ctx, p.ID, prev); err == nil && old != nil {
			old.Status = store.CodeEnvSuperseded
			if err := j.store.PutEnvVersion(ctx, old); err != nil {
				return fmt.Errorf("supersede Env v%d: %w", prev, err)
			}
			log(fmt.Sprintf("Env v%d is superseded", prev))
		}
	}
	updated, err := j.update(ctx, func(cur *store.CodeProject) {
		cur.CurrentEnv = env.Version
		cur.Status = store.CodeProjectReady
		if cur.RemoteSHA == "" {
			cur.RemoteSHA = cur.Publish.CommitSHA
		}
		if cur.Publish.EffectiveKind() == store.CodeJobEnvironment {
			codeMarkEnvironmentSteps(cur, env)
		}
	})
	if err != nil {
		return err
	}
	log(fmt.Sprintf("Env v%d is ready", env.Version))
	codeAfterPublishFn(ctx, j, updated)
	return nil
}
