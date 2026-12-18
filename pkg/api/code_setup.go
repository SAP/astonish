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
	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud setup steps: optional, redoable conversations that follow an
// import (understand the project, set up the environment, live preview,
// smoke checks and tests, keep it fresh). Each step runs in its own personal
// chat session; completion is checked by Astonish, never just declared.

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
	store.CodeSetupChecks:      "Smoke checks and tests",
	store.CodeSetupRefresh:     "Keep it fresh",
}

// codeSetupKickoffs are the first user message of each step session.
var codeSetupKickoffs = map[store.CodeSetupStepID]string{
	store.CodeSetupUnderstand:  "Help me understand this project and write AGENTS.md.",
	store.CodeSetupEnvironment: "Let's set up the environment for this project.",
	store.CodeSetupPreview:     "Let's get the live preview working.",
	store.CodeSetupChecks:      "Let's add smoke checks and a test baseline.",
	store.CodeSetupRefresh:     "Let's make sure the environment stays up to date.",
}

func codeValidSetupStep(id store.CodeSetupStepID) bool {
	_, ok := codeSetupTitles[id]
	return ok
}

// codeSetupAdvice returns the advice and its reason for step id of p.
func codeSetupAdvice(p *store.CodeProject, id store.CodeSetupStepID) (CodeSetupAdvice, string) {
	m := p.Setup.RepoMap
	switch id {
	case store.CodeSetupChecks:
		if p.CurrentEnv <= 0 {
			return CodeSetupAfterEnvironment, "Available once the environment is set up"
		}
		return CodeSetupRecommended, "Prove every new environment really serves the app"
	case store.CodeSetupRefresh:
		if p.CurrentEnv <= 0 {
			return CodeSetupAfterEnvironment, "Available once the environment is set up"
		}
		return CodeSetupRecommended, "Rebuild the environment when the default branch changes it"
	}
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
			return CodeSetupNotNeeded, "Documentation only — nothing to run"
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
// completion (an env exists, the recipe is on the default branch, the
// current proof ran checks) is shown without rewriting stored state.
func codeSetupView(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject) CodeProjectSetupView {
	out := CodeProjectSetupView{RepoMap: p.Setup.RepoMap, Steps: []CodeSetupStepView{}}
	var env *store.CodeEnvVersion
	if p.CurrentEnv > 0 {
		env, _ = ps.GetEnvVersion(ctx, p.ID, p.CurrentEnv)
	}
	for _, id := range store.CodeSetupSteps() {
		st := p.Setup.Step(id)
		advice, reason := codeSetupAdvice(p, id)
		v := CodeSetupStepView{
			ID: id, Title: codeSetupTitles[id], Status: st.Status, Advice: string(advice), Reason: reason,
			SessionID: st.SessionID, StartedAt: st.StartedAt, CompletedAt: st.CompletedAt, Note: st.Note,
			Branch: st.Branch, PRNumber: st.PRNumber, PRURL: st.PRURL,
		}
		if v.Status != store.CodeSetupDone && codeSetupDerivedDone(p, env, id) {
			v.Status = store.CodeSetupDone
		}
		out.Steps = append(out.Steps, v)
	}
	return out
}

// codeEnvRanChecks reports whether an env's proof ran smoke checks or
// recorded a test baseline.
func codeEnvRanChecks(env *store.CodeEnvVersion) bool {
	return env != nil && (strings.TrimSpace(env.TestBaseline) != "" || strings.Contains(env.ProofLog, "smoke "))
}

func codeSetupDerivedDone(p *store.CodeProject, env *store.CodeEnvVersion, id store.CodeSetupStepID) bool {
	switch id {
	case store.CodeSetupEnvironment:
		return p.CurrentEnv > 0
	case store.CodeSetupRefresh:
		return p.CurrentEnv > 0 && p.Setup.RecipeOnDefault
	case store.CodeSetupChecks:
		return codeEnvRanChecks(env)
	}
	return false
}

// codeSetupStepForSession returns the project and setup step a session
// belongs to.
func codeSetupStepForSession(ctx context.Context, ps store.CodeProjectStore, sessionID string) (*store.CodeProject, store.CodeSetupStepID, bool) {
	if ps == nil || sessionID == "" {
		return nil, "", false
	}
	b, err := ps.GetBinding(ctx, sessionID)
	if err != nil || b == nil {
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
	if tok, err := codeGitHubTokenFn(r); err != nil || tok == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubNotConnected.Error())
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
	provErr := codePrepareProjectSession(r, ps, pool, p, meta.ID)
	if provErr == nil {
		branch := codeSetupBranch(step, meta.ID)
		if err := codeCheckoutSetupBranch(r.Context(), pool.GetBackend(), meta.ID, codeWorkspace(pool), branch); err != nil {
			provErr = err
		} else {
			_, _ = codeSetPersistStep(r.Context(), ps, p.ID, step, func(st *store.CodeSetupStepState) { st.Branch = branch })
		}
	}
	resp := codeSessionView(r.Context(), r, pool, meta)
	if provErr != nil {
		slog.Warn("code setup session provisioning failed", "session", meta.ID, "error", provErr)
		resp.Status, resp.Error = CodeSessionError, provErr.Error()
	}
	respondJSON(w, http.StatusCreated, CodeSetupStartResponse{Session: resp, Kickoff: codeSetupKickoffs[step]})
}

// codeRefreshRepoMap recomputes the repo map from the default branch tip
// when a setup step starts, so the step sees the current repository (and
// maps written by older versions gain new fields). Best effort.
func codeRefreshRepoMap(r *http.Request, ps store.CodeProjectStore, p *store.CodeProject) {
	token, _ := codeGitHubTokenFn(r)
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

// codeSetupBranch is the session's own branch for a setup step. Setup work
// never lands on the default branch directly; Save opens a pull request.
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
		return false, "Ask the user to test the app and click Save as environment"
	case store.CodeSetupPreview:
		if _, code, err := run(cd + "test -f " + shellQuote(envbuilder.StartScript)); err != nil || code != 0 {
			return false, "Add " + envbuilder.StartScript + " that starts the app"
		}
		ports, err := codeScanPortsFn(ctx, c.backend, c.sessionID)
		if err != nil {
			return false, "Could not scan ports: " + err.Error()
		}
		if len(ports) == 0 {
			return false, "Nothing is listening yet: start the app from " + envbuilder.StartScript + " (bind 0.0.0.0)"
		}
		return true, fmt.Sprintf("The preview is listening on port %d", ports[0])
	case store.CodeSetupChecks:
		if p.CurrentEnv > 0 {
			if env, err := c.ps.GetEnvVersion(ctx, p.ID, p.CurrentEnv); err == nil && codeEnvRanChecks(env) {
				return true, fmt.Sprintf("Env v%d runs the checks", p.CurrentEnv)
			}
		}
		return false, "Add smoke/test to env.yaml, then ask the user to click Save as environment"
	case store.CodeSetupRefresh:
		branch := p.DefaultBranch
		if branch == "" {
			branch = "main"
		}
		bundle, _, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, c.token)
		if err != nil {
			return false, "Could not read " + branch + ": " + codeScrub(err.Error(), c.token)
		}
		defer os.Remove(bundle)
		files, _, cleanup, err := codeBundleFilesFn(ctx, bundle)
		if err != nil {
			return false, "Could not read " + branch + ": " + err.Error()
		}
		cleanup()
		if !files[envbuilder.RecipePath] {
			return false, "Merge the branch with .astonish/ into " + branch
		}
		if cur, err := c.ps.GetProject(ctx, p.ID); err == nil && !cur.Setup.RecipeOnDefault {
			cur.Setup.RecipeOnDefault = true
			_ = c.ps.UpdateProject(ctx, cur)
		}
		return true, "The environment follows " + branch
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
	token, _ := codeGitHubTokenFn(r)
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

// codeStartEnvironment starts an environment job building Env v(max+1)
// from the setup session's branch. The job is registered before any state
// is written. Returns errCodeJobRunning when a pipeline already runs.
func codeStartEnvironment(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, sessionID, token, author, message string) error {
	if p.CloneURL == "" {
		return errors.New("the project has no repository yet")
	}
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
	title := "session " + sessionID
	if len(sessionID) > 8 {
		title = "session " + sessionID[:8]
	}
	cur.Publish = store.CodePublishState{
		Kind: store.CodeJobEnvironment, Steps: codePendingSteps(store.CodeJobEnvironment),
		TargetVersion: target, Reason: "Set up from " + title, SyncSessionID: sessionID,
	}
	cur.Status = store.CodeProjectPublishing
	if err := ps.UpdateProject(ctx, cur); err != nil {
		codeJobDone(p.ID)
		return err
	}
	job := codeNewJobCtx(ctx, ps, pool, p.ID, token, author)
	job.kind = store.CodeJobEnvironment
	job.syncMessage = strings.TrimSpace(message)
	go job.run(jctx)
	return nil
}

// CodeProjectEnvironmentHandler handles POST
// /api/code/projects/{id}/environment {sessionId, message?}: build, prove
// and publish the next env version from a session's branch.
func CodeProjectEnvironmentHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
		Message   string `json:"message"`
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
	if codeRunnerActive(req.SessionID) {
		respondError(w, http.StatusConflict, "Wait for the agent to finish")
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
	if state, _ := pool.GetBackend().SessionState(r.Context(), req.SessionID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "Resume the session to save its environment")
		return
	}
	err = codeStartEnvironment(r.Context(), ps, pool, p, req.SessionID, token, effectiveUserID(r), req.Message)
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
		Recipe          bool       `yaml:"astonish_env_yaml"`
		StartScript     bool       `yaml:"astonish_start_script"`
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
	setupBranch := p.Setup.Step(step).Branch
	if setupBranch == "" {
		setupBranch = codeSetupBranch(step, "<session>")
	}
	b.WriteString("Git: this session works on its own branch " + setupBranch + ", never on " + branch + ". Do not commit, push, merge or switch branches yourself. When the user clicks Save, Astonish commits everything on this branch, pushes it and opens a pull request into " + branch + ".\n")
	if m := p.Setup.RepoMap; m != nil && len(m.DockerHints) > 0 {
		if dockerCapable {
			b.WriteString("Docker: the repository uses Docker (" + strings.Join(m.DockerHints, "; ") + "). Ask the user whether this environment must run Docker containers itself (compose services, building images, integration tests). If yes: call enable_docker, add `requires: [docker]` to .astonish/env.yaml, and write start-services.sh assuming Docker is already running (the platform starts it) — pull or build images there, because images are not saved with the environment. If no, install the services natively. Never mount or reach a host Docker socket.\n")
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
			"Goal: make this project's environment reproducible so new sessions start ready to run.",
			"1. Inspect cheaply first: manifests, Makefile targets, README/AGENTS.md, CI files and documented setup commands (for example `make build-all`, `make install`, `astonish setup`). In a monorepo, ask which projects and services to set up; never set everything up without asking.",
			"2. Before installing or building anything, call setup_checklist with `items`: the concrete steps you plan, in order — exact toolchain versions (\"Install Go 1.26.1\"), the project's own commands (prefer its Makefile targets and CLI setup commands such as `astonish setup` over writing config by hand), one item per service to start with its port (\"Start daemon on :9393\"), and the recipe files (.astonish/env.yaml, .astonish/start-services.sh). If a config file has to be written by hand, make that its own item and say so.",
			"3. Ask the user with ask_user whether the checklist looks right. Apply their corrections by calling setup_checklist again with the full `items` list, and ask again if the change was large.",
			"4. Execute in order. Before each item call setup_checklist with `updates` to mark it running; after it, mark it done, failed or skipped with a short note. Install only what the chosen projects need, including services such as Postgres or Redis (they run in this same container). Prefer installing dependencies over full builds. Run long commands with shell_command background: true and poll with process_read.",
			"5. Start every long-running process (servers, web UIs, dev servers, watchers, databases) with service_start, never nohup or &, so it shows in the Services tab. Make .astonish/start-services.sh idempotent and start each one with `astonish-service start <name> --port <port> -- <command>`. Confirm the ports answer (curl http://localhost:<port>).",
			"6. Write .astonish/env.yaml (version 1: packages, install, build, start, ready ports, optional smoke checks and test command, requires, non-secret env only) reflecting exactly what worked. Never write secrets.",
			"7. Stop and hand over: tell the user what runs where and what to check in Preview, Services and the terminal, then ask them to click Save as environment when it works for them. Saving commits this branch, pushes it, opens a pull request and builds the environment in a clean container.",
			"8. After the user saves, use environment_status to follow the build. If it fails, read the failed step's error, fix the recipe and ask the user to save again.",
		}, "\n"))
	case store.CodeSetupPreview:
		b.WriteString(strings.Join([]string{
			"Goal: make the app reachable through the live preview.",
			"- Make sure .astonish/start-services.sh starts the app bound to 0.0.0.0 on a fixed port, then run it.",
			"- Confirm the port answers, ask the user to check the Preview tab, then call setup_step_complete.",
		}, "\n"))
	case store.CodeSetupChecks:
		b.WriteString(strings.Join([]string{
			"Goal: let every new environment prove itself.",
			"- From what you verified, add `smoke:` entries (port, path, expect) and a `test:` command to .astonish/env.yaml.",
			"- Ask the user to click Save as environment so the next proof runs them; follow the build with environment_status.",
		}, "\n"))
	case store.CodeSetupRefresh:
		b.WriteString(strings.Join([]string{
			"Goal: keep the environment in step with the default branch.",
			"- Explain that once .astonish/ is on " + branch + ", Astonish rebuilds the environment when env.yaml or lockfiles change there; until then it follows the branch the environment was built from.",
			"- Use environment_status to find the pull request Save opened, and help the user get it reviewed and merged.",
			"- Then call setup_step_complete; it reports whether the recipe already reached " + branch + ".",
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
	return true, "Docker " + strings.TrimSpace(ver) + " is running. Add `requires: [docker]` to .astonish/env.yaml so environments include it; the platform starts Docker before start-services.sh. Pull or build images in start-services.sh: images are not saved with the environment."
}

// codeDockerTools returns enable_docker for project-bound Code Cloud sessions.
func codeDockerTools(r *http.Request, pool sandbox.ToolNodePool, sessionID string) []tool.Tool {
	ps := codeProjectStore(r)
	if ps == nil || pool == nil || pool.GetBackend() == nil || sessionID == "" {
		return nil
	}
	if b, err := ps.GetBinding(r.Context(), sessionID); err != nil || b == nil {
		return nil
	}
	backend := pool.GetBackend()
	token, _ := codeGitHubTokenFn(r)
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
	token, _ := codeGitHubTokenFn(r)
	enabled, msg := codeEnableDocker(r.Context(), pool.GetBackend(), m.ID, []string{token})
	respondJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "message": msg})
}

