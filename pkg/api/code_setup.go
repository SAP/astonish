package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"gopkg.in/yaml.v3"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud setup steps: optional, redoable conversations that follow an
// import (understand the project, set up the environment, live preview).
// Each step runs in its own personal chat session; completion is checked by
// Astonish, never just declared. The former checks and refresh steps are
// legacy: their stored state decodes but they are no longer offered.

// CodeSetupAdvice is the recommendation shown for a setup step.
type CodeSetupAdvice string

const (
	CodeSetupRecommended      CodeSetupAdvice = "recommended"
	CodeSetupOptional         CodeSetupAdvice = "optional"
	CodeSetupNotNeeded        CodeSetupAdvice = "not_needed"
	CodeSetupAfterEnvironment CodeSetupAdvice = "after_environment"
)

// codeSetupTitles are the display titles of the setup steps.
var codeSetupTitles = map[store.CodeSetupStepID]string{
	store.CodeSetupUnderstand:  "Understand the project",
	store.CodeSetupEnvironment: "Set up the environment",
	store.CodeSetupPreview:     "Live preview",
}

// codeSetupKickoffs are the first user message of each step session.
var codeSetupKickoffs = map[store.CodeSetupStepID]string{
	store.CodeSetupUnderstand:  "Help me understand this project and write AGENTS.md.",
	store.CodeSetupEnvironment: "Let's set up the environment for this project.",
	store.CodeSetupPreview:     "Let's get the live preview working.",
}

func codeValidSetupStep(id store.CodeSetupStepID) bool {
	_, ok := codeSetupTitles[id]
	return ok
}

// codeSetupAdvice returns the advice and its reason for step id of p.
func codeSetupAdvice(p *store.CodeProject, id store.CodeSetupStepID) (CodeSetupAdvice, string) {
	m := p.Setup.RepoMap
	if m == nil {
		return CodeSetupOptional, "The repository has not been mapped"
	}
	switch id {
	case store.CodeSetupUnderstand:
		if m.HasAgentsMD {
			return CodeSetupOptional, "AGENTS.md found"
		}
		return CodeSetupRecommended, "No AGENTS.md yet"
	case store.CodeSetupEnvironment:
		if m.Shape == "docs" {
			return CodeSetupOptional, "Documentation only — save a session if you want tools installed"
		}
		what := strings.Join(m.Languages, ", ")
		if what == "" {
			what = "source code"
		}
		n := len(m.Manifests)
		if n == 1 {
			return CodeSetupRecommended, "Found " + what + " (1 manifest)"
		}
		return CodeSetupRecommended, fmt.Sprintf("Found %s (%d manifests)", what, n)
	case store.CodeSetupPreview:
		if m.Shape == "docs" {
			return CodeSetupNotNeeded, "Documentation only — nothing to run"
		}
		if len(m.WebHints) > 0 {
			return CodeSetupRecommended, "Web app found in " + m.WebHints[0]
		}
		return CodeSetupOptional, "No web app detected"
	}
	return CodeSetupOptional, ""
}

// codeSetupView builds the setup section of a project view. Derived
// completion (an env exists) is shown without rewriting stored state.
func codeSetupView(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject) CodeProjectSetupView {
	out := CodeProjectSetupView{RepoMap: p.Setup.RepoMap, Steps: []CodeSetupStepView{}}
	_ = ctx
	_ = ps
	for _, id := range store.CodeSetupSteps() {
		st := p.Setup.Step(id)
		advice, reason := codeSetupAdvice(p, id)
		v := CodeSetupStepView{
			ID: id, Title: codeSetupTitles[id], Status: st.Status, Advice: string(advice), Reason: reason,
			SessionID: st.SessionID, StartedAt: st.StartedAt, CompletedAt: st.CompletedAt, Note: st.Note,
			Branch: st.Branch, PRNumber: st.PRNumber, PRURL: st.PRURL,
		}
		if v.Status != store.CodeSetupDone && codeSetupDerivedDone(p, id) {
			v.Status = store.CodeSetupDone
		}
		out.Steps = append(out.Steps, v)
	}
	return out
}

func codeSetupDerivedDone(p *store.CodeProject, id store.CodeSetupStepID) bool {
	return id == store.CodeSetupEnvironment && p.CurrentEnv > 0
}

// codeSetupStepForSession returns the project and setup step a session
// belongs to.
func codeSetupStepForSession(ctx context.Context, ps store.CodeProjectStore, sessionID string) (*store.CodeProject, store.CodeSetupStepID, bool) {
	if ps == nil || sessionID == "" {
		return nil, "", false
	}
	b, err := ps.GetBinding(ctx, sessionID)
	if err != nil || b == nil || b.ProjectID == "" {
		return nil, "", false
	}
	p, err := ps.GetProject(ctx, b.ProjectID)
	if err != nil || p == nil {
		return nil, "", false
	}
	for _, id := range store.CodeSetupSteps() {
		if st, ok := p.Setup.Steps[id]; ok && st.SessionID == sessionID {
			return p, id, true
		}
	}
	return nil, "", false
}

