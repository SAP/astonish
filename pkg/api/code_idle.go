package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud idle pause.
//
// The sandbox container is discardable; the data is not. A session nobody
// uses gives its compute back: the daemon's idle sweep (CodeCloudIdleSweep,
// driven by pkg/daemon) pauses sessions whose sandbox record has not seen
// activity for the configured limit, through the same path as the Pause
// button (codePauseSession). Activity is real use only — agent turns,
// terminal traffic, preview traffic, git and explicit target/service
// actions — recorded durably in the sandbox session's LastActiveAt
// (throttled). Studio's background polling never counts.

// codeActivityWriteMax caps how often activity is written durably.
const codeActivityWriteMax = 30 * time.Second

// codeActivityWriteEvery is the write throttle: codeActivityWriteMax, or a
// sixth of a shorter idle limit (SetCodeCloudIdleLimit) so a session in use
// is always touched well within the limit.
var codeActivityWriteEvery = codeActivityWriteMax

// codeIdleLimit is the daemon's idle limit (0 when idle pause is off).
var codeIdleLimit time.Duration

// SetCodeCloudIdleLimit tells the activity tracker the daemon's idle limit.
func SetCodeCloudIdleLimit(limit time.Duration) {
	codeIdleLimit = max(limit, 0)
	if limit > 0 && limit/6 < codeActivityWriteMax {
		codeActivityWriteEvery = max(limit/6, time.Second)
		return
	}
	codeActivityWriteEvery = codeActivityWriteMax
}

var (
	codeActivity    sync.Map // sessionID -> time.Time of the last durable write
	codeActivityNow = time.Now
	// codeIdlePaused records sessions the sweep paused (process-local).
	codeIdlePaused sync.Map // sessionID -> codeIdlePause
	// codeResuming marks sessions with a resume in progress.
	codeResuming sync.Map // sessionID -> bool
)

type codeIdlePause struct {
	At    time.Time
	Limit time.Duration
}

func codeActivityDue(id string, force bool) bool {
	if id == "" {
		return false
	}
	now := codeActivityNow()
	if !force {
		if v, ok := codeActivity.Load(id); ok && now.Sub(v.(time.Time)) < codeActivityWriteEvery {
			return false
		}
	}
	codeActivity.Store(id, now)
	return true
}

// codeTouchActivityFn records activity in a registry (replaced in tests).
var codeTouchActivityFn = func(reg *sandbox.SessionRegistry, id string) {
	if reg != nil {
		reg.TouchActivity(id)
	}
}

// codeTouchActivity records real use of a session (at most one durable
// write per codeActivityWriteEvery).
func codeTouchActivity(r *http.Request, id string) {
	if !codeActivityDue(id, false) {
		return
	}
	reg, err := sandboxSessionRegistryForRequest(r)
	if err != nil {
		slog.Debug("code activity: registry", "session", id, "error", err)
		return
	}
	codeTouchActivityFn(reg, id)
}

// codeTouchActivityReg is codeTouchActivity for a captured registry; force
// bypasses the throttle.
func codeTouchActivityReg(reg *sandbox.SessionRegistry, id string, force bool) {
	if !codeActivityDue(id, force) {
		return
	}
	codeTouchActivityFn(reg, id)
}

func codeForgetActivity(id string) {
	codeActivity.Delete(id)
	codeIdlePaused.Delete(id)
}

// codeTurnActivity keeps a running agent turn's session active: a touch
// at start, every minute while the runner works, and at the end.
func codeTurnActivity(r *http.Request, id string, done func() bool) {
	reg, err := sandboxSessionRegistryForRequest(r)
	if err != nil || reg == nil {
		return
	}
	codeTouchActivityReg(reg, id, true)
	go func() {
		t := time.NewTicker(codeTurnHeartbeat)
		defer t.Stop()
		for range t.C {
			if done() {
				codeTouchActivityReg(reg, id, true)
				return
			}
			codeTouchActivityReg(reg, id, true)
		}
	}()
}

var codeTurnHeartbeat = time.Minute

// codePauseSession stops a session's container and keeps its data: the
// running Makefile targets are marked (resume restarts them), previews are
// released and the session browser is reset. Used by the Pause button and
// the idle sweep.
func codePauseSession(ctx context.Context, pool sandbox.ToolNodePool, gens previewGenerationBumper, id, container, token string) error {
	backend := pool.GetBackend()
	if st, err := backend.SessionState(ctx, id); err == nil && st == sandbox.SessionStateRunning {
		codeMarkResumeTargets(ctx, backend, id, token)
	}
	if err := backend.StopSession(ctx, id); err != nil {
		return err
	}
	releaseCodePreviewsDurable(ctx, gens, id, container, false)
	if shared := sandbox.SessionDialBackend(backend.Kind()); shared != nil {
		sandbox.ResetSessionBrowser(shared, id)
	}
	sandbox.ResetSessionBrowser(backend, id)
	return nil
}

