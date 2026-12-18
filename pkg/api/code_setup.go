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
	now := time.Now().UTC()
	if _, err := codeSetPersistStep(r.Context(), ps, p.ID, step, func(st *store.CodeSetupStepState) {
		*st = store.CodeSetupStepState{Status: store.CodeSetupInProgress, SessionID: meta.ID, StartedAt: &now}
	}); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	provErr := codePrepareProjectSession(r, ps, pool, p, meta.ID)
	resp := codeSessionView(r.Context(), r, pool, meta)
	if provErr != nil {
		slog.Warn("code setup session provisioning failed", "session", meta.ID, "error", provErr)
		resp.Status, resp.Error = CodeSessionError, provErr.Error()
	}
	respondJSON(w, http.StatusCreated, CodeSetupStartResponse{Session: resp, Kickoff: codeSetupKickoffs[step]})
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
		return false, "Call save_environment to build and prove the environment"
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
		return false, "Add smoke/test to env.yaml and save the environment"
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
func CodeCloudSetupContext(step store.CodeSetupStepID, p *store.CodeProject, workspace string) string {
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	var b strings.Builder
	b.WriteString("SETUP STEP — " + codeSetupTitles[step] + "\n")
	b.WriteString("This session works on one optional setup step of the project " + p.RepoOwner + "/" + p.RepoName + " (default branch " + branch + "). The repository is checked out in " + workspace + ".\n")
	b.WriteString("Repository map (computed statically, nothing was run):\n")
	b.WriteString(codeSetupRepoMapYAML(p.Setup.RepoMap))
	switch step {
	case store.CodeSetupUnderstand:
		b.WriteString(strings.Join([]string{
			"Goal: help the user understand the project and record it in AGENTS.md.",
			"- Survey the structure with cheap reads only (manifests, CI files, README, entry points). Do not build or install anything.",
			"- Write or update a concise AGENTS.md at the repository root: stack, layout, build/test/run commands, conventions.",
			"- Commit it and push with git_push, then call setup_step_complete.",
		}, "\n"))
	case store.CodeSetupEnvironment:
		b.WriteString(strings.Join([]string{
			"Goal: make this project's environment reproducible so new sessions start ready to run.",
			"1. First present the projects and services from the map and ask the user which to set up. For a single project, confirm briefly. In a monorepo, never set everything up without asking.",
			"2. Install only what the chosen projects need inside this container, including services such as Postgres or Redis (they run in this same container).",
			"3. Prefer installing dependencies over full builds; build only what is needed to start the app.",
			"4. Start the app and confirm its ports answer (curl http://localhost:<port>).",
			"5. Write .astonish/env.yaml (version 1: packages, install, build, start, ready ports, optional smoke checks and test command, non-secret env only) and an idempotent .astonish/start-services.sh that reflect exactly what worked. Never write secrets.",
			"6. Commit, then call save_environment: it pushes this branch and builds the environment in a clean container from the recipe. If the build or proof fails, read the error, fix the recipe and call save_environment again.",
		}, "\n"))
	case store.CodeSetupPreview:
		b.WriteString(strings.Join([]string{
			"Goal: make the app reachable through the live preview.",
			"- Make sure .astonish/start-services.sh starts the app bound to 0.0.0.0 on a fixed port, then run it.",
			"- Confirm the port answers, then call setup_step_complete.",
		}, "\n"))
	case store.CodeSetupChecks:
		b.WriteString(strings.Join([]string{
			"Goal: let every new environment prove itself.",
			"- From what you verified, add `smoke:` entries (port, path, expect) and a `test:` command to .astonish/env.yaml.",
			"- Commit, then call save_environment so the next proof runs them.",
		}, "\n"))
	case store.CodeSetupRefresh:
		b.WriteString(strings.Join([]string{
			"Goal: keep the environment in step with the default branch.",
			"- Explain that once .astonish/ is on " + branch + ", Astonish rebuilds the environment when env.yaml or lockfiles change there; until then it follows the branch the environment was built from.",
			"- Push this branch with git_push and help the user open a pull request: " + strings.TrimSuffix(p.RepoURL, "/") + "/compare/" + branch + "...<this branch>.",
			"- Then call setup_step_complete; it reports whether the recipe already reached " + branch + ".",
		}, "\n"))
	}
	b.WriteString("\nAsk the user instead of guessing; there is no time limit.")
	return b.String()
}

