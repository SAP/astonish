package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Session startup runs in the background: create handlers return a
// "starting" session immediately, and the steps below run in a goroutine.
// The tracker is process-local; after a daemon restart the session shows
// the container's real state and Retry or Resume recovers it. Nothing is
// built or run on start (no start script, no Makefile target).

// CodeStartupStepID names one startup step.
type CodeStartupStepID string

const (
	CodeStartupContainer CodeStartupStepID = "container"
	CodeStartupCode      CodeStartupStepID = "code"
	CodeStartupSecrets   CodeStartupStepID = "secrets"
	CodeStartupDocker    CodeStartupStepID = "docker"
	CodeStartupReady     CodeStartupStepID = "ready"
)

// CodeStartupStepStatus is a startup step's state.
type CodeStartupStepStatus string

const (
	CodeStartupPending CodeStartupStepStatus = "pending"
	CodeStartupRunning CodeStartupStepStatus = "running"
	CodeStartupDone    CodeStartupStepStatus = "done"
	CodeStartupFailed  CodeStartupStepStatus = "failed"
	CodeStartupSkipped CodeStartupStepStatus = "skipped"
)

// CodeStartupStep is one step of the startup view.
type CodeStartupStep struct {
	ID     CodeStartupStepID     `json:"id"`
	Label  string                `json:"label"`
	Status CodeStartupStepStatus `json:"status"`
}

// CodeStartupView is the startup progress shown in the session.
type CodeStartupView struct {
	Steps      []CodeStartupStep `json:"steps"`
	Current    CodeStartupStepID `json:"current,omitempty"`
	Error      string            `json:"error,omitempty"`
	FailedStep CodeStartupStepID `json:"failedStep,omitempty"`
	Done       bool              `json:"done"`
	StartedAt  string            `json:"startedAt,omitempty"`
	FinishedAt string            `json:"finishedAt,omitempty"`
}

type codeStartupRun struct {
	view    CodeStartupView
	running bool
}

type codeStartupTracker struct {
	mu   sync.Mutex
	runs map[string]*codeStartupRun
}

var codeStartup = &codeStartupTracker{runs: map[string]*codeStartupRun{}}

// begin records a new run; false when one is already running.
func (t *codeStartupTracker) begin(id string, steps []CodeStartupStep) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r, ok := t.runs[id]; ok && r.running {
		return false
	}
	t.runs[id] = &codeStartupRun{running: true, view: CodeStartupView{Steps: steps, StartedAt: time.Now().UTC().Format(time.RFC3339)}}
	return true
}

func (t *codeStartupTracker) step(id string, step CodeStartupStepID, st CodeStartupStepStatus) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.runs[id]
	if !ok {
		return
	}
	for i := range r.view.Steps {
		if r.view.Steps[i].ID == step {
			r.view.Steps[i].Status = st
		}
	}
	if st == CodeStartupRunning {
		r.view.Current = step
	}
}

func (t *codeStartupTracker) fail(id string, step CodeStartupStepID, err error, token string) {
	t.step(id, step, CodeStartupFailed)
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.runs[id]
	if !ok {
		return
	}
	r.running = false
	r.view.FailedStep = step
	r.view.Error = codeScrub(err.Error(), token)
	r.view.FinishedAt = time.Now().UTC().Format(time.RFC3339)
}

func (t *codeStartupTracker) finish(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.runs[id]
	if !ok {
		return
	}
	r.running = false
	r.view.Done = true
	r.view.Current = ""
	r.view.FinishedAt = time.Now().UTC().Format(time.RFC3339)
}

// get returns a copy of the run's view.
func (t *codeStartupTracker) get(id string) (CodeStartupView, bool, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.runs[id]
	if !ok {
		return CodeStartupView{}, false, false
	}
	v := r.view
	v.Steps = append([]CodeStartupStep(nil), r.view.Steps...)
	return v, r.running, true
}

func (t *codeStartupTracker) forget(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.runs, id)
}

// codeApplyStartup overlays the tracker on a session view: a running
// startup is "starting", a failed one is "error".
func codeApplyStartup(resp *CodeSessionResponse) {
	v, running, ok := codeStartup.get(resp.ID)
	if !ok {
		return
	}
	resp.Startup = &v
	switch {
	case running:
		resp.Status = CodeSessionStarting
	case v.Error != "":
		resp.Status, resp.Error = CodeSessionError, v.Error
	}
}