// codeApplyIdlePause adds the idle-pause reason to a paused session view.
// The sweep may run in another replica (Kubernetes: the worker), so the
// sandbox session row's IdlePausedAt is the durable source; the in-memory
// record covers stores without it.
func codeApplyIdlePause(resp *CodeSessionResponse, rec *store.SandboxSession) {
	if resp.Status != CodeSessionPaused {
		return
	}
	var p codeIdlePause
	switch v, ok := codeIdlePaused.Load(resp.ID); {
	case rec != nil && rec.IdlePausedAt != nil:
		p = codeIdlePause{At: *rec.IdlePausedAt, Limit: codeIdleLimit}
		if ok && v.(codeIdlePause).Limit > 0 {
			p.Limit = v.(codeIdlePause).Limit
		}
	case ok && rec == nil:
		// Stores without the column (no row given): the in-memory record.
		p = v.(codeIdlePause)
	default:
		return
	}
	resp.PausedReason = "idle"
	resp.PausedAt = p.At.UTC().Format(time.RFC3339)
	resp.IdleLimitMinutes = int((p.Limit + time.Minute - 1) / time.Minute)
}

// CodeCloudIdleTarget is one team the idle sweep checks. The context passed
// with it must carry the team's Services and TenantContext.
type CodeCloudIdleTarget struct {
	OrgSlug, TeamSlug string
	// Sandbox is the team's sandbox session store.
	Sandbox  store.SandboxSessionStore
	Projects store.CodeProjectStore
	// CodeSessionIDs returns the team's Code Cloud chat sessions (id -> owner).
	CodeSessionIDs func(context.Context) (map[string]string, error)
	Limit          time.Duration
}

// CodeCloudIdleSweep pauses the team's Code Cloud sessions that have been
// idle longer than the limit. Sessions with a running agent turn, a
// startup in progress or a running project job are never paused.
func CodeCloudIdleSweep(ctx context.Context, t CodeCloudIdleTarget) (int, error) {
	if t.Sandbox == nil || t.CodeSessionIDs == nil || t.Limit <= 0 {
		return 0, nil
	}
	ids, err := t.CodeSessionIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list code sessions: %w", err)
	}
	now := codeActivityNow()
	var (
		pool   sandbox.ToolNodePool
		paused int
		errs   error
	)
	for id := range ids {
		if ctx.Err() != nil {
			break
		}
		rec, err := t.Sandbox.Get(ctx, id)
		if err != nil || rec == nil || rec.State != store.SandboxSessionStateRunning {
			continue
		}
		last := rec.LastActiveAt
		if last.IsZero() {
			last = rec.UpdatedAt
		}
		if last.IsZero() {
			last = rec.CreatedAt
		}
		if now.Sub(last) < t.Limit {
			continue
		}
		if codeRunnerActive(id) || codeDriverActive(id) {
			continue
		}
		if _, ok := codeResuming.Load(id); ok {
			continue
		}
		if _, running, ok := codeStartup.get(id); ok && running {
			continue
		}
		if t.Projects != nil {
			if b, _ := t.Projects.GetBinding(ctx, id); b != nil && b.ProjectID != "" && codeJobRunning(b.ProjectID) {
				continue
			}
			if codeProcessBlocksIdle(ctx, t.Projects, id) {
				continue
			}
		}
		if pool == nil {
			if pool, err = codeRefreshPoolFn(ctx); err != nil {
				return paused, errors.Join(errs, err)
			}
		}
		if t.OrgSlug != "" || t.TeamSlug != "" {
			pool.SetSessionScope(id, t.OrgSlug, t.TeamSlug)
		}
		pctx, cancel := context.WithTimeout(ctx, codeProvisionTimeout)
		var gens previewGenerationBumper
		if g, ok := t.Sandbox.(previewGenerationBumper); ok {
			gens = g
		}
		err = codePauseSession(pctx, pool, gens, id, rec.ContainerName, "")
		cancel()
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("pause %s: %w", id, err))
			continue
		}
		codeIdlePaused.Store(id, codeIdlePause{At: now, Limit: t.Limit})
		codeSetIdlePausedAt(ctx, t.Sandbox, id, &now)
		codeActivity.Delete(id)
		paused++
		slog.Info("code idle: paused session", "session", id, "idle_for", now.Sub(last).Round(time.Second).String(), "limit", t.Limit.String())
	}
	return paused, errs
}

// codeSetIdlePausedAt records (at != nil) or clears the idle-pause time on
// the session's sandbox row. Best effort.
// It writes only that column (store.SandboxIdlePauseStore): a whole-row Put
// here could overwrite a resume that another replica committed meanwhile.
func codeSetIdlePausedAt(ctx context.Context, st store.SandboxSessionStore, id string, at *time.Time) {
	idle, ok := st.(store.SandboxIdlePauseStore)
	if !ok {
		return
	}
	if err := idle.SetIdlePausedAt(ctx, id, at); err != nil {
		slog.Debug("code idle: record pause", "session", id, "error", err)
	}
}

// codeClearIdlePause forgets an idle pause (manual pause or resume).
func codeClearIdlePause(r *http.Request, id string) {
	codeIdlePaused.Delete(id)
	if reg, err := sandboxSessionRegistryForRequest(r); err == nil && reg != nil {
		if err := reg.SetIdlePausedAt(r.Context(), id, nil); err != nil {
			slog.Debug("code idle: clear pause", "session", id, "error", err)
		}
	}
}
