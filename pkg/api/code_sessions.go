package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud session lifecycle (/api/code/sessions). A cloud session is a chat
// session in the CodeCloudAppName namespace whose sandbox session shares its
// ID. Chat turns go through the ordinary /api/studio/chat endpoint; these
// handlers only add what chat lacks: eager provisioning, pause/resume,
// container terminal and (see code_preview.go) live previews.

const (
	codeProvisionTimeout = 120 * time.Second
	codeExecTimeout      = 30 * time.Second
	codeDefaultTitle     = "New session"
)

// CodeSessionResponse is the API view of a cloud session.
type CodeSessionResponse struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	Status    CodeSessionStatus `json:"status"`
	CreatedAt string            `json:"createdAt"`
	UpdatedAt string            `json:"updatedAt"`
	Container string            `json:"container,omitempty"`
	Workspace string            `json:"workspace"`
	IsRunning bool              `json:"isRunning"`
	Error     string            `json:"error,omitempty"`
	// Project binding (P2). Empty for standalone sessions.
	ProjectID  string `json:"projectId,omitempty"`
	EnvVersion int    `json:"envVersion,omitempty"`
	Role       string `json:"role,omitempty"`
	// Startup is the background startup progress (absent once forgotten,
	// e.g. after a daemon restart).
	Startup *CodeStartupView `json:"startup,omitempty"`
	// PausedReason is "idle" when the daemon paused the session after
	// inactivity (process-local; absent after a daemon restart).
	PausedReason     string `json:"pausedReason,omitempty"`
	PausedAt         string `json:"pausedAt,omitempty"`
	IdleLimitMinutes int    `json:"idleLimitMinutes,omitempty"`
	// Process summarises a non-terminal process run (sidebar label).
	Process *CodeSessionProcessSummary `json:"process,omitempty"`
}

// CodeSessionProcessSummary summarises a session's open process run.
type CodeSessionProcessSummary struct {
	Status string `json:"status"`
	Open   int    `json:"open"`
	Done   int    `json:"done"`
	Total  int    `json:"total"`
	// Reason says why an interrupted run cannot continue by itself.
	Reason string `json:"reason,omitempty"`
	// Gates counts approvals waiting for the user.
	Gates int `json:"gates,omitempty"`
}

type codeSessionMeta struct {
	ID, Title, UserID    string
	CreatedAt, UpdatedAt time.Time
}

// codeSandboxPool returns the shared chat sandbox pool. The same pool serves
// the chat runtime, so tools of later turns reuse the provisioned container.
func codeSandboxPool(r *http.Request) (sandbox.ToolNodePool, error) {
	return codeSandboxPoolCtx(r.Context())
}

// codeSandboxPoolCtx is codeSandboxPool for callers without a request
// (background jobs such as the refresh loop).
func codeSandboxPoolCtx(ctx context.Context) (sandbox.ToolNodePool, error) {
	cm := GetChatManager()
	if err := cm.ensureReady(ctx); err != nil {
		return nil, err
	}
	if cm.components == nil || cm.components.SandboxPool == nil || cm.components.SandboxPool.GetBackend() == nil {
		return nil, errCodeCloudNoSandbox
	}
	return cm.components.SandboxPool, nil
}

var errCodeCloudNoSandbox = errors.New("Code Cloud requires the sandbox to be enabled")

func codeWorkspace(pool sandbox.ToolNodePool) string {
	if pool == nil || pool.GetBackend() == nil {
		return CodeCloudWorkspaceFor("")
	}
	return CodeCloudWorkspaceFor(pool.GetBackend().Kind())
}

// codeSessionServices resolves the same session store Studio chat uses.
func codeSessionServices(r *http.Request) (session.Service, SessionTitleSetter) {
	if svc := store.FromRequest(r); svc != nil && svc.PersonalSessions != nil {
		return svc.PersonalSessions, svc.PersonalSessions
	}
	if svc := store.FromRequest(r); svc != nil && svc.Sessions != nil {
		return svc.Sessions, svc.Sessions
	}
	cm := GetChatManager()
	if cm.components == nil {
		return nil, nil
	}
	if fs := cm.fileStore(); fs != nil {
		return cm.components.SessionService, fs
	}
	return cm.components.SessionService, nil
}

// listCodeSessionMetas returns the caller's cloud sessions.
func listCodeSessionMetas(r *http.Request) ([]codeSessionMeta, error) {
	userID := effectiveUserID(r)
	var out []codeSessionMeta
	if svc := store.FromRequest(r); svc != nil && svc.PersonalSessions != nil {
		metas, err := svc.PersonalSessions.ListSessionMetas(r.Context(), CodeCloudAppName, userID)
		if err != nil {
			return nil, err
		}
		for _, m := range metas {
			out = append(out, codeSessionMeta{ID: m.ID, Title: m.Title, UserID: m.UserID, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt})
		}
		return out, nil
	}
	fs := GetChatManager().fileStore()
	if fs == nil {
		return nil, nil
	}
	metas, err := fs.ListSessionMetas(CodeCloudAppName, userID)
	if err != nil {
		return nil, err
	}
	for _, m := range metas {
		out = append(out, codeSessionMeta{ID: m.ID, Title: m.Title, UserID: m.UserID, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt})
	}
	return out, nil
}

// getCodeSessionMeta returns the owned cloud session or writes 404.
func getCodeSessionMeta(w http.ResponseWriter, r *http.Request, id string) (*codeSessionMeta, bool) {
	if !validSessionID.MatchString(id) {
		respondError(w, http.StatusNotFound, "Session not found")
		return nil, false
	}
	if !requireSessionIDOwner(w, r, id) {
		return nil, false
	}
	metas, err := listCodeSessionMetas(r)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	for i := range metas {
		if metas[i].ID == id {
			if pool, err := codeSandboxPool(r); err == nil {
				codeBindScope(r, pool, id)
			}
			return &metas[i], true
		}
	}
	respondError(w, http.StatusNotFound, "Session not found")
	return nil, false
}

