package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud adapter of the agent-team engine (pkg/agentteam).
//
// The engine drives a run; this file supplies what is Code-specific: the run
// lives on the session binding (code_session_bindings.process), role turns
// are server-started chat turns in hidden role sessions aliased to the main
// session's container, progress is sampled with git status, and delivery
// opens a pull request (or finishes in the sandbox for standalone sessions).

// codeRunStore is the RunStore over a session binding's process record.
type codeRunStore struct{ ps store.CodeProjectStore }

var _ agentteam.RunStore = codeRunStore{}

func (s codeRunStore) Load(ctx context.Context, mainID string) (*process.Run, int64, error) {
	run, rec, err := codeLoadRun(ctx, s.ps, mainID)
	if err != nil || rec == nil {
		return nil, 0, err
	}
	return run, rec.Rev, nil
}

func (s codeRunStore) CAS(ctx context.Context, mainID string, rev int64, run *process.Run) (int64, error) {
	rec, err := s.ps.GetProcess(ctx, mainID)
	if err != nil {
		return 0, err
	}
	if rec == nil {
		return 0, errors.New("the session has no process record")
	}
	if rec.Rev != rev {
		return 0, fmt.Errorf("%w: %w", agentteam.ErrConflict, store.ErrCodeProcessConflict)
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return 0, err
	}
	next := *rec
	next.Run = raw
	nrev, err := s.ps.CASProcess(ctx, mainID, rev, next)
	if errors.Is(err, store.ErrCodeProcessConflict) {
		return 0, fmt.Errorf("%w: %w", agentteam.ErrConflict, err)
	}
	return nrev, err
}

func (s codeRunStore) AcquireLease(ctx context.Context, mainID, owner string, until time.Time) error {
	err := s.ps.AcquireProcessLease(ctx, mainID, owner, until)
	if errors.Is(err, store.ErrCodeProcessLeased) {
		return fmt.Errorf("%w: %w", agentteam.ErrLeased, err)
	}
	return err
}

func (s codeRunStore) ReleaseLease(ctx context.Context, mainID, owner string) error {
	return s.ps.ReleaseProcessLease(ctx, mainID, owner)
}

// codeBusyErr keeps the Code busy error text while matching
// agentteam.ErrTurnBusy.
type codeBusyErr struct{ error }

func (e codeBusyErr) Is(target error) bool { return target == agentteam.ErrTurnBusy }
func (e codeBusyErr) Unwrap() error        { return e.error }

// codeTeam adapts one codeProcessEnv to the engine.
type codeTeam struct{ e *codeProcessEnv }

func (c codeTeam) EnsureRoleSession(_ context.Context, _ string, role *process.RoleSpec, work, existing string) (string, error) {
	return c.e.roleSession(role, work, existing)
}

func (c codeTeam) RunTurn(ctx context.Context, spec agentteam.TurnSpec) agentteam.TurnResult {
	c.e.touch()
	cs := codeTurnSpec{
		SessionID: spec.SessionID, MainSessionID: spec.MainSessionID, Role: spec.Role,
		Handoff: spec.Handoff, Attempt: spec.Attempt, Message: spec.Message,
		Kind: codeTurnNormal, SystemContext: spec.SystemContext, Model: spec.Model,
		Provider:   spec.Provider,
		ToolGroups: spec.ToolGroups, Admit: spec.Admit,
		// Code Cloud process turns (Orchestrator and roles) use the
		// session's Factory model; an explicit role model still wins.
		ModelMode: store.ModelModeFactory,
	}
	// Every server-started turn is bound to the context the engine runs it
	// with: a role's attempt context, or the driver pass's context for an
	// Orchestrator turn. Cancelling it (a stop, the lease lost or about to
	// expire) stops the runner, also one that registers afterwards, so no
	// turn keeps executing after this process stopped owning the run.
	cs.Stop = ctx
	res := c.e.turn(cs)
	err := res.Err
	if errors.Is(err, errCodeTurnBusy) {
		err = codeBusyErr{err}
	}
	return agentteam.TurnResult{Err: err, Usage: res.Usage, FinalText: res.FinalText}
}

func (c codeTeam) StopTurn(sessionID string) {
	if c.e.stopRole != nil {
		c.e.stopRole(sessionID)
	}
}