// codeStartupPlan is what a session's startup does.
type codeStartupPlan struct {
	project   *store.CodeProject
	setupStep store.CodeSetupStepID
	ps        store.CodeProjectStore
	// branch is the branch to check out; empty means the default branch.
	branch string
}

// checkoutBranch is the branch the startup checks out: the plan's branch,
// else the project's default branch, else main.
func (pl codeStartupPlan) checkoutBranch() string {
	if pl.branch != "" {
		return pl.branch
	}
	if pl.project != nil && pl.project.DefaultBranch != "" {
		return pl.project.DefaultBranch
	}
	return "main"
}

func codeStartupSteps(plan codeStartupPlan, docker bool) []CodeStartupStep {
	label := "Starting container"
	if plan.project != nil && plan.project.CurrentEnv > 0 {
		label = fmt.Sprintf("Starting container from Env v%d", plan.project.CurrentEnv)
	}
	steps := []CodeStartupStep{{ID: CodeStartupContainer, Label: label, Status: CodeStartupPending}}
	if plan.project != nil {
		steps = append(steps,
			CodeStartupStep{ID: CodeStartupCode, Label: "Getting the latest " + plan.checkoutBranch(), Status: CodeStartupPending},
			CodeStartupStep{ID: CodeStartupSecrets, Label: "Applying project secrets", Status: CodeStartupPending},
		)
	}
	if docker {
		steps = append(steps, CodeStartupStep{ID: CodeStartupDocker, Label: "Starting Docker", Status: CodeStartupPending})
	}
	return append(steps, CodeStartupStep{ID: CodeStartupReady, Label: "Ready", Status: CodeStartupPending})
}

// codeStartSessionAsync starts the session's startup in the background and
// returns at once. The request is cloned without cancellation so the tenant
// scope, stores and the GitHub token lookup keep working after the response.
func codeStartSessionAsync(r *http.Request, pool sandbox.ToolNodePool, sessionID string, plan codeStartupPlan) bool {
	_, docker := sandbox.SupportsNestedDocker(pool.GetBackend())
	if !codeStartup.begin(sessionID, codeStartupSteps(plan, docker)) {
		return false
	}
	r2 := r.Clone(context.WithoutCancel(r.Context()))
	go codeRunStartup(r2, pool, sessionID, plan, docker)
	return true
}

func codeRunStartup(r *http.Request, pool sandbox.ToolNodePool, id string, plan codeStartupPlan, docker bool) {
	ctx, cancel := context.WithTimeout(r.Context(), codeProvisionTimeout+2*codeShortStepTimeout)
	defer cancel()
	token, _ := codeProjectToken(r, plan.project)
	run := func(step CodeStartupStepID, fn func() error) bool {
		codeStartup.step(id, step, CodeStartupRunning)
		if err := fn(); err != nil {
			slog.Warn("code session startup failed", "session", id, "step", step, "error", codeScrub(err.Error(), token))
			codeStartup.fail(id, step, err, token)
			return false
		}
		codeStartup.step(id, step, CodeStartupDone)
		return true
	}
	p := plan.project
	if !run(CodeStartupContainer, func() error {
		return codeProvisionContainer(ctx, r, pool, id)
	}) {
		return
	}
	if p != nil {
		if !run(CodeStartupCode, func() error {
			if p.CurrentEnv <= 0 {
				sctx, scancel := context.WithTimeout(ctx, codeShortStepTimeout)
				defer scancel()
				return codeSeedCheckoutFn(sctx, pool.GetBackend(), codeWorkspace(pool), p, id, token, plan.checkoutBranch())
			}
			if err := codeAlignCheckout(r, pool, p, id, plan.checkoutBranch()); err != nil {
				return err
			}
			t := codeSyncTarget{backend: pool.GetBackend(), ws: codeWorkspace(pool), sessionID: id, project: p}
			if err := t.link(ctx); err != nil {
				slog.Info("code project session: link origin", "session", id, "error", err)
			}
			return nil
		}) {
			return
		}
		if !run(CodeStartupSecrets, func() error { return codeProvisionSecrets(ctx, r, pool, p, id) }) {
			return
		}
		// Setup step extras (the understand step's own branch) come after
		// the checkout.
		if plan.setupStep != "" && plan.ps != nil {
			if !run(CodeStartupCode, func() error { return codePrepareSetupSession(r, plan.ps, pool, p, plan.setupStep, id) }) {
				return
			}
		}
	}
	if docker {
		run(CodeStartupDocker, func() error {
			codeDockerUp(ctx, pool, id)
			return nil
		})
	}
	if p != nil && token != "" {
		if ps := codeProjectStore(r); ps != nil {
			codeSessionStartRefresh(ctx, ps, pool, p, token)
		}
	}
	codeStartup.step(id, CodeStartupReady, CodeStartupDone)
	codeStartup.finish(id)
}