// codeSetPersistStep updates one step of the freshly loaded project.
func codeSetPersistStep(ctx context.Context, ps store.CodeProjectStore, projectID string, id store.CodeSetupStepID, fn func(st *store.CodeSetupStepState)) (*store.CodeProject, error) {
	cur, err := ps.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	st := cur.Setup.Step(id)
	fn(&st)
	cur.Setup.SetStep(id, st)
	if err := ps.UpdateProject(ctx, cur); err != nil {
		return nil, err
	}
	return cur, nil
}

// CodeSetupStartResponse is returned when a setup step session starts.
type CodeSetupStartResponse struct {
	Session CodeSessionResponse `json:"session"`
	Kickoff string              `json:"kickoff"`
}

// CodeSetupStartHandler handles POST /api/code/projects/{id}/setup/{step}:
// start (or redo) a setup step in a new personal session.
func CodeSetupStartHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	step := store.CodeSetupStepID(mux.Vars(r)["step"])
	if !codeValidSetupStep(step) {
		respondError(w, http.StatusBadRequest, "Unknown setup step")
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	if p.CloneURL == "" {
		respondError(w, http.StatusConflict, "Available once the repository is created")
		return
	}
	if tok, err := codeProjectToken(r, p); err != nil || tok == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(codeProjectGitHost(p)).Error())
		return
	}
	if !codeRequireProjectSecrets(w, r, p) {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	meta, err := codeCreateChatSession(r, codeSetupTitles[step]+" — "+p.Name)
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
	codeRefreshRepoMap(r, ps, p)
	now := time.Now().UTC()
	if _, err := codeSetPersistStep(r.Context(), ps, p.ID, step, func(st *store.CodeSetupStepState) {
		*st = store.CodeSetupStepState{Status: store.CodeSetupInProgress, SessionID: meta.ID, StartedAt: &now}
	}); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	codeStartSessionAsync(r, pool, meta.ID, codeStartupPlan{project: p, setupStep: step, ps: ps})
	resp := codeSessionView(r.Context(), r, pool, meta)
	respondJSON(w, http.StatusCreated, CodeSetupStartResponse{Session: resp, Kickoff: codeSetupKickoffs[step]})
}

// codePrepareSetupSession readies a step session: the understand step works
// on its own branch (AGENTS.md is a code change the user commits); the
// other steps never touch the repository and need nothing extra.
func codePrepareSetupSession(r *http.Request, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, step store.CodeSetupStepID, sessionID string) error {
	if step != store.CodeSetupUnderstand {
		return nil
	}
	branch := codeSetupBranch(step, sessionID)
	if err := codeCheckoutSetupBranch(r.Context(), pool.GetBackend(), sessionID, codeWorkspace(pool), branch); err != nil {
		return err
	}
	_, _ = codeSetPersistStep(r.Context(), ps, p.ID, step, func(st *store.CodeSetupStepState) { st.Branch = branch })
	return nil
}

// codeRefreshRepoMap recomputes the repo map from the default branch tip
// when a setup step starts, so the step sees the current repository (and
// maps written by older versions gain new fields). Best effort.
func codeRefreshRepoMap(r *http.Request, ps store.CodeProjectStore, p *store.CodeProject) {
	token, _ := codeProjectToken(r, p)
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	bundle, sha, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, token)
	if err != nil {
		slog.Info("code setup: refresh repo map", "project", p.ID, "error", codeScrub(err.Error(), token))
		return
	}
	defer os.Remove(bundle)
	m := codeRepoMapFromBundle(ctx, bundle, sha)
	if m.Error != "" && m.FileCount == 0 {
		return
	}
	cur, err := ps.GetProject(r.Context(), p.ID)
	if err != nil {
		return
	}
	cur.Setup.RepoMap = m
	if err := ps.UpdateProject(r.Context(), cur); err == nil {
		p.Setup.RepoMap = m
	}
}

// codeSetupBranch is the understand step session's own branch (AGENTS.md
// is a code change). Environment steps never create branches.
func codeSetupBranch(step store.CodeSetupStepID, sessionID string) string {
	id := sessionID
	if len(id) > 8 {
		id = id[:8]
	}
	return "astonish/" + string(step) + "-" + id
}