// CodeSetupCompleteArgs are the arguments of setup_step_complete (none).
type CodeSetupCompleteArgs struct{}

// codeEnvironmentStatus summarises the environment build for the agent.
func codeEnvironmentStatus(p *store.CodeProject, sessionID string) map[string]any {
	out := map[string]any{"currentEnv": p.CurrentEnv, "projectStatus": p.Status}
	if p.Publish.Kind != "" {
		run := map[string]any{"kind": p.Publish.Kind, "targetVersion": p.Publish.TargetVersion, "fromThisSession": p.Publish.SyncSessionID == sessionID}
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
		if p.Publish.PushError != "" {
			run["pushError"] = p.Publish.PushError
		}
		if p.Publish.PRURL != "" {
			run["pullRequest"] = p.Publish.PRURL
		}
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
	token, _ := codeGitHubTokenFn(r)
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
			return map[string]any{"done": false, "message": err.Error()}, nil
		}
		done, msg, err := c.complete(cctx, cur, step)
		if err != nil {
			msg = err.Error()
		}
		return map[string]any{"done": done, "message": msg}, nil
	})
	if err != nil {
		slog.Warn("code setup tools", "session", sessionID, "error", err)
		return nil
	}
	status, err := functiontool.New(functiontool.Config{
		Name:        "environment_status",
		Description: "Show the project's environment build: the current env version, the last or running pipeline with each step's status and error, the setup branch, push problems and the pull request. Use it after the user clicks Save as environment.",
	}, func(ctx tool.Context, _ CodeSetupCompleteArgs) (map[string]any, error) {
		cur, err := ps.GetProject(ctx, projectID)
		if err != nil {
			return map[string]any{"error": err.Error()}, nil
		}
		return codeEnvironmentStatus(cur, sessionID), nil
	})
	out := []tool.Tool{complete}
	if err == nil {
		out = append(out, status)
	}
	return out
}