// codeBindScope pins the session's sandbox registry scope to the caller's
// tenant. The scope lives in memory, so after a daemon restart a retained
// session would otherwise read as "gone" (fail-closed registry) until its
// next provision.
func codeBindScope(r *http.Request, pool sandbox.ToolNodePool, id string) {
	if pool == nil {
		return
	}
	if tc := store.TenantContextFrom(r.Context()); tc != nil && (tc.OrgSlug != "" || tc.TeamSlug != "") {
		pool.SetSessionScope(id, tc.OrgSlug, tc.TeamSlug)
	}
}

func codeContainerName(r *http.Request, id string) string {
	if reg, err := sandboxSessionRegistryForRequest(r); err == nil && reg != nil {
		if name := reg.GetContainerName(id); name != "" {
			return name
		}
	}
	return ""
}

func codeRunnerActive(id string) bool {
	runner := getChatRunnerRegistry().Get(id)
	return runner != nil && !runner.IsDone()
}

func codeSessionView(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, m codeSessionMeta) CodeSessionResponse {
	resp := CodeSessionResponse{
		ID: m.ID, Title: m.Title, Status: CodeSessionGone,
		CreatedAt: m.CreatedAt.Format(time.RFC3339), UpdatedAt: m.UpdatedAt.Format(time.RFC3339),
		Workspace: codeWorkspace(pool), IsRunning: codeRunnerActive(m.ID),
		Container: codeContainerName(r, m.ID),
	}
	if resp.Title == "" {
		resp.Title = codeDefaultTitle
	}
	if pool != nil && pool.GetBackend() != nil {
		codeBindScope(r, pool, m.ID)
		if state, err := pool.GetBackend().SessionState(ctx, m.ID); err == nil {
			resp.Status = codeStatusFromSandbox(state)
		}
	}
	if b := codeBinding(r, m.ID); b != nil {
		if b.ProjectID != "" {
			resp.ProjectID, resp.EnvVersion, resp.Role = b.ProjectID, b.EnvVersion, string(b.Role)
		}
		resp.Process = codeSessionProcessSummary(ctx, codeProjectStore(r), m.ID)
	}
	codeApplyStartup(&resp)
	var rec *store.SandboxSession
	if resp.Status == CodeSessionPaused {
		if reg, err := sandboxSessionRegistryForRequest(r); err == nil && reg != nil {
			rec, _ = reg.GetSession(m.ID)
		}
	}
	codeApplyIdlePause(&resp, rec)
	return resp
}

// codeProjectStore returns the request's team-scoped project store (nil when
// the deployment has no team store).
func codeProjectStore(r *http.Request) store.CodeProjectStore {
	if codeProjectStoreOverride != nil {
		return codeProjectStoreOverride
	}
	if svc := store.FromRequest(r); svc != nil {
		return svc.CodeProjects
	}
	return nil
}

// codeProjectStoreOverride replaces the request store in handler tests.
var codeProjectStoreOverride store.CodeProjectStore

// codeBinding returns the project binding of a session, or nil.
func codeBinding(r *http.Request, sessionID string) *store.CodeSessionBinding {
	ps := codeProjectStore(r)
	if ps == nil {
		return nil
	}
	b, err := ps.GetBinding(r.Context(), sessionID)
	if err != nil {
		return nil
	}
	return b
}

// codeBoundProject returns the project a session is bound to, or nil.
func codeBoundProject(r *http.Request, sessionID string) *store.CodeProject {
	b := codeBinding(r, sessionID)
	if b == nil || b.ProjectID == "" {
		return nil
	}
	p, err := codeProjectStore(r).GetProject(r.Context(), b.ProjectID)
	if err != nil {
		return nil
	}
	return p
}

// errCodeEnvUnavailable means a project session's pinned environment can't
// be used; the session fails instead of booting a different template.
var errCodeEnvUnavailable = errors.New("environment version missing or not proven")

// codeEnvChain returns the proven layer chain a bound project session boots
// from, or nil for standalone/origin sessions. A project session whose pinned
// env version is missing, unproven or unreadable is an error: silently
// booting the team default would hand the user the wrong environment.
func codeEnvChain(r *http.Request, sessionID string) ([]string, error) {
	b := codeBinding(r, sessionID)
	if b == nil || b.EnvVersion <= 0 {
		return nil, nil
	}
	ps := codeProjectStore(r)
	if ps == nil {
		return nil, fmt.Errorf("project environment Env v%d is not available: %w", b.EnvVersion, errCodeEnvUnavailable)
	}
	env, err := ps.GetEnvVersion(r.Context(), b.ProjectID, b.EnvVersion)
	if err != nil || env == nil || env.Status != store.CodeEnvProven || len(env.LayerChain) == 0 {
		return nil, fmt.Errorf("project environment Env v%d is not available: %w", b.EnvVersion, errCodeEnvUnavailable)
	}
	return append([]string(nil), env.LayerChain...), nil
}