// codeCloudSetupSessionContext returns the setup context for a setup step
// session, or "".
func codeCloudSetupSessionContext(r *http.Request, sessionID, workspace string) string {
	p, step, ok := codeSetupStepForSession(r.Context(), codeProjectStore(r), sessionID)
	if !ok {
		return ""
	}
	return CodeCloudSetupContext(step, p, workspace)
}

// CodeSetupCompleteArgs are the arguments of setup_step_complete (none).
type CodeSetupCompleteArgs struct{}

// CodeSaveEnvironmentArgs are the arguments of save_environment.
type CodeSaveEnvironmentArgs struct {
	Message string `json:"message,omitempty" jsonschema:"Commit message for uncommitted changes (they are committed before the branch is pushed)."`
}

// codeSetupTools returns the setup tools of a setup step session (nil for
// other sessions). They run on the daemon with the request's token.
func codeSetupTools(r *http.Request, pool sandbox.ToolNodePool, sessionID string) []tool.Tool {
	ps := codeProjectStore(r)
	p, step, ok := codeSetupStepForSession(r.Context(), ps, sessionID)
	if !ok || pool == nil || pool.GetBackend() == nil {
		return nil
	}
	base := context.WithoutCancel(r.Context())
	token, _ := codeGitHubTokenFn(r)
	author := effectiveUserID(r)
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
	out := []tool.Tool{complete}
	if step == store.CodeSetupEnvironment || step == store.CodeSetupChecks {
		save, err := functiontool.New(functiontool.Config{
			Name:        "save_environment",
			Description: "Push this session's branch to GitHub and build, snapshot and prove the project environment from it in a clean container (from .astonish/env.yaml). Progress shows on the project page; the step completes when the environment is proven.",
		}, func(ctx tool.Context, args CodeSaveEnvironmentArgs) (map[string]any, error) {
			if token == "" {
				return map[string]any{"started": false, "message": "GitHub sign-in is needed; ask the user to click Connect GitHub"}, nil
			}
			cur, err := ps.GetProject(base, projectID)
			if err != nil {
				return map[string]any{"started": false, "message": err.Error()}, nil
			}
			if err := codeStartEnvironment(base, ps, pool, cur, sessionID, token, author, args.Message); err != nil {
				return map[string]any{"started": false, "message": err.Error()}, nil
			}
			return map[string]any{"started": true, "message": "Building the environment from this session's branch; follow it on the project page. If it fails, read the error there, fix the recipe and call save_environment again."}, nil
		})
		if err == nil {
			out = append(out, save)
		}
	}
	return out
}

// stepSync (environment) pushes the setup session's branch through the
// daemon and fetches it back as the bundle that is built.
func (j *codeJob) stepSync(ctx context.Context, p *store.CodeProject, log func(string), st *codePublishScratch) error {
	sid := p.Publish.SyncSessionID
	if sid == "" {
		return errors.New("internal: no setup session to build from")
	}
	if state, _ := j.backend.SessionState(ctx, sid); state != sandbox.SessionStateRunning {
		return errors.New("the setup session is not running; resume it and save the environment again")
	}
	t := codeSyncTarget{backend: j.backend, ws: j.ws, sessionID: sid, project: p, token: j.token}
	unlock := codeSyncLock(sid)
	branch, err := func() (string, error) {
		defer unlock()
		if err := t.link(ctx); err != nil {
			return "", err
		}
		msg := j.syncMessage
		if msg == "" {
			msg = "Update Astonish environment"
		}
		return t.push(ctx, msg)
	}()
	if err != nil {
		return err
	}
	log("Pushed " + branch + " to " + p.RepoOwner + "/" + p.RepoName)
	bundle, sha, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, j.token)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", branch, err)
	}
	st.setBundle(bundle)
	log("Commit " + sha)
	_, err = j.update(ctx, func(cur *store.CodeProject) {
		cur.Publish.CommitSHA = sha
		cur.Setup.EnvBranch = branch
	})
	p.Publish.CommitSHA = sha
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
		st.Status, st.CompletedAt, st.Note = store.CodeSetupDone, &now, ""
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
}