// codeSetupSaveResult is the outcome of saving a setup session's work.
type codeSetupSaveResult struct {
	Branch    string
	Head      string
	Bundle    string // host bundle of the commit (caller removes it)
	Pushed    bool
	PushError string
	PRNumber  int
	PRURL     string
	PRError   string
}

// codeSaveSetupBranch commits the setup session's changes on its own branch,
// pushes the branch (never forced, never the default branch) and opens — or
// reuses — a pull request into the default branch. A refused push or PR is
// reported, not fatal: the returned bundle always holds the commit, so the
// environment can still be built from exactly what the user saved.
func codeSaveSetupBranch(ctx context.Context, gh githubclient.Config, t codeSyncTarget, step store.CodeSetupStepID, message string, log func(string)) (codeSetupSaveResult, error) {
	var res codeSetupSaveResult
	p := t.project
	def := p.DefaultBranch
	if def == "" {
		def = "main"
	}
	unlock := codeSyncLock(t.sessionID)
	defer unlock()
	if err := t.link(ctx); err != nil {
		return res, err
	}
	// Sessions started before setup branches existed sit on the default
	// branch: move their work onto the session's own branch first.
	cur, _, _, _ := t.exec(ctx, "cd "+shellQuote(t.ws)+" && git symbolic-ref --short -q HEAD")
	if b := strings.TrimSpace(cur); b == "" || b == def {
		if err := codeCheckoutSetupBranch(ctx, t.backend, t.sessionID, t.ws, codeSetupBranch(step, t.sessionID)); err != nil {
			return res, err
		}
	}
	if message == "" {
		message = "Astonish: " + strings.ToLower(codeSetupTitles[step])
	}
	branch, head, bundle, err := t.prepare(ctx, message)
	if err != nil {
		return res, err
	}
	res.Branch, res.Head, res.Bundle = branch, head, bundle
	log("Committed " + branch + " at " + head)
	if branch == def {
		res.PushError = "refusing to push to the default branch " + def
		return res, nil
	}
	if t.token == "" {
		res.PushError = "GitHub is not connected"
		return res, nil
	}
	if err := t.upload(ctx, bundle, branch, head); err != nil {
		res.PushError = err.Error()
		log("Could not push " + branch + ": " + res.PushError)
		return res, nil
	}
	res.Pushed = true
	log("Pushed " + branch + " to " + p.RepoOwner + "/" + p.RepoName)
	client := gh.WithToken(t.token)
	if pulls, err := client.ListPulls(ctx, p.RepoOwner, p.RepoName, p.RepoOwner+":"+branch, "open"); err == nil && len(pulls) > 0 {
		res.PRNumber, res.PRURL = pulls[0].Number, pulls[0].HTMLURL
	} else {
		body := "Opened from Astonish Code Cloud (" + codeSetupTitles[step] + ").\n\n" +
			"Changes made and tested in a Code Cloud setup session. `.astonish/` describes how to build and start this project's environment."
		pr, err := client.CreatePull(ctx, p.RepoOwner, p.RepoName, branch, def, "Astonish: "+strings.ToLower(codeSetupTitles[step]), body)
		if err != nil {
			res.PRError = codeScrub(err.Error(), t.token)
			log("Could not open a pull request: " + res.PRError)
			return res, nil
		}
		res.PRNumber, res.PRURL = pr.Number, pr.HTMLURL
	}
	log(fmt.Sprintf("Pull request #%d: %s", res.PRNumber, res.PRURL))
	return res, nil
}