func (c codeTeam) OrchestratorMessage(run *process.Run) string {
	if c.e.prompts != nil {
		return c.e.prompts.OrchestratorMessage(run)
	}
	return codeOrchestratorMessage(run)
}
func (c codeTeam) HandoffMessage(run *process.Run, h *process.Handoff) string {
	if c.e.prompts != nil {
		return c.e.prompts.HandoffMessage(run, h)
	}
	return codeHandoffMessage(run, h)
}
func (c codeTeam) RoleSystemContext(run *process.Run, role *process.RoleSpec) string {
	if c.e.prompts != nil {
		return c.e.prompts.RoleSystemContext(run, role)
	}
	return codeRoleSystemContext(run, role)
}

func (c codeTeam) Progress(ctx context.Context, run *process.Run, h *process.Handoff, sid string) process.HandoffProgress {
	return c.e.progress(ctx, run, h, sid)
}

func (c codeTeam) Deliver(ctx context.Context, run *process.Run) (string, error) {
	return c.e.deliver(ctx, run)
}

// Delivered posts the Dossier's chat summary into the main session (a model
// message with a link to the full Dossier in the Process tab), so it stays
// in the transcript where the delivery happened.
func (c codeTeam) Delivered(ctx context.Context, run *process.Run) error {
	if c.e.persist == nil || run.Dossier == nil {
		return nil
	}
	c.e.persist(ctx, c.e.sessionID, "model", process.DossierChatSummary(run.Dossier, c.e.project == nil))
	return nil
}

func (c codeTeam) ScriptedOrchestrator(ctx context.Context, msg string) agentteam.TurnResult {
	c.e.touch()
	res := c.e.scriptedOrchestrator(ctx, msg)
	return agentteam.TurnResult{Err: res.Err, Usage: res.Usage, FinalText: res.FinalText}
}

func (c codeTeam) ScriptedRole(ctx context.Context, run *process.Run, h *process.Handoff, sid, msg string) (*process.Report, error) {
	c.e.touch()
	rep, err := c.e.scriptedRole(ctx, run, h, sid, msg)
	if err == nil && rep != nil && codeCrashAfterReportRole != "" && codeCrashAfterReportRole == h.Role {
		// Test knob: save the report like role_report does, then die
		// before it is applied.
		_, _ = c.e.updateRun(ctx, func(cur *process.Run) (bool, error) {
			return cur.SubmitReport(h.ID, h.Attempt, *rep) == nil, nil
		})
		slog.Warn("code process: test crash after report", "session", c.e.sessionID, "handoff", h.ID)
		codeCrashExit()
		return nil, agentteam.ErrTurnAbandoned
	}
	return rep, err
}

// Prepare reads the run's gated documents for the finishing handoff.
func (c codeTeam) Prepare(ctx context.Context) func(*process.Run) {
	docs := c.e.gateDocsNow(ctx)
	return func(cur *process.Run) { codeSyncGates(cur, docs) }
}

// SyncIfNeeded raises gates a missed sync left out.
func (c codeTeam) SyncIfNeeded(ctx context.Context, run *process.Run) {
	c.e.syncGatesIfNeeded(ctx, run)
}

// codeProcessConfig is the engine timing from the (test-swappable) vars.
func codeProcessConfig() agentteam.Config {
	return agentteam.Config{
		LeaseTTL: codeProcessLeaseTTL, LeaseRenew: codeProcessLeaseRenew,
		BusyWait: codeProcessBusyWait, BusyTries: codeProcessBusyTries,
		InterruptPoll: codeProcessInterruptPoll, ProgressEvery: codeProcessProgressEvery,
		OrchTurnMax: codeProcessOrchTurnMax, RunOrchTurnMax: codeProcessRunOrchTurnMax,
		StuckNotices: codeProcessStuckNotices,
	}
}

// team builds the engine team of this env.
func (e *codeProcessEnv) team() *agentteam.Team {
	c := codeTeam{e: e}
	t := &agentteam.Team{
		MainID: e.sessionID, Store: e.store(), Host: c, Prompts: c,
		Deliverer: c, Scripted: c, Owner: codeProcessOwner, Config: codeProcessConfig(),
		Shutdown: codeShutdownCtx, Log: "code process",
	}
	if e.log != "" {
		t.Log = e.log
	}
	t.Config.OrchWhileWorking = e.orchWhileWorking
	t.Config.SessionPerWork = e.sessionPerWork
	if e.progress != nil {
		t.Workspace = c
	}
	if e.ps != nil && e.rs == nil {
		t.Gates = c // Code Cloud runs have approval gates
	}
	return t
}

// drive runs one driver pass of the engine for this session.
func (e *codeProcessEnv) drive(parent context.Context) { e.team().Drive(parent) }