// codeProvisionContainer creates (or resumes) the session container and prepares the
// workspace. It reuses the pool client so the chat runtime shares it. The
// tenant scope is recorded first so the container row lands in the caller's
// team registry (platform/SQLite multi-user modes fail closed otherwise).
func codeProvisionContainer(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, id string) error {
	if tc := store.TenantContextFrom(r.Context()); tc != nil && (tc.OrgSlug != "" || tc.TeamSlug != "") {
		ctx = store.WithTeamSlug(store.WithOrgSlug(ctx, tc.OrgSlug), tc.TeamSlug)
	}
	ctx, err := codeSandboxSelection(ctx, r, id)
	if err != nil {
		return err
	}
	// Code Cloud sessions are durable: daemon shutdown must not destroy them.
	sandbox.RetainPoolSession(pool, id)
	// Project sessions use the project's memory/CPU sizing.
	project := codeBoundProject(r, id)
	if project != nil {
		sandbox.SetPoolSessionLimits(pool, id, codeProjectLimits(project, pool))
	}
	client := sandbox.GetPoolClientFromContext(ctx, pool, id)
	if client == nil {
		return fmt.Errorf("sandbox pool unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, codeProvisionTimeout)
	defer cancel()
	if err := sandbox.EnsureToolClientReady(ctx, client, id); err != nil {
		return err
	}
	// A resumed container may predate a sizing change: re-apply (idempotent).
	if project != nil {
		if _, err := codeApplyProjectLimits(ctx, pool, project, id); err != nil {
			slog.Warn("code apply project limits", "session", id, "error", err)
		}
	}
	ws := codeWorkspace(pool)
	res, err := pool.GetBackend().Exec(ctx, id, sandbox.ExecSpec{Command: []string{"sh", "-c", "mkdir -p " + shellQuote(ws+"/.astonish")}})
	if err != nil {
		return fmt.Errorf("prepare workspace: %w", err)
	}
	if res != nil && res.ExitCode != 0 {
		return fmt.Errorf("prepare workspace: %s", strings.TrimSpace(string(res.Stderr)))
	}
	// Service helper: lets the agent, Makefile targets and the Services tab
	// manage long-running processes.
	if err := codeEnsureServiceHelper(ctx, pool.GetBackend(), id); err != nil {
		slog.Warn("code service helper", "session", id, "error", err)
	}
	// Session data folder: regular storage outside the overlay root (accepts
	// .wh.* names, not saved into environments). Required where supported.
	if sd, ok := sandbox.SupportsSessionData(pool.GetBackend()); ok {
		if err := sd.PrepareSessionData(ctx, id); err != nil {
			return fmt.Errorf("prepare session data folder: %w", err)
		}
	}
	// Nested Docker: keep /var/lib/docker on its own volume, outside the
	// overlay. Idempotent; re-applied after container restarts.
	if nd, ok := sandbox.SupportsNestedDocker(pool.GetBackend()); ok {
		if err := nd.PrepareNestedDocker(ctx, id); err != nil {
			slog.Warn("code prepare nested docker", "session", id, "error", err)
		}
	}
	return nil
}

// codeProvision creates (or resumes) the container and delivers the
// project secrets: the synchronous path used by resume.
func codeProvision(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, id string) error {
	if err := codeProvisionContainer(ctx, r, pool, id); err != nil {
		return err
	}
	return codeProvisionSecrets(ctx, r, pool, codeBoundProject(r, id), id)
}

// codeProvisionSecrets pushes the project secrets (never passed as container
// env), re-pushed on every provision so changed values and resumed
// containers are current. No-op without a project.
func codeProvisionSecrets(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, project *store.CodeProject, id string) error {
	if project == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, codeShortStepTimeout)
	defer cancel()
	if err := codePushProjectSecrets(ctx, r, pool, project, id); err != nil {
		return fmt.Errorf("deliver project secrets: %w", err)
	}
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// codeSandboxSelection applies the same template / layer-chain / image
// selection Studio chat uses (team template, else the configured @base
// chain), so a cloud container has the full @base toolset (node, python,
// ripgrep, browser). Project sessions boot from their pinned, proven
// environment template chain instead.
func codeSandboxSelection(ctx context.Context, r *http.Request, sessionID string) (context.Context, error) {
	chain, err := codeEnvChain(r, sessionID)
	if err != nil {
		return ctx, err
	}
	if len(chain) > 0 {
		ctx = store.WithSandboxLayerChain(ctx, chain)
	} else if svc := store.FromRequest(r); svc != nil && svc.Settings != nil {
		if settings, err := svc.Settings.Get(r.Context()); err == nil && settings.TemplateName != "" {
			ctx = store.WithSandboxTemplate(ctx, settings.TemplateName)
			if chain := resolveTemplateLayerChain(r.Context(), settings.TemplateName); len(chain) > 0 {
				ctx = store.WithSandboxLayerChain(ctx, chain)
			}
			if img := resolveTemplateImage(r.Context(), settings.TemplateName); img != "" {
				ctx = store.WithSandboxImage(ctx, img)
			}
		}
	}
	if store.SandboxLayerChainFromContext(ctx) == nil {
		if chain := resolveBaseLayerChain(r.Context()); len(chain) > 0 {
			ctx = store.WithSandboxLayerChain(ctx, chain)
		}
	}
	if store.SandboxImageFromContext(ctx) == "" {
		if img := resolveBaseImage(r.Context()); img != "" {
			ctx = store.WithSandboxImage(ctx, img)
		}
	}
	return ctx, nil
}

// codeCreateChatSession creates the chat session backing a cloud session and
// sets its title. Shared by standalone and project session creation.
func codeCreateChatSession(r *http.Request, rawTitle string) (codeSessionMeta, error) {
	svc, titles := codeSessionServices(r)
	if svc == nil {
		return codeSessionMeta{}, errCodeSessionStore
	}
	userID := effectiveUserID(r)
	created, err := svc.Create(r.Context(), &session.CreateRequest{AppName: CodeCloudAppName, UserID: userID})
	if err != nil {
		return codeSessionMeta{}, fmt.Errorf("create session: %w", err)
	}
	id := created.Session.ID()
	title := strings.TrimSpace(rawTitle)
	if title == "" {
		title = codeDefaultTitle
	}
	if runes := []rune(title); len(runes) > 120 {
		title = string(runes[:120])
	}
	if titles != nil {
		if err := titles.SetSessionTitle(r.Context(), id, title); err != nil {
			slog.Warn("code session title", "session", id, "error", err)
		}
	}
	now := time.Now()
	return codeSessionMeta{ID: id, Title: title, UserID: userID, CreatedAt: now, UpdatedAt: now}, nil
}

var errCodeSessionStore = errors.New("session store unavailable")

// CodeSessionCreateHandler handles POST /api/code/sessions.
func CodeSessionCreateHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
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
	// Sticky start: the session keeps the default it was created with.
	snapshotSessionDefaultModel(r, meta.ID)
	codeStartSessionAsync(r, pool, meta.ID, codeStartupPlan{})
	respondJSON(w, http.StatusCreated, codeSessionView(r.Context(), r, pool, meta))
}

// CodeSessionListHandler handles GET /api/code/sessions.
func CodeSessionListHandler(w http.ResponseWriter, r *http.Request) {
	metas, err := listCodeSessionMetas(r)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	pool, _ := codeSandboxPool(r)
	sort.Slice(metas, func(i, j int) bool { return metas[i].UpdatedAt.After(metas[j].UpdatedAt) })
	out := make([]CodeSessionResponse, 0, len(metas))
	for _, m := range metas {
		out = append(out, codeSessionView(r.Context(), r, pool, m))
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeSessionGetHandler handles GET /api/code/sessions/{id}.
func CodeSessionGetHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	pool, _ := codeSandboxPool(r)
	respondJSON(w, http.StatusOK, codeSessionView(r.Context(), r, pool, *m))
}

// CodeSessionPauseHandler handles POST /api/code/sessions/{id}/pause.
func CodeSessionPauseHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	// A process run pauses with its session; its stage turn is stopped.
	if _, err := codePauseProcessRun(r, m.ID); err != nil {
		slog.Warn("code session pause: process run", "session", m.ID, "error", err)
	}
	if codeRunnerActive(m.ID) {
		respondError(w, http.StatusConflict, "the agent is working; stop it before pausing")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	container := codeContainerName(r, m.ID)
	ctx, cancel := context.WithTimeout(r.Context(), codeProvisionTimeout)
	defer cancel()
	var gens previewGenerationBumper
	if reg, err := sandboxSessionRegistryForRequest(r); err == nil && reg != nil {
		gens = reg
	}
	if err := codePauseSession(ctx, pool, gens, m.ID, container, codeSessionToken(r, m.ID)); err != nil {
		respondError(w, http.StatusInternalServerError, "pause: "+err.Error())
		return
	}
	codeClearIdlePause(r, m.ID)
	respondJSON(w, http.StatusOK, codeSessionView(r.Context(), r, pool, *m))
}

// CodeSessionResumeHandler handles POST /api/code/sessions/{id}/resume.
func CodeSessionResumeHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if p := codeBoundProject(r, m.ID); p != nil && !codeRequireProjectSecrets(w, r, p) {
		return
	}
	// Resuming is activity; the idle sweep skips the session meanwhile.
	codeResuming.Store(m.ID, true)
	defer codeResuming.Delete(m.ID)
	codeClearIdlePause(r, m.ID)
	codeActivity.Delete(m.ID)
	codeTouchActivity(r, m.ID)
	if err := codeProvision(r.Context(), r, pool, m.ID); err != nil {
		resp := codeSessionView(r.Context(), r, pool, *m)
		resp.Status, resp.Error = CodeSessionError, err.Error()
		respondJSON(w, http.StatusOK, map[string]any{"session": resp, "status": resp.Status, "bootstrap": "failed"})
		return
	}
	codeStartup.forget(m.ID)
	// Clear again: an idle sweep that paused the session just before this
	// resume may have recorded its pause after the first clear.
	codeClearIdlePause(r, m.ID)
	codeActivity.Delete(m.ID)
	codeTouchActivity(r, m.ID)
	bootstrap := "none"
	if codeDockerUp(r.Context(), pool, m.ID) {
		bootstrap = "docker"
	}
	token := codeSessionToken(r, m.ID)
	if err := codeResumeTargets(r.Context(), pool.GetBackend(), m.ID, token); err != nil {
		slog.Info("code session resume targets", "session", m.ID, "error", err)
	}
	// A paused or interrupted process run continues with this request.
	if _, err := codeResumeProcessRun(r, m.ID); err != nil {
		slog.Warn("code session resume: process run", "session", m.ID, "error", err)
	}
	resp := codeSessionView(r.Context(), r, pool, *m)
	respondJSON(w, http.StatusOK, map[string]any{"session": resp, "status": resp.Status, "bootstrap": bootstrap})
}

// CodeSessionDeleteHandler handles DELETE /api/code/sessions/{id}.
func CodeSessionDeleteHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	if runner := getChatRunnerRegistry().Get(m.ID); runner != nil && !runner.IsDone() {
		runner.Stop()
	}
	// The process run stops and role sessions go first; they only ever hold
	// pool aliases. A failure keeps everything so the delete can be retried.
	if err := codeDeleteRoleSessions(r, m.ID); err != nil {
		slog.Warn("code session delete: agent sessions", "session", m.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "Could not delete the session's agent sessions; try again")
		return
	}
	releaseCodePreviews(m.ID, codeContainerName(r, m.ID), true)
	if pool, err := codeSandboxPool(r); err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), codeProvisionTimeout)
		if err := pool.GetBackend().DestroySession(ctx, m.ID); err != nil {
			slog.Warn("code session destroy", "session", m.ID, "error", err)
		}
		cancel()
		pool.Remove(m.ID)
	}
	if ps := codeProjectStore(r); ps != nil {
		// The main binding and its agent bindings go together.
		if err := ps.UnbindSessionTree(r.Context(), m.ID); err != nil && !errors.Is(err, store.ErrCodeProjectNotFound) {
			slog.Warn("code session unbind", "session", m.ID, "error", err)
		}
	}
	codeSessionSecrets.Delete(m.ID)
	codeStartup.forget(m.ID)
	codeForgetActivity(m.ID)
	deleteStudioSession(w, r, m.ID, CodeCloudAppName)
}