// codeCheckoutSetupBranch creates (or switches to) branch in the session
// checkout, starting from the current commit. Idempotent.
func codeCheckoutSetupBranch(ctx context.Context, backend sandbox.Backend, sessionID, ws, branch string) error {
	if !codeValidBranch(branch) {
		return fmt.Errorf("invalid setup branch %q", branch)
	}
	b := shellQuote(branch)
	script := "cd " + shellQuote(ws) + " && if git rev-parse -q --verify \"refs/heads/\"" + b + " >/dev/null; then git checkout -q " + b + "; else git checkout -q -b " + b + "; fi"
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
	if err != nil {
		return fmt.Errorf("create branch %s: %w", branch, err)
	}
	if res != nil && res.ExitCode != 0 {
		return fmt.Errorf("create branch %s: %s", branch, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// codeSetupChecker runs completion checks for one step session.
type codeSetupChecker struct {
	ps        store.CodeProjectStore
	backend   sandbox.Backend
	pool      sandbox.ToolNodePool
	ws        string
	sessionID string
	token     string
}

// codeScanPortsFn is the test seam for the preview check's port scan.
var codeScanPortsFn = codeScanPorts

// check reports whether step is complete for p; message explains why not.
func (c codeSetupChecker) check(ctx context.Context, p *store.CodeProject, step store.CodeSetupStepID) (bool, string) {
	run := func(script string) (string, int, error) {
		res, err := c.backend.Exec(ctx, c.sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
		if err != nil {
			return "", -1, err
		}
		if res == nil {
			return "", -1, errors.New("no exec result")
		}
		return string(res.Stdout), res.ExitCode, nil
	}
	cd := "cd " + shellQuote(c.ws) + " && "
	switch step {
	case store.CodeSetupUnderstand:
		out, code, err := run(cd + "git ls-files --error-unmatch AGENTS.md >/dev/null 2>&1 && git status --porcelain -- AGENTS.md")
		if err != nil {
			return false, "Could not inspect the workspace: " + err.Error()
		}
		if code != 0 || strings.TrimSpace(out) != "" {
			return false, "Commit AGENTS.md first"
		}
		return true, "AGENTS.md is committed"
	case store.CodeSetupEnvironment:
		if p.Setup.Step(step).Status == store.CodeSetupDone {
			return true, fmt.Sprintf("Env v%d is ready", p.CurrentEnv)
		}
		return false, "Ask the user to click Save as environment when everything works"
	case store.CodeSetupPreview:
		ports, err := codeScanPortsFn(ctx, c.backend, c.sessionID)
		if err != nil {
			return false, "Could not scan ports: " + err.Error()
		}
		if len(ports) == 0 {
			return false, "Nothing is listening yet: run the Makefile target that starts the app (bound to 0.0.0.0) with make_run"
		}
		return true, fmt.Sprintf("The preview is listening on port %d", ports[0])
	case store.CodeSetupChecks, store.CodeSetupRefresh:
		return false, "This step was removed"
	}
	return false, "Unknown setup step"
}

// complete runs the check for the session's step and persists the result.
func (c codeSetupChecker) complete(ctx context.Context, p *store.CodeProject, step store.CodeSetupStepID) (bool, string, error) {
	done, msg := c.check(ctx, p, step)
	now := time.Now().UTC()
	_, err := codeSetPersistStep(ctx, c.ps, p.ID, step, func(st *store.CodeSetupStepState) {
		if st.SessionID == "" {
			st.SessionID = c.sessionID
		}
		if done {
			st.Status, st.CompletedAt, st.Note = store.CodeSetupDone, &now, ""
		} else {
			if st.Status != store.CodeSetupDone {
				st.Status = store.CodeSetupInProgress
			}
			st.Note = msg
		}
	})
	return done, msg, err
}

// codeSetupSessionFor resolves the setup step of a session owned by the
// caller and bound to the project in the URL, or writes an error.
func codeSetupSessionFor(w http.ResponseWriter, r *http.Request, ps store.CodeProjectStore, p *store.CodeProject, sessionID string) bool {
	if _, ok := getCodeSessionMeta(w, r, sessionID); !ok {
		return false
	}
	b, err := ps.GetBinding(r.Context(), sessionID)
	if err != nil || b == nil || b.ProjectID != p.ID {
		respondError(w, http.StatusNotFound, "Session not found")
		return false
	}
	return true
}

// CodeSetupCompleteResponse is the result of a completion check.
type CodeSetupCompleteResponse struct {
	Done    bool                `json:"done"`
	Message string              `json:"message"`
	Project CodeProjectResponse `json:"project"`
}

// CodeSetupCompleteHandler handles POST
// /api/code/projects/{id}/setup/{step}/complete {sessionId}.
func CodeSetupCompleteHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	step := store.CodeSetupStepID(mux.Vars(r)["step"])
	if !codeValidSetupStep(step) {
		respondError(w, http.StatusBadRequest, "Unknown setup step")
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	if !codeSetupSessionFor(w, r, ps, p, req.SessionID) {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	token, _ := codeProjectToken(r, p)
	c := codeSetupChecker{ps: ps, backend: pool.GetBackend(), pool: pool, ws: codeWorkspace(pool), sessionID: req.SessionID, token: token}
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	done, msg, err := c.complete(ctx, p, step)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cur, err := ps.GetProject(r.Context(), p.ID); err == nil {
		p = cur
	}
	respondJSON(w, http.StatusOK, CodeSetupCompleteResponse{Done: done, Message: msg, Project: codeProjectView(r.Context(), ps, p, effectiveUserID(r))})
}

// codeStartEnvironment starts an environment job that snapshots sessionID
// as Env v(max+1). The job is registered before any state is written.
// Returns errCodeJobRunning when a pipeline already runs.
func codeStartEnvironment(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, sessionID, token, author, note string) error {
	if codeJobRunning(p.ID) {
		return errCodeJobRunning
	}
	jctx, started := codeJobStart(p.ID, ctx)
	if !started {
		return errCodeJobRunning
	}
	cur, err := ps.GetProject(ctx, p.ID)
	if err != nil {
		codeJobDone(p.ID)
		return err
	}
	versions, err := ps.ListEnvVersions(ctx, p.ID)
	if err != nil {
		codeJobDone(p.ID)
		return err
	}
	target := cur.CurrentEnv
	for _, v := range versions {
		if v.Version > target {
			target = v.Version
		}
	}
	target++
	reason := "Saved from session " + codeShortID(sessionID)
	if n := strings.TrimSpace(note); n != "" {
		if len(n) > 300 {
			n = n[:300]
		}
		reason += ": " + n
	}
	cur.Publish = store.CodePublishState{
		Kind: store.CodeJobEnvironment, Steps: codePendingSteps(store.CodeJobEnvironment),
		TargetVersion: target, Reason: reason, SnapshotSessionID: sessionID,
	}
	cur.Status = store.CodeProjectPublishing
	if err := ps.UpdateProject(ctx, cur); err != nil {
		codeJobDone(p.ID)
		return err
	}
	job := codeNewJobCtx(ctx, ps, pool, p.ID, token, author)
	job.kind = store.CodeJobEnvironment
	go job.run(jctx)
	return nil
}

// codeEnvironmentSession checks that sessionID is the caller's running
// session bound to p and idle, or writes an error.
func codeEnvironmentSession(w http.ResponseWriter, r *http.Request, ps store.CodeProjectStore, p *store.CodeProject, pool sandbox.ToolNodePool, sessionID string) bool {
	if !codeSetupSessionFor(w, r, ps, p, sessionID) {
		return false
	}
	if state, _ := pool.GetBackend().SessionState(r.Context(), sessionID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "Resume the session to save its environment")
		return false
	}
	return true
}

// CodeProjectEnvironmentHandler handles POST
// /api/code/projects/{id}/environment {sessionId, note?}: snapshot one of
// the caller's project sessions as the next env version, prove it in a
// fresh container and publish it. The repository is not changed.
func CodeProjectEnvironmentHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
		Message   string `json:"message"`
		Note      string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if !codeEnvironmentSession(w, r, ps, p, pool, req.SessionID) {
		return
	}
	if _, ok := sandbox.SupportsSnapshot(pool.GetBackend()); !ok {
		respondError(w, http.StatusNotImplemented, sandbox.ErrSnapshotUnsupported.Error())
		return
	}
	if codeRunnerActive(req.SessionID) {
		respondError(w, http.StatusConflict, "Wait for the agent to finish")
		return
	}
	if codeJobRunning(p.ID) {
		respondError(w, http.StatusConflict, errCodeJobRunning.Error())
		return
	}
	token, _ := codeProjectToken(r, p)
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = strings.TrimSpace(req.Message)
	}
	err = codeStartEnvironment(r.Context(), ps, pool, p, req.SessionID, token, effectiveUserID(r), note)
	switch {
	case errors.Is(err, errCodeJobRunning):
		respondError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cur, err := ps.GetProject(r.Context(), p.ID); err == nil {
		p = cur
	}
	respondJSON(w, http.StatusAccepted, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

// CodeEnvironmentPreview is GET /api/code/projects/{id}/environment/preview:
// what Save as environment would capture.
type CodeEnvironmentPreview struct {
	Supported           bool     `json:"supported"`
	Message             string   `json:"message,omitempty"`
	SizeBytes           int64    `json:"sizeBytes"`
	Excludes            []string `json:"excludes"`
	TrackedChanges      []string `json:"trackedChanges"`
	TotalTrackedChanges int      `json:"totalTrackedChanges"`
	Services            []string `json:"services"`
	Branch              string   `json:"branch"`
}

// codeEnvironmentPreview inspects sessionID for the Save dialog.
func codeEnvironmentPreview(ctx context.Context, backend sandbox.Backend, ws, sessionID, token, branch string) CodeEnvironmentPreview {
	out := CodeEnvironmentPreview{Excludes: append([]string(nil), sandbox.DefaultSnapshotExcludes...), TrackedChanges: []string{}, Services: []string{}, Branch: branch}
	snap, ok := sandbox.SupportsSnapshot(backend)
	if !ok {
		out.Message = sandbox.ErrSnapshotUnsupported.Error()
		return out
	}
	out.Supported = true
	if n, err := snap.SnapshotSize(ctx, sessionID, sandbox.SnapshotOptions{Exclude: sandbox.DefaultSnapshotExcludes}); err == nil {
		out.SizeBytes = n
	} else {
		slog.Info("code environment preview: size", "session", sessionID, "error", err)
	}
	if res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", "cd " + shellQuote(ws) + " && git status --porcelain --untracked-files=no"}}); err == nil && res != nil && res.ExitCode == 0 {
		for _, l := range strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n") {
			if strings.TrimSpace(l) == "" {
				continue
			}
			out.TotalTrackedChanges++
			if len(out.TrackedChanges) < 20 {
				out.TrackedChanges = append(out.TrackedChanges, strings.TrimSpace(l))
			}
		}
	}
	if services, err := codeListServices(ctx, backend, sessionID, token); err == nil {
		for _, s := range services {
			if s.Status == CodeServiceRunning {
				out.Services = append(out.Services, s.Name)
			}
		}
	}
	return out
}

// CodeProjectEnvironmentPreviewHandler handles GET
// /api/code/projects/{id}/environment/preview?sessionId=.
func CodeProjectEnvironmentPreviewHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	sid := r.URL.Query().Get("sessionId")
	if !codeEnvironmentSession(w, r, ps, p, pool, sid) {
		return
	}
	token, _ := codeProjectToken(r, p)
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
	defer cancel()
	respondJSON(w, http.StatusOK, codeEnvironmentPreview(ctx, pool.GetBackend(), codeWorkspace(pool), sid, token, branch))
}

// codeSetupRepoMapYAML renders the repo map compactly for the agent.
func codeSetupRepoMapYAML(m *store.CodeRepoMap) string {
	if m == nil {
		return "repository map: not available\n"
	}
	type manifest struct {
		Path string `yaml:"path"`
		Kind string `yaml:"kind"`
	}
	view := struct {
		Shape           string     `yaml:"shape"`
		Files           int        `yaml:"files"`
		Languages       []string   `yaml:"languages,omitempty"`
		Manifests       []manifest `yaml:"manifests,omitempty"`
		Workspaces      []string   `yaml:"workspaces,omitempty"`
		ComposeServices []string   `yaml:"compose_services,omitempty"`
		WebHints        []string   `yaml:"web_apps,omitempty"`
		CIFiles         []string   `yaml:"ci_files,omitempty"`
		AgentsMD        bool       `yaml:"agents_md"`
		Recipe          bool       `yaml:"repo_has_legacy_env_yaml"`
		StartScript     bool       `yaml:"repo_has_legacy_start_script"`
		Note            string     `yaml:"note,omitempty"`
	}{m.Shape, m.FileCount, m.Languages, nil, m.Workspaces, m.ComposeServices, m.WebHints, m.CIFiles, m.HasAgentsMD, m.HasRecipe, m.HasStartScript, m.Error}
	for i, mf := range m.Manifests {
		if i >= 60 {
			view.Note = strings.TrimSpace(view.Note + fmt.Sprintf(" (%d more manifests not shown)", len(m.Manifests)-i))
			break
		}
		view.Manifests = append(view.Manifests, manifest{mf.Path, mf.Kind})
	}
	raw, err := yaml.Marshal(view)
	if err != nil {
		return ""
	}
	return string(raw)
}

// CodeCloudSetupContext is the extra per-turn context of a setup step
// session: the step goal, the repository map and how to finish the step.
func CodeCloudSetupContext(step store.CodeSetupStepID, p *store.CodeProject, workspace string, dockerCapable bool) string {
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	var b strings.Builder
	b.WriteString("SETUP STEP — " + codeSetupTitles[step] + "\n")
	b.WriteString("This session works on one optional setup step of the project " + p.RepoOwner + "/" + p.RepoName + " (default branch " + branch + "). The repository is checked out in " + workspace + ".\n")
	b.WriteString("Repository map (computed statically, nothing was run):\n")
	b.WriteString(codeSetupRepoMapYAML(p.Setup.RepoMap))
	if step == store.CodeSetupUnderstand {
		setupBranch := p.Setup.Step(step).Branch
		if setupBranch == "" {
			setupBranch = codeSetupBranch(step, "<session>")
		}
		b.WriteString("Git: this session works on its own branch " + setupBranch + ", never on " + branch + ". Do not push, merge or switch branches yourself.\n")
	} else {
		b.WriteString("Git: this step does not change the repository; do not commit. Never create a .astonish/ folder in the repository.\n")
	}
	if m := p.Setup.RepoMap; m != nil && len(m.DockerHints) > 0 {
		if dockerCapable {
			b.WriteString("Docker: the repository uses Docker (" + strings.Join(m.DockerHints, "; ") + "). Ask the user whether this environment must run Docker containers itself (compose services, building images, integration tests). If yes, call enable_docker; new sessions start Docker automatically, but images are not saved with the environment, so pull or build them in a Makefile target the user runs. If no, install the services natively. Never mount or reach a host Docker socket.\n")
		} else {
			b.WriteString("Docker: the repository uses Docker (" + strings.Join(m.DockerHints, "; ") + "), but Docker is not available on this sandbox backend; install the services natively.\n")
		}
	}
	switch step {
	case store.CodeSetupUnderstand:
		b.WriteString(strings.Join([]string{
			"Goal: help the user understand the project and record it in AGENTS.md.",
			"- Survey the structure with cheap reads only (manifests, CI files, README, entry points). Do not build or install anything.",
			"- Write or update a concise AGENTS.md at the repository root: stack, layout, build/test/run commands, conventions.",
			"- Then ask the user to review it and click Mark step done (or call setup_step_complete when they confirm).",
		}, "\n"))
	case store.CodeSetupEnvironment:
		b.WriteString(strings.Join([]string{
			"Goal: get the project working in this session the way the user wants. The environment is a snapshot of this container: when the user clicks Save as environment, Astonish saves everything installed and configured here (packages, toolchains, files, the workspace's ignored files such as node_modules and build output) as the project's environment, except /tmp, caches, logs and shell history. New sessions start from it on the latest " + branch + ".",
			"1. Inspect cheaply first: manifests, Makefile targets, README/AGENTS.md, CI files and documented setup commands. Projects differ — some need nothing installed (text, docs, scripts). In a monorepo, ask which projects and services to set up; never set everything up without asking.",
			"2. Before installing or building anything, call setup_checklist with `items`: the concrete steps you plan, in order (exact toolchain versions, the project's own setup commands, one item per service with its port). Ask the user with ask_user whether it looks right and apply their corrections.",
			"3. Execute in order, marking items running/done/failed/skipped with setup_checklist `updates`. Run long commands with shell_command background: true and poll with process_read.",
			"4. Start every long-running process (servers, dev servers, watchers, databases) with make_run or service_start, never nohup or &, so it shows in the Services tab. Nothing runs automatically when a session starts.",
			"5. Makefile: the project's runnable tasks live in its Makefile, shown as targets in the Services tab. Read the repository's Makefile (make_targets) and tell the user its main targets. If there is none, create a Makefile in " + workspace + " with targets for build, test, dev/run (bound to 0.0.0.0 on a fixed port) and the project's other common tasks, each with a `## description` comment. Do not commit it: Save as environment keeps it in the snapshot and the user decides later whether to commit it. If the repository already has a Makefile, propose changes to the user instead of editing it silently — changes to tracked files only last once committed. Suggest which targets to pin to the session header.",
			"Secrets: when the code needs a credential (API key, password, OAuth client, a credentials file), call project_secret_declare with where it must appear (environment variable and/or file). Never write secret values into files or the repository, and never ask for them in chat: secrets are injected at session start, and saving fails if a secret value is found in a file. Ask the user to provide the value in Project settings → Required secrets.",
			"6. Uncommitted changes to tracked files are not kept (new sessions use the latest " + branch + "); commit code changes on a branch if they matter.",
			"7. Hand over: tell the user what to run from the Services tab (which targets build, test and serve), then ask them to click Save as environment when it works for them. After they save, follow it with environment_status; the proof boots a fresh container and lists the Makefile targets.",
		}, "\n"))
	case store.CodeSetupPreview:
		b.WriteString(strings.Join([]string{
			"Goal: make the app reachable through the live preview.",
			"- Make sure a Makefile target starts the app bound to 0.0.0.0 on a fixed port, then run it with make_run.",
			"- Confirm the port answers, ask the user to check the Preview tab, then call setup_step_complete.",
		}, "\n"))
	}
	b.WriteString("\nAsk the user instead of guessing; there is no time limit.")
	return b.String()
}

// codeCloudSetupSessionContext returns the setup context for a setup step
// session, or "".
func codeCloudSetupSessionContext(r *http.Request, sessionID, workspace string, dockerCapable bool) string {
	p, step, ok := codeSetupStepForSession(r.Context(), codeProjectStore(r), sessionID)
	if !ok {
		return ""
	}
	return CodeCloudSetupContext(step, p, workspace, dockerCapable)
}

// codeDockerCapable reports whether the pool's backend can run Docker inside
// sessions.
func codeDockerCapable(pool sandbox.ToolNodePool) bool {
	if pool == nil {
		return false
	}
	_, ok := sandbox.SupportsNestedDocker(pool.GetBackend())
	return ok
}

// codeSessionDataHint is the per-turn note about the session data folder;
// "" when the pool's backend has none.
func codeSessionDataHint(pool sandbox.ToolNodePool) string {
	if pool == nil {
		return ""
	}
	if _, ok := sandbox.SupportsSessionData(pool.GetBackend()); !ok {
		return ""
	}
	return "Persistent scratch: " + sandbox.SessionDataPath + " (env " + sandbox.SessionDataEnv + ") is regular storage, not the overlay root. Put anything that stores overlay/image layers or whiteout files (.wh.*) there — e.g. an inner Astonish (ASTONISH_SANDBOX_DIR=" + sandbox.SessionDataPath + "/astonish, set automatically by its Makefile), buildkit, containers/storage — and large caches. It is kept across pause/resume but NOT saved into environments; recreate its contents from the repo/Makefile."
}

// Timeouts of enable_docker's steps.
const (
	codeDockerInstallTimeout = 15 * time.Minute
	codeDockerUpTimeout      = 2 * time.Minute
)

// codeEnableDocker installs and starts a Docker engine inside the session.
// It never commits, pushes or saves anything.
func codeEnableDocker(ctx context.Context, backend sandbox.Backend, sessionID string, forbidden []string) (bool, string) {
	nd, ok := sandbox.SupportsNestedDocker(backend)
	if !ok {
		return false, sandbox.ErrNestedDockerUnsupported.Error()
	}
	scrub := func(s string) string {
		for _, f := range forbidden {
			s = codeScrub(s, f)
		}
		return s
	}
	if err := nd.PrepareNestedDocker(ctx, sessionID); err != nil {
		return false, scrub(err.Error())
	}
	run := func(script string, timeout time.Duration) (string, bool) {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := backend.Exec(cctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-c", script}})
		if err != nil {
			return scrub(err.Error()), false
		}
		out := strings.TrimSpace(string(res.Stdout) + "\n" + string(res.Stderr))
		if len(out) > 2000 {
			out = out[len(out)-2000:]
		}
		return scrub(out), res.ExitCode == 0
	}
	if out, ok := run(envbuilder.DockerInstallScript(), codeDockerInstallTimeout); !ok {
		return false, "Installing Docker failed: " + out
	}
	if out, ok := run(envbuilder.DockerUpPath, codeDockerUpTimeout); !ok {
		return false, "Starting Docker failed: " + out
	}
	ver, ok := run("docker info --format '{{.ServerVersion}}'", codeExecTimeout)
	if !ok {
		return false, "Docker did not answer: " + ver
	}
	if i := strings.LastIndex(ver, "\n"); i >= 0 {
		ver = ver[i+1:]
	}
	return true, "Docker " + strings.TrimSpace(ver) + " is running, with docker buildx and docker compose. Do not install other Docker packages (docker.io, docker-buildx) from apt. Environments saved from this session include it; new sessions start Docker automatically. Pull or build images in a Makefile target the user runs: images are not saved with the environment."
}

// codeDockerTools returns enable_docker for project-bound Code Cloud sessions.
func codeDockerTools(r *http.Request, pool sandbox.ToolNodePool, sessionID string) []tool.Tool {
	ps := codeProjectStore(r)
	if ps == nil || pool == nil || pool.GetBackend() == nil || sessionID == "" {
		return nil
	}
	if b, err := ps.GetBinding(r.Context(), sessionID); err != nil || b == nil || b.ProjectID == "" {
		return nil
	}
	backend := pool.GetBackend()
	token := codeSessionToken(r, sessionID)
	t, err := functiontool.New(functiontool.Config{
		Name:        "enable_docker",
		Description: "Install and start a Docker engine in this session — only when the user agreed the project needs to run Docker itself. Docker data lives outside the environment snapshot; images are not saved with the environment. Returns enabled and a message.",
	}, func(ctx tool.Context, _ CodeSetupCompleteArgs) (map[string]any, error) {
		ok, msg := codeEnableDocker(ctx, backend, sessionID, []string{token})
		return map[string]any{"enabled": ok, "message": msg}, nil
	})
	if err != nil {
		slog.Warn("code docker tool", "session", sessionID, "error", err)
		return nil
	}
	return []tool.Tool{t}
}

// CodeSessionDockerHandler handles POST /api/code/sessions/{id}/docker: the
// same as the enable_docker tool, for the owner of the session.
func CodeSessionDockerHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	token := codeSessionToken(r, m.ID)
	enabled, msg := codeEnableDocker(r.Context(), pool.GetBackend(), m.ID, []string{token})
	respondJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "message": msg})
}

