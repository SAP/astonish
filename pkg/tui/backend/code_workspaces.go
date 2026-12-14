package backend

import (
	"context"
	"errors"
)

// WorkspaceMode selects local checkout isolation; it is not a sandbox policy.
type WorkspaceMode string

const (
	WorkspaceCurrent     WorkspaceMode = "current"
	WorkspaceIndependent WorkspaceMode = "independent"
	WorkspaceAsk         WorkspaceMode = "ask"
)

type WorkspaceCopyMode string

const (
	WorkspaceCommitted   WorkspaceCopyMode = "committed"
	WorkspaceCurrentWork WorkspaceCopyMode = "current-work"
)

// WorkspaceLaunchRequest is prepared by the local backend, then handed to a
// fresh Code process only after the terminal and runtime resources are closed.
type WorkspaceLaunchRequest struct {
	Mode        WorkspaceMode
	CopyMode    WorkspaceCopyMode
	BaseRef     string
	WorkingDir  string
	ProjectRoot string
	WorkspaceID string
	SessionID   string
	Label       string
	// DeleteSessionID requests internal post-shutdown cleanup before launching;
	// it is never forwarded as a CLI flag.
	DeleteSessionID string
}
type WorkspaceHandoffError struct{ Request WorkspaceLaunchRequest }

func (e *WorkspaceHandoffError) Error() string {
	return "opening Code in workspace " + e.Request.WorkingDir
}

// CodeWorkspaceBackend is optional; remote backends do not implement it.
// PrepareWorkspaceLaunch creates/validates a destination, but never changes CWD.
// A caller exits tui.Run with WorkspaceHandoffError after successful preparation.
type CodeWorkspaceBackend interface {
	PrepareWorkspaceLaunch(context.Context, WorkspaceLaunchRequest) (WorkspaceLaunchRequest, error)
}

// ReintegrationPhase is the typed outcome of one /reintegrate step.
type ReintegrationPhase string

const (
	ReintegrateReady              ReintegrationPhase = "ready"
	ReintegrateWorkspaceConflicts ReintegrationPhase = "workspace-conflicts"
	ReintegratePopConflicts       ReintegrationPhase = "pop-conflicts"
	ReintegrateDone               ReintegrationPhase = "done"
	ReintegrateNoChanges          ReintegrationPhase = "no-changes"
)

// ErrReintegrateSourceMoved reports that the source branch advanced after
// Prepare; the caller syncs again.
var ErrReintegrateSourceMoved = errors.New("source branch moved")

type ReintegrationStatus struct {
	Phase           ReintegrationPhase
	SourceBranch    string
	WorkspaceBranch string
	SourceTip       string
	Conflicts       []string
	TargetDirty     []string
	CommitSHA       string
	Subject         string
	StashRef        string
	OriginalRoot    string
	WorkspaceRoot   string
	// NeedsStash is set when the original checkout has uncommitted changes and
	// stashing was not yet allowed by the user.
	NeedsStash bool
}

// CodeReintegrationBackend is implemented only by local Code sessions that own
// a managed workspace. Git steps are deterministic; conflict resolution runs
// as ordinary agent turns between calls.
type CodeReintegrationBackend interface {
	PrepareReintegration(context.Context) (ReintegrationStatus, error)
	FinishReintegration(ctx context.Context, allowStash bool, expectedSourceTip string) (ReintegrationStatus, error)
	CompleteReintegrationStashPop(context.Context) (ReintegrationStatus, error)
}