// CodeSessionTerminalHandler handles GET /api/code/sessions/{id}/terminal
// (WebSocket). It opens a login shell in the session workspace.
func CodeSessionTerminalHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	backend := pool.GetBackend()
	if state, _ := backend.SessionState(r.Context(), m.ID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "session container is not running")
		return
	}
	ws := codeWorkspace(pool)
	shell := []string{"/bin/bash", "-lc", "mkdir -p " + shellQuote(ws) + "; cd " + shellQuote(ws) + "; exec /bin/bash -l"}
	if backend.Kind() == sandbox.BackendKindK8s {
		shell = []string{"/usr/local/bin/astonish-shell", "/bin/bash", "-lc", "cd " + shellQuote(ws) + " 2>/dev/null; exec /bin/bash -l"}
	}
	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		slog.Error("code terminal upgrade failed", "error", err)
		return
	}
	defer conn.Close()
	stream, err := backend.ExecInteractive(context.WithoutCancel(r.Context()), m.ID, sandbox.PTYSpec{Command: shell, Rows: 24, Cols: 80})
	if err != nil {
		slog.Error("code terminal exec failed", "session", m.ID, "error", err)
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "Failed to start shell"))
		return
	}
	defer stream.Close()
	codeTouchActivity(r, m.ID)
	bridgeTerminalActivity(conn, stream, func() { codeTouchActivity(r, m.ID) })
}