// CodeSetupCompleteArgs are the arguments of setup_step_complete (none).
type CodeSetupCompleteArgs struct{}

// codeEnvironmentStatus summarises the environment build for the agent.
func codeEnvironmentStatus(p *store.CodeProject, sessionID string) map[string]any {
	out := map[string]any{"currentEnv": p.CurrentEnv, "projectStatus": p.Status}
	if p.Publish.Kind != "" {
		run := map[string]any{"kind": p.Publish.Kind, "targetVersion": p.Publish.TargetVersion, "fromThisSession": p.Publish.SnapshotSessionID == sessionID || p.Publish.SyncSessionID == sessionID}
		var steps []map[string]any
		for _, st := range codeNormalizedSteps(p.Publish.EffectiveKind(), p.Publish.Steps) {
			e := map[string]any{"id": st.ID, "status": st.Status}
			if st.Error != "" {
				e["error"] = st.Error
			}
			if st.Status == store.CodeStepFailed || st.Status == store.CodeStepRunning {
				tail := st.Log
				if len(tail) > 3000 {
					tail = tail[len(tail)-3000:]
				}
				e["logTail"] = tail
			}
			steps = append(steps, e)
		}
		run["steps"] = steps
		out["lastRun"] = run
	}
	for _, id := range store.CodeSetupSteps() {
		if st := p.Setup.Step(id); st.SessionID == sessionID {
			out["setupStep"] = map[string]any{"id": id, "status": st.Status, "branch": st.Branch, "pullRequest": st.PRURL, "note": st.Note}
		}
	}
	return out
}