// codeDockerUp starts the nested Docker engine when the environment
// installed it (a no-op otherwise). Best effort: reports whether it ran.
func codeDockerUp(ctx context.Context, pool sandbox.ToolNodePool, id string) bool {
	if pool == nil || pool.GetBackend() == nil {
		return false
	}
	if _, ok := sandbox.SupportsNestedDocker(pool.GetBackend()); !ok {
		return false
	}
	ws := codeWorkspace(pool)
	cmd := "cd " + shellQuote(ws) + " 2>/dev/null; [ -r " + envbuilder.SecretEnvPath + " ] && . " + envbuilder.SecretEnvPath + "; " + envbuilder.DockerUpCommand()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := pool.GetBackend().Exec(ctx, id, sandbox.ExecSpec{Command: []string{"sh", "-c", cmd}})
	if err != nil || res == nil {
		slog.Info("code docker up", "session", id, "error", err)
		return false
	}
	if res.ExitCode != 0 {
		slog.Info("code docker up exited", "session", id, "code", res.ExitCode, "stderr", strings.TrimSpace(string(res.Stderr)))
	}
	return true
}

// codeResumeTargets restarts the Makefile targets that were running when
// the session was paused (filled in by the Makefile services).
var codeResumeTargets = func(ctx context.Context, backend sandbox.Backend, id, token string) error { return nil }

// CodeSessionStartupRetryHandler handles POST /api/code/sessions/{id}/startup/retry.
func CodeSessionStartupRetryHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	v, running, tracked := codeStartup.get(m.ID)
	if running {
		respondError(w, http.StatusConflict, "the session is already starting")
		return
	}
	if (!tracked || v.Error == "") && pool.GetBackend() != nil {
		if st, err := pool.GetBackend().SessionState(r.Context(), m.ID); err == nil && st == sandbox.SessionStateRunning {
			respondError(w, http.StatusConflict, "the session is already running")
			return
		}
	}
	plan := codeStartupPlan{}
	if ps := codeProjectStore(r); ps != nil {
		if p := codeBoundProject(r, m.ID); p != nil {
			plan.project, plan.ps = p, ps
			plan.branch = codeContainerBranchFn(r.Context(), pool, m.ID, p)
		}
	}
	codeStartSessionAsync(r, pool, m.ID, plan)
	respondJSON(w, http.StatusAccepted, codeSessionView(r.Context(), r, pool, *m))
}

// codeContainerBranchFn is the test seam for codeContainerBranch.
var codeContainerBranchFn = codeContainerBranch

// codeContainerBranch is the non-default branch the session's checkout is
// on (so a startup retry keeps it), or "" for the default branch, no
// checkout or a branch without an origin ref.
func codeContainerBranch(ctx context.Context, pool sandbox.ToolNodePool, id string, p *store.CodeProject) string {
	if pool == nil || pool.GetBackend() == nil || p == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, codeShortStepTimeout)
	defer cancel()
	script := "cd " + shellQuote(codeWorkspace(pool)) + " 2>/dev/null || exit 0\n" +
		`b=$(git symbolic-ref --short -q HEAD) || exit 0
git show-ref -q --verify "refs/remotes/origin/$b" && printf '%s' "$b"
exit 0
`
	res, err := pool.GetBackend().Exec(ctx, id, sandbox.ExecSpec{Command: []string{"sh", "-c", script}})
	if err != nil || res == nil || res.ExitCode != 0 {
		return ""
	}
	b := strings.TrimSpace(string(res.Stdout))
	def := p.DefaultBranch
	if def == "" {
		def = "main"
	}
	if b == "" || b == def || !codeValidBranch(b) {
		return ""
	}
	return b
}