// CodeSessionPortsHandler handles GET /api/code/sessions/{id}/ports. It
// scans the container's listening sockets and registers each user port as a
// token-gated preview host.
func CodeSessionPortsHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	backend := pool.GetBackend()
	empty := []CodePreviewPort{}
	if state, _ := backend.SessionState(r.Context(), m.ID); state != sandbox.SessionStateRunning {
		respondJSON(w, http.StatusOK, map[string]any{"status": CodeSessionPaused, "ports": empty})
		return
	}
	container := codeContainerName(r, m.ID)
	if container == "" {
		respondJSON(w, http.StatusOK, map[string]any{"status": CodeSessionStarting, "ports": empty})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeExecTimeout)
	defer cancel()
	listening, err := codeScanPorts(ctx, backend, m.ID)
	if err != nil {
		respondError(w, http.StatusBadGateway, fmt.Sprintf("scan ports: %v", err))
		return
	}
	pruneCodePreviews(r, container, m.ID, listening)
	ports := make([]CodePreviewPort, 0, len(listening))
	for _, p := range listening {
		ports = append(ports, registerCodePreview(r, container, m.ID, p))
	}
	respondJSON(w, http.StatusOK, map[string]any{"status": CodeSessionRunning, "ports": ports})
}

// registerCodeRoutes wires /api/code/* onto the API router.
func registerCodeRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/sessions", CodeSessionListHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions", CodeSessionCreateHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}", CodeSessionGetHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}", CodeSessionDeleteHandler).Methods("DELETE")
	router.HandleFunc("/api/code/sessions/{id}/pause", CodeSessionPauseHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/resume", CodeSessionResumeHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/startup/retry", CodeSessionStartupRetryHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/terminal", CodeSessionTerminalHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/ports", CodeSessionPortsHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/browser", CodeSessionBrowserStartHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/browser", CodeSessionBrowserStatusHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/files", CodeSessionFilesHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/files/{action:content|download}", CodeSessionFilesHandler).Methods("GET")
	if codeTestRoutesEnabled() {
		router.HandleFunc("/api/code/sessions/{id}/_tool", CodeSessionTestToolHandler).Methods("POST")
		router.HandleFunc("/api/code/sessions/{id}/_checklist", CodeSessionTestChecklistHandler).Methods("POST")
	}
	registerCodeProjectRoutes(router)
	registerCodeProcessRoutes(router)
}

// codeTestRoutesEnabled gates test-only routes (smoke harness). They are
// never registered unless ASTONISH_CODE_TEST_ROUTES=1.
func codeTestRoutesEnabled() bool { return os.Getenv("ASTONISH_CODE_TEST_ROUTES") == "1" }

// CodeSessionTestToolHandler handles POST /api/code/sessions/{id}/_tool
// (test-only): it runs one sandbox node tool call for the session owner, so
// the smoke harness can exercise node tools across separate calls.
func CodeSessionTestToolHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	var body struct {
		Tool string         `json:"tool"`
		Args map[string]any `json:"args"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Tool == "" {
		respondError(w, http.StatusBadRequest, "tool is required")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	ctx, err := codeSandboxSelection(r.Context(), r, m.ID)
	if err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	client := sandbox.GetPoolClientFromContext(ctx, pool, m.ID)
	if client == nil {
		respondError(w, http.StatusServiceUnavailable, "sandbox pool unavailable")
		return
	}
	raw, err := client.Call(m.ID, body.Tool, body.Args)
	if err != nil {
		respondJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"result":`))
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte(`}`))
}

// CodeFileEntry is one workspace entry returned by the files endpoint.
type CodeFileEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

const codeFilePreviewMax = 256 << 10

// codeFileTruncatedHeader marks a file preview cut at codeFilePreviewMax.
const codeFileTruncatedHeader = "X-Astonish-Truncated"