// codeSetupTools returns the setup tools of a setup step session (nil for
// other sessions). They run on the daemon with the request's token.
func codeSetupTools(r *http.Request, pool sandbox.ToolNodePool, sessionID string) []tool.Tool {
	ps := codeProjectStore(r)
	p, step, ok := codeSetupStepForSession(r.Context(), ps, sessionID)
	if !ok || pool == nil || pool.GetBackend() == nil {
		return nil
	}
	token, _ := codeProjectToken(r, p)
	projectID := p.ID
	c := codeSetupChecker{ps: ps, backend: pool.GetBackend(), pool: pool, ws: codeWorkspace(pool), sessionID: sessionID, token: token}
	complete, err := functiontool.New(functiontool.Config{
		Name:        "setup_step_complete",
		Description: "Check whether this session's setup step (" + codeSetupTitles[step] + ") is complete and record the result. Returns done and a message explaining what is still missing.",
	}, func(ctx tool.Context, _ CodeSetupCompleteArgs) (map[string]any, error) {
		cctx, cancel := context.WithTimeout(ctx, codeShortStepTimeout)
		defer cancel()
		cur, err := ps.GetProject(cctx, projectID)
		if err != nil {
			slog.Warn("code setup: setup_step_complete load project", "project", projectID, "error", err)
			return map[string]any{"done": false, "message": "Could not load the project; try again."}, nil
		}
		done, msg, err := c.complete(cctx, cur, step)
		if err != nil {
			slog.Warn("code setup: setup_step_complete", "project", projectID, "step", step, "error", err)
			msg = "Could not record the step; try again."
		}
		return map[string]any{"done": done, "message": msg}, nil
	})
	if err != nil {
		slog.Warn("code setup tools", "session", sessionID, "error", err)
		return nil
	}
	status, err := functiontool.New(functiontool.Config{
		Name:        "environment_status",
		Description: "Show the project's environment save: the current env version and the last or running pipeline (snapshot, prove, publish) with each step's status, error and log tail. Use it after the user clicks Save as environment.",
	}, func(ctx tool.Context, _ CodeSetupCompleteArgs) (map[string]any, error) {
		cur, err := ps.GetProject(ctx, projectID)
		if err != nil {
			slog.Warn("code setup: environment_status load project", "project", projectID, "error", err)
			return map[string]any{"error": "Could not load the project; try again."}, nil
		}
		return codeEnvironmentStatus(cur, sessionID), nil
	})
	out := []tool.Tool{complete}
	if err == nil {
		out = append(out, status)
	}
	if step == store.CodeSetupEnvironment {
		if declare, err := codeSecretDeclareTool(ps, projectID, c.ws); err == nil {
			out = append(out, declare)
		}
	}
	return out
}

