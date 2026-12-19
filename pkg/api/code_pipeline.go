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
)

// Pipeline test seams.
var (
	codeEnvProveSnapshotFn = envbuilder.ProveSnapshot
	// codeAfterPublishFn runs after a successful publish (env GC hook).
	codeAfterPublishFn = func(ctx context.Context, j *codeJob, p *store.CodeProject) {}
)

// codeStepNeeds lists, per step, the steps producing in-memory outputs it
// consumes (bundle, recipe, build artifact). Producers that are not part
// of a kind's pipeline are ignored.
var codeStepNeeds = map[store.CodeStepID][]store.CodeStepID{
	store.CodeStepProve: {store.CodeStepSnapshot},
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
// a new job would clobber.
func codeRebuildable(p *store.CodeProject) bool {
	return p.CurrentEnv > 0 && (p.Status == store.CodeProjectReady || p.Status == store.CodeProjectFailed)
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

// SnapshotSize forwards to the underlying backend's SessionSnapshotter.
func (b *codeScopedBackend) SnapshotSize(ctx context.Context, sessionID string, o sandbox.SnapshotOptions) (int64, error) {
	s, ok := sandbox.SupportsSnapshot(b.Backend)
	if !ok {
		return 0, sandbox.ErrSnapshotUnsupported
	}
	return s.SnapshotSize(ctx, sessionID, o)
}

// SnapshotSession forwards to the underlying backend's SessionSnapshotter.
func (b *codeScopedBackend) SnapshotSession(ctx context.Context, sessionID string, o sandbox.SnapshotOptions) (*sandbox.TemplateArtifact, error) {
	s, ok := sandbox.SupportsSnapshot(b.Backend)
	if !ok {
		return nil, sandbox.ErrSnapshotUnsupported
	}
	return s.SnapshotSession(ctx, sessionID, o)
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
	store.CodeStepCreateRepo: true, store.CodeStepPublish: true,
}

func (j *codeJob) stepFuncs(st *codePublishScratch) map[store.CodeStepID]codeStepFunc {
	with := func(f func(context.Context, *store.CodeProject, func(string), *codePublishScratch) error) codeStepFunc {
		return func(ctx context.Context, p *store.CodeProject, log func(string)) error { return f(ctx, p, log, st) }
	}
	return map[store.CodeStepID]codeStepFunc{
		store.CodeStepCreateRepo: j.stepCreateRepo,
		store.CodeStepPush:       with(j.stepPush),
		store.CodeStepSnapshot:   with(j.stepSnapshot),
		store.CodeStepFetch:      j.stepLegacy,
		store.CodeStepSync:       j.stepLegacy,
		store.CodeStepCodify:     j.stepLegacy,
		store.CodeStepBuild:      j.stepLegacy,
		store.CodeStepCapture:    j.stepLegacy,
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
	bundle   string
	artifact *sandbox.TemplateArtifact
	chain    []string
	proof    string
	// secrets go to the prover; secretValues are forbidden in every
	// snapshot and log.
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

// stepLegacy is the step function of removed steps (fetch, sync, codify,
// build, capture). Their ids only render older rows.
func (j *codeJob) stepLegacy(context.Context, *store.CodeProject, func(string)) error {
	return errors.New("this step was removed; environments are saved from a session now — save again")
}

func (j *codeJob) templateSlug(p *store.CodeProject) string {
	return fmt.Sprintf("code-%s-env-v%d", p.Slug, p.Publish.TargetVersion)
}

// codeEnvReason returns the reason recorded on a new env version.
func codeEnvReason(p *store.CodeProject) string {
	if r := strings.TrimSpace(p.Publish.Reason); r != "" {
		return r
	}
	return "Initial (published from session)"
}

// snapshotSession is the session a job snapshots: the saved session for
// environment jobs, the origin session for publish.
func (j *codeJob) snapshotSession(p *store.CodeProject) string {
	if p.Publish.SnapshotSessionID != "" {
		return p.Publish.SnapshotSessionID
	}
	return p.OriginSessionID
}

// codeSessionLowerChain is the layer chain a session booted from: its bound
// env version's chain, else the base chain.
func codeSessionLowerChain(ctx context.Context, ps store.CodeProjectStore, projectID, sessionID string, base []string) ([]string, error) {
	b, err := ps.GetBinding(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("load session binding: %w", err)
	}
	if b != nil && b.ProjectID == projectID && b.EnvVersion > 0 {
		env, err := ps.GetEnvVersion(ctx, projectID, b.EnvVersion)
		if err != nil {
			return nil, fmt.Errorf("load Env v%d: %w", b.EnvVersion, err)
		}
		if len(env.LayerChain) > 0 {
			return append([]string(nil), env.LayerChain...), nil
		}
	}
	if len(base) == 0 {
		return []string{sandbox.BaseTemplateID}, nil
	}
	return append([]string(nil), base...), nil
}

// codeStopServices stops the session's running services and returns their
// names; a session without the helper has none.
func codeStopServices(ctx context.Context, backend sandbox.Backend, sessionID, token string, log func(string)) []string {
	services, err := codeListServices(ctx, backend, sessionID, token)
	if err != nil {
		log("Could not list services: " + err.Error())
		return nil
	}
	var stopped []string
	for _, s := range services {
		if s.Status != CodeServiceRunning {
			continue
		}
		if out, code, err := codeServiceExec(ctx, backend, sessionID, token, "stop", s.Name); err != nil || code != 0 {
			log(fmt.Sprintf("Could not stop service %s: %v %s", s.Name, err, strings.TrimSpace(out)))
			continue
		}
		stopped = append(stopped, s.Name)
	}
	if len(stopped) > 0 {
		log("Stopped services for the snapshot: " + strings.Join(stopped, ", "))
	}
	return stopped
}

// codeRestartServices restarts services stopped by codeStopServices.
func codeRestartServices(ctx context.Context, backend sandbox.Backend, sessionID, token string, names []string, log func(string)) {
	for _, n := range names {
		if out, code, err := codeServiceExec(ctx, backend, sessionID, token, "restart", n); err != nil || code != 0 {
			log(fmt.Sprintf("Could not restart service %s: %v %s", n, err, strings.TrimSpace(out)))
		}
	}
	if len(names) > 0 {
		log("Restarted services: " + strings.Join(names, ", "))
	}
}

// stepSnapshot captures the saved (or origin) session as the target env
// version: services are stopped and restarted around a capture of the
// session's writable layer minus caches, history and run state; any file
// holding a secret value fails the step (paths only).
func (j *codeJob) stepSnapshot(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	sid := j.snapshotSession(p)
	if sid == "" {
		return errors.New("no session to save as the environment")
	}
	snap, ok := sandbox.SupportsSnapshot(j.backend)
	if !ok {
		return sandbox.ErrSnapshotUnsupported
	}
	if _, ok := sandbox.SupportsSnapshot(unwrapCodeBackend(j.backend)); !ok {
		return sandbox.ErrSnapshotUnsupported
	}
	st.resolveSecrets(ctx, p)
	forbidden := append([]string{}, st.secretValues...)
	if j.token != "" {
		forbidden = append(forbidden, j.token)
	}
	lower, err := codeSessionLowerChain(ctx, j.store, p.ID, sid, j.baseChain)
	if err != nil {
		return err
	}
	// The session's start script becomes the project's current one.
	script, found, err := codePullStartScript(ctx, j.backend, sid, envbuilder.RecipeDirFor(j.ws))
	if err != nil {
		return fmt.Errorf("read the start script: %w", err)
	}
	if !found {
		script = ""
	}
	rev, changed, err := codeSaveStartScript(ctx, j.store, p, script, store.CodeRecipeFromSession, sid, j.author, "saved from session "+codeShortID(sid))
	if err != nil {
		return err
	}
	switch {
	case rev == nil:
		log("No start script")
	case changed:
		log(fmt.Sprintf("Start script saved as revision %d", rev.Revision))
	default:
		log(fmt.Sprintf("Start script unchanged (revision %d)", rev.Revision))
	}
	stopped := codeStopServices(ctx, j.backend, sid, j.token, log)
	log("Snapshotting session " + codeShortID(sid) + " (excluded: " + strings.Join(sandbox.DefaultSnapshotExcludes, ", ") + ")")
	art, err := snap.SnapshotSession(ctx, sid, sandbox.SnapshotOptions{Exclude: sandbox.DefaultSnapshotExcludes, Forbidden: forbidden})
	codeRestartServices(context.WithoutCancel(ctx), j.backend, sid, j.token, stopped, log)
	if err != nil {
		return err
	}
	if art == nil || art.LayerID == "" {
		return errors.New("the snapshot returned no layer")
	}
	slug := j.templateSlug(p)
	if err := codePersistTemplateFn(ctx, store.SandboxTemplateScopeTeam, j.team, slug, p.Name+" Env v"+fmt.Sprint(p.Publish.TargetVersion), art); err != nil {
		return fmt.Errorf("save template %s: %w", slug, err)
	}
	if a, ok := j.backend.(interface {
		AliasLayer(name, layerID string) error
	}); ok {
		if err := a.AliasLayer(slug, art.LayerID); err != nil {
			return fmt.Errorf("alias layer: %w", err)
		}
	}
	head := ""
	if p.CloneURL != "" {
		if h, err := codeHostRemoteHeadFn(ctx, p.CloneURL, j.branch(p), j.token); err == nil {
			head = h
		} else {
			log("Could not read the default branch tip: " + j.scrub(err.Error()))
		}
	}
	if head == "" {
		if out, _, code, err := (codeSyncTarget{backend: j.backend, ws: j.ws, sessionID: sid, project: p}).exec(ctx, "cd "+shellQuote(j.ws)+" && git rev-parse HEAD"); err == nil && code == 0 {
			head = strings.TrimSpace(out)
		}
	}
	st.artifact, st.chain = art, append(lower, art.LayerID)
	log(fmt.Sprintf("Snapshot %.1f MB saved as %s", float64(art.SizeBytes)/(1<<20), slug))
	revN := 0
	if rev != nil {
		revN = rev.Revision
	}
	if _, err := j.update(ctx, func(cur *store.CodeProject) { cur.Publish.CommitSHA = head }); err != nil {
		return err
	}
	return j.store.PutEnvVersion(ctx, &store.CodeEnvVersion{
		ProjectID: p.ID, Version: p.Publish.TargetVersion, TemplateSlug: slug,
		LayerID: art.LayerID, LayerChain: st.chain, CommitSHA: head,
		Reason: codeEnvReason(p), RecipeRevision: revN,
		SizeBytes: art.SizeBytes, Status: store.CodeEnvBuilding,
	})
}

// unwrapCodeBackend returns the backend a codeScopedBackend wraps.
func unwrapCodeBackend(b sandbox.Backend) sandbox.Backend {
	if s, ok := b.(*codeScopedBackend); ok {
		return s.Backend
	}
	return b
}

func codeShortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// proveOptions configures the fresh-container proof of an env version.
func (j *codeJob) proveOptions(p *store.CodeProject, st *codePublishScratch, script string, log func(string)) envbuilder.Options {
	return envbuilder.Options{
		Backend: j.backend, Image: j.image, Workspace: j.ws,
		RecipeDir: envbuilder.RecipeDirFor(j.ws), StartScript: script,
		Forbidden: append([]string{j.token}, st.secretValues...),
		Secrets:   st.secrets,
		Labels:    map[string]string{envbuilder.TemplateSlugLabel: j.templateSlug(p)},
		Log:       func(step, line string) { log(line) },
		OrgSlug:   j.org, TeamSlug: j.team,
		Limits: codeProjectLimits(p, j.pool),
	}
}

// stepProve boots the env version in a fresh container. Project problems
// are warnings in the proof log; only infrastructure errors fail.
func (j *codeJob) stepProve(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	env, err := j.store.GetEnvVersion(ctx, p.ID, p.Publish.TargetVersion)
	if err != nil {
		return fmt.Errorf("load env version: %w", err)
	}
	st.resolveSecrets(ctx, p)
	if len(st.secretsSkip) > 0 {
		log("Secrets not available to this proof: " + strings.Join(st.secretsSkip, ", "))
	}
	script := ""
	if env.RecipeRevision > 0 {
		if rev, err := j.store.GetRecipeRevision(ctx, p.ID, env.RecipeRevision); err == nil {
			script = rev.StartScript
		}
	}
	res, err := codeEnvProveSnapshotFn(ctx, j.proveOptions(p, st, script, log), env.LayerChain)
	proof := res.Log
	if len(res.Ports) > 0 {
		ports := make([]string, len(res.Ports))
		for i, n := range res.Ports {
			ports[i] = fmt.Sprint(n)
		}
		proof += "Ports: " + strings.Join(ports, ", ") + "\n"
	}
	if len(res.Warnings) > 0 {
		proof += "Warnings: " + strings.Join(res.Warnings, "; ") + "\n"
	}
	env.ProofLog = codeTailString(j.scrubAll(proof, st))
	if err != nil {
		env.Status = store.CodeEnvFailed
		_ = j.store.PutEnvVersion(context.WithoutCancel(ctx), env)
		return err
	}
	for _, w := range res.Warnings {
		log("Warning: " + j.scrubAll(w, st))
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