// codeRecordSave stores a save's branch, PR and push error on the step.
func codeRecordSave(st *store.CodeSetupStepState, res codeSetupSaveResult) {
	st.Branch = res.Branch
	if res.PRURL != "" {
		st.PRNumber, st.PRURL = res.PRNumber, res.PRURL
	}
	switch {
	case res.PushError != "":
		st.Note = "Saved in the session but not pushed: " + res.PushError
	case res.PRError != "":
		st.Note = "Pushed " + res.Branch + " but could not open a pull request: " + res.PRError
	}
}

// stepSync (environment) saves the setup session's work — commit on its own
// branch, push, pull request — and builds from that commit.
func (j *codeJob) stepSync(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	sid := p.Publish.SyncSessionID
	if sid == "" {
		return errors.New("internal: no setup session to build from")
	}
	if state, _ := j.backend.SessionState(ctx, sid); state != sandbox.SessionStateRunning {
		return errors.New("the setup session is not running; resume it and save the environment again")
	}
	step := store.CodeSetupEnvironment
	if s := p.Setup.Step(store.CodeSetupChecks); s.SessionID == sid {
		step = store.CodeSetupChecks
	}
	t := codeSyncTarget{backend: j.backend, ws: j.ws, sessionID: sid, project: p, token: j.token}
	res, err := codeSaveSetupBranch(ctx, j.gh, t, step, j.syncMessage, log)
	if err != nil {
		return err
	}
	st.setBundle(res.Bundle)
	_, err = j.update(ctx, func(cur *store.CodeProject) {
		cur.Publish.CommitSHA = res.Head
		cur.Publish.PushError = res.PushError
		cur.Publish.PRNumber, cur.Publish.PRURL = res.PRNumber, res.PRURL
		if res.Pushed {
			cur.Setup.EnvBranch = res.Branch
		}
		s := cur.Setup.Step(step)
		if s.SessionID == sid {
			codeRecordSave(&s, res)
			cur.Setup.SetStep(step, s)
		}
	})
	p.Publish.CommitSHA = res.Head
	return err
}

// codeMarkEnvironmentSteps marks the setup steps an environment job
// completed: the environment step of the session it was built from, and
// the checks step when the proof ran smoke checks or a test baseline.
func codeMarkEnvironmentSteps(cur *store.CodeProject, env *store.CodeEnvVersion) {
	sid := cur.Publish.SyncSessionID
	if sid == "" {
		return
	}
	now := time.Now().UTC()
	mark := func(id store.CodeSetupStepID) {
		st := cur.Setup.Step(id)
		if st.SessionID != sid {
			return
		}
		st.Status, st.CompletedAt = store.CodeSetupDone, &now
		if cur.Publish.PushError == "" {
			st.Note = ""
		}
		cur.Setup.SetStep(id, st)
	}
	mark(store.CodeSetupEnvironment)
	if codeEnvRanChecks(env) {
		mark(store.CodeSetupChecks)
	}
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
	router.HandleFunc("/api/code/sessions/{id}/docker", CodeSessionDockerHandler).Methods("POST")
}