// codeMarkEnvironmentSteps marks the environment setup step of the session
// an environment job snapshotted as done.
func codeMarkEnvironmentSteps(cur *store.CodeProject, env *store.CodeEnvVersion) {
	_ = env
	sid := cur.Publish.SnapshotSessionID
	if sid == "" {
		sid = cur.Publish.SyncSessionID
	}
	if sid == "" {
		return
	}
	now := time.Now().UTC()
	st := cur.Setup.Step(store.CodeSetupEnvironment)
	if st.SessionID != sid {
		return
	}
	st.Status, st.CompletedAt, st.Note = store.CodeSetupDone, &now, ""
	cur.Setup.SetStep(store.CodeSetupEnvironment, st)
}

// codeScanPorts returns the user ports listening in a session container.
func codeScanPorts(ctx context.Context, backend sandbox.Backend, sessionID string) ([]int, error) {
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-c", "cat /proc/net/tcp /proc/net/tcp6 2>/dev/null; true"}})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errors.New("no exec result")
	}
	return codeUserPorts(string(res.Stdout)), nil
}

func registerCodeSetupRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/setup/{step}", CodeSetupStartHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/setup/{step}/complete", CodeSetupCompleteHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/environment", CodeProjectEnvironmentHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/environment/preview", CodeProjectEnvironmentPreviewHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/docker", CodeSessionDockerHandler).Methods("POST")
}
