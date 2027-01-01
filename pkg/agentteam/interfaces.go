// Package agentteam is the domain-neutral agent-team engine shared by Code
// Cloud (Factory runs) and Bots.
//
// A team run carries one request through a frozen process pack
// (pkg/process): an Orchestrator agent talks to the user and hands work items
// to role agents, each working in its own persistent session. The engine
// drives a run: it starts role turns for pending handoffs (in parallel unless
// a rule makes them exclusive), applies their reports, wakes the
// Orchestrator when there is something new, enforces Orchestrator interrupts,
// samples progress, delivers, and recovers runs whose driver died.
//
// Every change is a compare-and-set write through RunStore, a lease stops two
// processes from driving the same run, and the run's epoch tells a driver
// that the turn it ran was superseded. Products plug in through the
// interfaces below; the engine never knows about git, pull requests, Bots or
// HTTP.
package agentteam

import (
	"context"
	"errors"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

var (
	// ErrConflict is returned by RunStore.CAS when the revision changed.
	ErrConflict = errors.New("agentteam: run revision conflict")
	// ErrLeased is returned by RunStore.AcquireLease when another live
	// driver holds the run.
	ErrLeased = errors.New("agentteam: run is leased by another driver")
	// ErrTurnBusy is returned (wrapped) by SessionHost.RunTurn when the
	// session already runs a turn (typically the user's own).
	ErrTurnBusy = errors.New("agentteam: session busy")
	// ErrTurnAbandoned tells the engine a role turn must be neither finished
	// nor failed (test crash knobs); the handoff stays running for Recover.
	ErrTurnAbandoned = errors.New("agentteam: turn abandoned")
	// ErrNoOpenRun is returned by the tool operations when the run is not
	// open (running or waiting for the user).
	ErrNoOpenRun = errors.New("there is no open process run in this session")
)

// RunStore persists one run per main session. Load returns a nil run (and
// no error) when the session has no current run. CAS writes run when the
// stored revision equals rev and returns the new revision, or ErrConflict.
// AcquireLease takes or renews the lease when it is free, expired or held by
// owner, else returns ErrLeased. Errors may wrap ErrConflict / ErrLeased.
type RunStore interface {
	Load(ctx context.Context, mainID string) (*process.Run, int64, error)
	CAS(ctx context.Context, mainID string, rev int64, run *process.Run) (int64, error)
	AcquireLease(ctx context.Context, mainID, owner string, until time.Time) error
	ReleaseLease(ctx context.Context, mainID, owner string) error
}

// TurnSpec is one server-started agent turn. For an Orchestrator turn
// SessionID is the main session and Role is empty; for a role turn SessionID
// is the role's hidden session.
type TurnSpec struct {
	SessionID     string
	MainSessionID string
	Role          process.RoleID
	Handoff       string
	Attempt       int
	Message       string
	SystemContext string
	// Provider and Model choose the turn's LLM (empty: default).
	Provider string
	Model    string
	// ToolGroups restricts a role turn's tools (empty: adapter defaults).
	ToolGroups []string
	// Admit, when set, is called by the host right after the turn's runner
	// is registered (where stop scans find it). A false answer stops the
	// runner at once. Checking after registration closes the window
	// between the driver's last admission check and registration: a pause
	// either commits before this check (the turn stops here) or after it
	// (its stop scan sees the registered runner). It fails closed: an
	// attempt it cannot verify is refused, and the driver resolves it.
	Admit func() bool
}

// TurnResult is the outcome of a turn.
type TurnResult struct {
	Err       error
	Usage     process.Usage
	FinalText string
}

// SessionHost runs turns in sessions the adapter owns.
type SessionHost interface {
	// EnsureRoleSession returns the role's hidden session id, creating it
	// when existing is empty or gone. work is the handoff's work label when
	// Config.SessionPerWork is on, else "" (one session per role).
	EnsureRoleSession(ctx context.Context, mainID string, role *process.RoleSpec, work, existing string) (string, error)
	// RunTurn runs one turn and returns when it ends. A busy session yields
	// an error that matches ErrTurnBusy.
	RunTurn(ctx context.Context, spec TurnSpec) TurnResult
	// StopTurn stops the running turn of a session (an Orchestrator
	// interrupt). It must be safe when nothing runs.
	StopTurn(sessionID string)
}

// Workspace samples what a running role turn is doing (optional).
type Workspace interface {
	Progress(ctx context.Context, run *process.Run, h *process.Handoff, sessionID string) process.HandoffProgress
}

// Deliverer delivers a run whose delivery rule passed (a pull request, a
// final message). It must be idempotent: a delivery cut off by a restart is
// run again.
type Deliverer interface {
	Deliver(ctx context.Context, run *process.Run) (url string, err error)
}

// DeliveredNotifier is optionally implemented by a Deliverer: it is told
// once a delivery is recorded (the run is delivered, its Dossier built), for
// example to post a summary into the conversation. The driver records the
// delivery as posted after a nil error; a post lost to a crash (or an error)
// is repeated at the start of the next driver pass, so it is at least once.
type DeliveredNotifier interface {
	Delivered(ctx context.Context, run *process.Run) error
}

// Gates is optional: approval gates over the documents roles write (Code
// Cloud). The driver never reads documents itself.
type Gates interface {
	// Prepare reads what a gate sync needs, outside any compare-and-set
	// (the role's turn is over, so its documents are final), and returns
	// the change to apply inside the write that finishes the handoff.
	Prepare(ctx context.Context) func(*process.Run)
	// SyncIfNeeded raises gates a missed sync left out (a report applied on
	// recovery, a failed read) before more work starts.
	SyncIfNeeded(ctx context.Context, run *process.Run)
}

// Prompts renders the messages and per-turn contracts of a team.
type Prompts interface {
	OrchestratorMessage(run *process.Run) string
	HandoffMessage(run *process.Run, h *process.Handoff) string
	RoleSystemContext(run *process.Run, role *process.RoleSpec) string
}

// Scripted replaces model turns with a deterministic script (tests only).
type Scripted interface {
	ScriptedOrchestrator(ctx context.Context, msg string) TurnResult
	// ScriptedRole may return ErrTurnAbandoned to leave the handoff running.
	ScriptedRole(ctx context.Context, run *process.Run, h *process.Handoff, sessionID, msg string) (*process.Report, error)
}

// Classifier picks a request's track and flags from the pack.
type Classifier interface {
	Classify(ctx context.Context, p *process.Pack, request string) (process.TrackID, map[process.FlagID]bool)
}

// Authorizer re-authorizes a run's owner on every recovery pickup.
type Authorizer interface {
	OwnerStillAllowed(ctx context.Context, owner process.RunOwner) (bool, error)
}