// codeWorkspacePath validates a workspace-relative path. It rejects absolute
// paths and any traversal outside the workspace.
func codeWorkspacePath(raw string) (string, bool) {
	p := strings.Trim(strings.TrimSpace(raw), "/")
	if p == "" || p == "." {
		return "", true
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return p, true
}

// parseCodeFileListing parses `find -printf '%y\t%s\t%P\n'` output.
func parseCodeFileListing(raw, base string) []CodeFileEntry {
	entries := []CodeFileEntry{}
	for _, line := range strings.Split(raw, "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 || parts[2] == "" {
			continue
		}
		var size int64
		_, _ = fmt.Sscan(parts[1], &size)
		rel := parts[2]
		if base != "" {
			rel = base + "/" + rel
		}
		entries = append(entries, CodeFileEntry{Name: parts[2], Path: rel, Dir: parts[0] == "d", Size: size})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Dir != entries[j].Dir {
			return entries[i].Dir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries
}

// CodeSessionFilesHandler handles GET /api/code/sessions/{id}/files?path=
// (directory listing), GET .../files/content?path= (read-only text preview,
// capped; 415 for binary files) and GET .../files/download?path= (the file
// as an attachment). All read the live container workspace.
func CodeSessionFilesHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	serveSessionWorkspaceFiles(w, r, m.ID, mux.Vars(r)["action"])
}

// Workspace file actions of serveSessionWorkspaceFiles.
const (
	codeFilesList     = ""
	codeFilesContent  = "content"
	codeFilesDownload = "download"
)

// codeFileDownloadTimeout bounds reading one download from the container.
var codeFileDownloadTimeout = 3 * time.Minute

// codeTextPreview reports whether a capped preview is text: valid UTF-8 (a
// rune cut by the cap at the end is allowed) without NUL bytes.
func codeTextPreview(b []byte) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return false
	}
	for i := 0; i < utf8.UTFMax && len(b) > 0; i++ {
		if utf8.Valid(b) {
			return true
		}
		if len(b) < codeFilePreviewMax {
			return false // not cut by the cap: invalid for real
		}
		b = b[:len(b)-1]
	}
	return utf8.Valid(b)
}

// serveSessionWorkspaceFiles lists a directory of, previews a text file in
// (415 for binary files) or downloads a file from the workspace of an
// already authorized session's container.
func serveSessionWorkspaceFiles(w http.ResponseWriter, r *http.Request, sessionID, action string) {
	m := &codeSessionMeta{ID: sessionID}
	rel, valid := codeWorkspacePath(r.URL.Query().Get("path"))
	if !valid {
		respondError(w, http.StatusBadRequest, "invalid path")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	backend := pool.GetBackend()
	if state, _ := backend.SessionState(r.Context(), m.ID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "session container is not running")
		return
	}
	target := codeWorkspace(pool)
	if rel != "" {
		target += "/" + rel
	}
	timeout := codeExecTimeout
	if action == codeFilesDownload {
		timeout = codeFileDownloadTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	switch action {
	case codeFilesContent:
		res, err := backend.Exec(ctx, m.ID, sandbox.ExecSpec{Command: []string{"sh", "-c", codeConfinedPathScript(codeWorkspace(pool), target, fmt.Sprintf(`test -f "$P" && head -c %d "$P"`, codeFilePreviewMax+1))}})
		if err != nil || res == nil || res.ExitCode != 0 {
			respondError(w, http.StatusNotFound, "file not found")
			return
		}
		body := res.Stdout
		truncated := len(body) > codeFilePreviewMax
		if truncated {
			// The viewer says it shows only the start of the file.
			body = body[:codeFilePreviewMax]
		}
		if !codeTextPreview(body) {
			respondError(w, http.StatusUnsupportedMediaType, "This file cannot be shown here; download it instead")
			return
		}
		if truncated {
			w.Header().Set(codeFileTruncatedHeader, "1")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(body)
		return
	case codeFilesDownload:
		if rel == "" {
			respondError(w, http.StatusBadRequest, "invalid path")
			return
		}
		codeStreamWorkspaceFile(ctx, w, backend, m.ID, codeWorkspace(pool), rel)
		return
	case codeFilesList:
	default:
		respondError(w, http.StatusNotFound, "unknown files action")
		return
	}
	cmd := codeConfinedPathScript(codeWorkspace(pool), target, `cd "$P" 2>/dev/null && find . -mindepth 1 -maxdepth 1 -not -name .codegraph -printf '%y\t%s\t%P\n' 2>/dev/null | head -n 500`)
	res, err := backend.Exec(ctx, m.ID, sandbox.ExecSpec{Command: []string{"sh", "-c", cmd}})
	if err != nil || res == nil {
		respondError(w, http.StatusBadGateway, fmt.Sprintf("list files: %v", err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"path": rel, "entries": parseCodeFileListing(string(res.Stdout), rel)})
}

// codeDownloadPy opens a workspace file with confinement enforced by the
// kernel during resolution: openat2(2) relative to the workspace directory
// with RESOLVE_BENEATH (no step may leave it, also when a directory on the
// path is moved meanwhile), RESOLVE_NO_SYMLINKS and RESOLVE_NO_MAGICLINKS,
// and O_NONBLOCK so a FIFO or device never blocks the open. There is no
// weaker fallback: where openat2 is unavailable (kernel before 5.6, or a
// policy that rejects it) the download is refused (exit 7) rather than
// resolved by a walk that a concurrent move could escape. fstat on the
// opened descriptor then requires a regular file. It prints the size on the
// first line and sends exactly that many bytes from that descriptor (a file
// that grows is cut at the size; one replaced after the open is not mixed
// in). Exit 3 = outside the workspace or a symlink in the way, 4 = missing
// or not a regular file, 7 = no kernel-confined open.
const codeDownloadPy = `import ctypes, errno, os, stat, sys
ws, rel = sys.argv[1], sys.argv[2]
parts = [p for p in rel.split("/") if p not in ("", ".")]
if not parts or ".." in parts:
    sys.exit(3)
if not sys.platform.startswith("linux"):
    sys.exit(7)
CLO = getattr(os, "O_CLOEXEC", 0)
try:
    # The workspace root is server configuration (it may itself be a
    # symlink); everything below it is resolved by the kernel, beneath it.
    d = os.open(ws, os.O_RDONLY | os.O_DIRECTORY | CLO)
except OSError:
    sys.exit(3)
class OpenHow(ctypes.Structure):
    _fields_ = [("flags", ctypes.c_uint64), ("mode", ctypes.c_uint64), ("resolve", ctypes.c_uint64)]
RESOLVE = 0x08 | 0x04 | 0x02  # BENEATH | NO_SYMLINKS | NO_MAGICLINKS
try:
    libc = ctypes.CDLL(None, use_errno=True)
    libc.syscall.restype = ctypes.c_long
    how = OpenHow(os.O_RDONLY | os.O_NONBLOCK | CLO, 0, RESOLVE)
    # openat2 is syscall 437 on every Linux architecture.
    fd = libc.syscall(ctypes.c_long(437), d, "/".join(parts).encode(), ctypes.byref(how), ctypes.c_size_t(ctypes.sizeof(how)))
    err = ctypes.get_errno() if fd < 0 else 0
except OSError:
    fd, err = -1, errno.ENOSYS
if fd < 0:
    if err in (errno.ENOSYS, errno.EPERM, errno.E2BIG, errno.EINVAL):
        sys.stderr.write("astonish-download: openat2 unavailable (errno %d); refusing an unconfined open\n" % err)
        sys.exit(7)
    if err == errno.ENOENT:
        sys.exit(4)
    sys.exit(3)  # EXDEV (escape), ELOOP (symlink), ENOTDIR, EACCES...
st = os.fstat(fd)
if not stat.S_ISREG(st.st_mode):
    sys.exit(4)
os.set_blocking(fd, True)
out = sys.stdout.buffer
out.write(b"%d\n" % st.st_size)
left = st.st_size
while left > 0:
    b = os.read(fd, min(left, 1 << 16))
    if not b:
        break
    out.write(b)
    left -= len(b)
out.flush()
`

// codeDownloadCommand is the exec command of a workspace download. argv[0]
// is absolute (/bin/sh): managed Docker/Kubernetes exec hands the command to
// the run supervisor, which only launches an absolute executable. The shell
// finds python3 on PATH (every Astonish sandbox image has it) and runs the
// confined opener; the program and the path are positional arguments, never
// interpolated. An image without python3 exits 6 (a 502 with a clear log).
func codeDownloadCommand(workspace, rel string) []string {
	return []string{"/bin/sh", "-c", codeDownloadShim, "astonish-download", codeDownloadPy, workspace, rel}
}

// codeDownloadShim runs the opener with python3 from PATH ($1 program,
// $2 workspace, $3 relative path).
const codeDownloadShim = `command -v python3 >/dev/null 2>&1 || { echo "python3 is required to download workspace files" >&2; exit 6; }; exec python3 -c "$1" "$2" "$3"`

// codeDownloadHeaderMax bounds the size line read before the body.
const codeDownloadHeaderMax = 32

// codeStreamWorkspaceFile sends a workspace file as an attachment without
// holding it in memory, in one confined exec (codeDownloadPy): the
// size line sets Content-Length, then the body is copied from the
// container to the response with the exec's own backpressure. A missing
// file or a path outside the workspace is a 404. When the copy fails (the
// client went away, or the read ended short) the exec is closed at once so
// the producer is never left blocked, and the connection is aborted so a
// client never keeps a truncated file as complete.
func codeStreamWorkspaceFile(ctx context.Context, w http.ResponseWriter, backend sandbox.Backend, sessionID, workspace, rel string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stderr bytes.Buffer
	stream, err := backend.ExecStreaming(ctx, sessionID, sandbox.ExecStreamSpec{
		Command:        codeDownloadCommand(workspace, rel),
		SeparateStderr: &limitedWriter{w: &stderr, n: 4 << 10},
	})
	if err != nil {
		slog.Warn("workspace file download", "session", sessionID, "error", err)
		respondError(w, http.StatusBadGateway, "Could not read the file; try again")
		return
	}
	defer codeCloseWithin(stream, codeDownloadExitWait)
	br := bufio.NewReaderSize(io.LimitReader(stream, 1<<40), 64<<10)
	size, framing := codeReadDownloadSize(br)
	switch framing {
	case codeDownloadEmpty:
		// The command wrote nothing and ended: a missing or refused file
		// (exit 3/4). Its status may still be in flight (OpenShell), so it
		// is collected before anything is cancelled, bounded by a deadline.
		code, waitErr := codeWaitWithin(stream, codeDownloadExitWait)
		cancelAndClose(cancel, stream)
		if waitErr == nil && (code == 3 || code == 4) {
			respondError(w, http.StatusNotFound, "file not found")
			return
		}
		slog.Warn("workspace file download", "session", sessionID, "exit", code, "error", waitErr, "stderr", strings.TrimSpace(stderr.String()))
		respondError(w, http.StatusBadGateway, "Could not read the file; try again")
		return
	case codeDownloadMalformed:
		cancelAndClose(cancel, stream)
		slog.Warn("workspace file download: malformed size line", "session", sessionID, "stderr", strings.TrimSpace(stderr.String()))
		respondError(w, http.StatusBadGateway, "Could not read the file; try again")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	n, copyErr := io.Copy(w, io.LimitReader(br, size))
	if copyErr != nil || n != size {
		// Stop the producer before anything waits on it.
		cancelAndClose(cancel, stream)
		slog.Warn("workspace file download interrupted", "session", sessionID, "sent", n, "size", size, "error", copyErr, "stderr", strings.TrimSpace(stderr.String()))
		panic(http.ErrAbortHandler)
	}
	if code, waitErr := codeWaitWithin(stream, codeDownloadExitWait); waitErr != nil || code != 0 {
		// Every byte was sent; the exit is only logged.
		slog.Warn("workspace file download exit", "session", sessionID, "exit", code, "error", waitErr)
	}
}

// codeDownloadFraming is how the size line of a download ended.
type codeDownloadFraming int

const (
	codeDownloadOK        codeDownloadFraming = iota
	codeDownloadEmpty                         // clean EOF before any byte
	codeDownloadMalformed                     // bytes that are not a size line
)

// codeDownloadExitWait bounds collecting the exit status of a download
// that wrote nothing.
var codeDownloadExitWait = 10 * time.Second

// codeReadDownloadSize reads the size line written by codeDownloadScript.
func codeReadDownloadSize(br *bufio.Reader) (int64, codeDownloadFraming) {
	var line []byte
	for len(line) <= codeDownloadHeaderMax {
		c, err := br.ReadByte()
		if err != nil {
			if len(line) == 0 && errors.Is(err, io.EOF) {
				return 0, codeDownloadEmpty
			}
			return 0, codeDownloadMalformed
		}
		if c == '\n' {
			size, err := strconv.ParseInt(strings.TrimSpace(string(line)), 10, 64)
			if err != nil || size < 0 {
				return 0, codeDownloadMalformed
			}
			return size, codeDownloadOK
		}
		line = append(line, c)
	}
	return 0, codeDownloadMalformed
}

// codeWaitWithin waits for the stream's exit status for at most d.
func codeWaitWithin(stream sandbox.ExecStream, d time.Duration) (int, error) {
	type res struct {
		code int
		err  error
	}
	ch := make(chan res, 1)
	go func() { c, err := stream.Wait(); ch <- res{c, err} }()
	select {
	case r := <-ch:
		return r.code, r.err
	case <-time.After(d):
		return -1, fmt.Errorf("exit status not received within %s", d)
	}
}

// cancelAndClose ends an exec stream now: the context first (unblocks a
// backend waiting on the request), then the stream itself, bounded so a
// backend whose Close blocks on cleanup cannot hold the handler.
func cancelAndClose(cancel context.CancelFunc, stream sandbox.ExecStream) {
	cancel()
	codeCloseWithin(stream, codeDownloadExitWait)
}

// codeCloseWithin closes stream, waiting at most d for the backend's
// cleanup (Close is idempotent; a slow one finishes in the background).
func codeCloseWithin(stream sandbox.ExecStream, d time.Duration) {
	done := make(chan struct{})
	go func() { _ = stream.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		slog.Warn("workspace file download: exec close still running", "after", d)
	}
}

// limitedWriter keeps at most n bytes and discards the rest.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// codeConfinedPathScript resolves target with symlinks (realpath) and runs
// body with $P set to the resolved path only when it stays inside the
// workspace; otherwise it exits 3 without touching the path.
func codeConfinedPathScript(workspace, target, body string) string {
	return fmt.Sprintf(`W=$(realpath -e %s 2>/dev/null) || exit 3; P=$(realpath -e %s 2>/dev/null) || exit 3; case "$P" in "$W"|"$W"/*) ;; *) exit 3;; esac; %s`,
		shellQuote(workspace), shellQuote(target), body)
}

// CodeSessionBrowserStartHandler handles POST /api/code/sessions/{id}/browser:
// start (or reuse) the session's container browser so the user can open the
// Browser tab without a tool call. The agent's browser tools attach to the
// same browser (CDP), so either side sees what the other does.
func CodeSessionBrowserStartHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	startSessionComputeBrowser(w, r, m.ID)
}

// CodeSessionBrowserStatusHandler handles GET /api/code/sessions/{id}/browser:
// the Computer pane's browser status for the caller's own Code Cloud
// session. It answers what GET /api/sessions/{id}/browser answers, behind
// the Code Cloud owner check, so Code clients (the web and the desktop app)
// stay on /api/code.
func CodeSessionBrowserStatusHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	resp, status, err := sessionBrowserStatus(r, m.ID)
	if err != nil {
		respondError(w, status, err.Error())
		return
	}
	respondJSON(w, status, resp)
}

// startSessionComputeBrowser starts (or reuses) the container browser of an
// already authorized agent-workspace session (Code Cloud or Bot) and writes
// its status: the one implementation behind both products' Computer view.
func startSessionComputeBrowser(w http.ResponseWriter, r *http.Request, sessionID string) {
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	backend := pool.GetBackend()
	if state, _ := backend.SessionState(r.Context(), sessionID); state != sandbox.SessionStateRunning {
		respondError(w, http.StatusConflict, "Resume the session to use its browser")
		return
	}
	// Share the controller with the agent's browser tools and the VNC proxy:
	// they key it by the process's runtime backend.
	if shared := sandbox.SessionDialBackend(backend.Kind()); shared != nil {
		backend = shared
	} else {
		sandbox.SetSessionDialBackend(backend)
	}
	sb := sandbox.GetSessionBrowser(backend, sessionID, sandbox.Viewport{W: 1920, H: 1080}, 0)
	if sb == nil {
		respondError(w, http.StatusNotImplemented, "this sandbox backend has no container browser")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if _, err := sb.Ensure(ctx); err != nil {
		respondError(w, http.StatusBadGateway, "start browser: "+err.Error())
		return
	}
	st := sb.Status()
	respondJSON(w, http.StatusOK, SessionBrowserStatusResponse{
		State: string(st.State), ViewAvailable: st.ViewAvailable,
		IdleTimeoutSeconds: int(st.IdleTimeout / time.Second),
		ProxyURL:           "/api/browser/vnc/" + sessionID + "/",
	})
}
