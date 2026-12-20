package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// CodeProjectStatus is the lifecycle status of a Code Cloud project.
type CodeProjectStatus string

const (
	CodeProjectPublishing CodeProjectStatus = "publishing"
	CodeProjectReady      CodeProjectStatus = "ready"
	CodeProjectFailed     CodeProjectStatus = "failed"
)

// CodeProjectSource records how a project was created.
type CodeProjectSource string

const (
	CodeSourcePublish CodeProjectSource = "publish"
	CodeSourceImport  CodeProjectSource = "import"
)

// CodeJobKind identifies which pipeline a project job runs.
type CodeJobKind string

const (
	CodeJobPublish CodeJobKind = "publish"
	CodeJobRebuild CodeJobKind = "rebuild"
	// CodeJobImport is legacy: imports are connect-only and no longer run
	// a pipeline. Kept so legacy rows still render.
	CodeJobImport CodeJobKind = "import"
	// CodeJobEnvironment builds an env version from a setup session's
	// branch (sync -> codify -> build -> capture -> prove -> publish).
	CodeJobEnvironment CodeJobKind = "environment"
)

// CodeSetupStepID identifies one optional, redoable project setup step.
type CodeSetupStepID string

const (
	CodeSetupUnderstand  CodeSetupStepID = "understand"
	CodeSetupEnvironment CodeSetupStepID = "environment"
	CodeSetupPreview     CodeSetupStepID = "preview"
	// CodeSetupChecks and CodeSetupRefresh are legacy steps: their stored
	// state still decodes but they are no longer offered.
	CodeSetupChecks  CodeSetupStepID = "checks"
	CodeSetupRefresh CodeSetupStepID = "refresh"
)

// CodeSetupSteps returns the setup steps in display order (fresh copy).
func CodeSetupSteps() []CodeSetupStepID {
	return []CodeSetupStepID{
		CodeSetupUnderstand,
		CodeSetupEnvironment,
		CodeSetupPreview,
	}
}

// CodeSetupStatus is the status of one setup step.
type CodeSetupStatus string

const (
	CodeSetupPending    CodeSetupStatus = "pending"
	CodeSetupInProgress CodeSetupStatus = "in_progress"
	CodeSetupDone       CodeSetupStatus = "done"
)

// CodeSetupNoteLimit bounds a setup step note (1 KiB).
const CodeSetupNoteLimit = 1024

// CodeSetupStepState is the persisted state of one setup step.
type CodeSetupStepState struct {
	Status      CodeSetupStatus `json:"status"`
	SessionID   string          `json:"sessionId,omitempty"`
	StartedAt   *time.Time      `json:"startedAt,omitempty"`
	CompletedAt *time.Time      `json:"completedAt,omitempty"`
	Note        string          `json:"note,omitempty"`
	// Branch is the session's own setup branch (never the default branch).
	Branch string `json:"branch,omitempty"`
	// PRNumber / PRURL is the pull request Save opened for the branch.
	PRNumber int    `json:"prNumber,omitempty"`
	PRURL    string `json:"prUrl,omitempty"`
}

// CodeRepoManifest is one package manifest found in a repository.
type CodeRepoManifest struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// CodeRepoMap summarises a repository without running it.
type CodeRepoMap struct {
	FileCount       int                `json:"fileCount"`
	Shape           string             `json:"shape"` // docs | single | multi
	Manifests       []CodeRepoManifest `json:"manifests,omitempty"`
	Workspaces      []string           `json:"workspaces,omitempty"`
	ComposeServices []string           `json:"composeServices,omitempty"`
	CIFiles         []string           `json:"ciFiles,omitempty"`
	HasAgentsMD     bool               `json:"hasAgentsMd"`
	HasRecipe       bool               `json:"hasRecipe"`
	HasStartScript  bool               `json:"hasStartScript"`
	Languages       []string           `json:"languages,omitempty"`
	WebHints        []string           `json:"webHints,omitempty"`
	// DockerHints lists why the repository looks like it uses Docker
	// (Dockerfile, compose file, Docker SDK dependency).
	DockerHints []string  `json:"dockerHints,omitempty"`
	Error       string    `json:"error,omitempty"`
	ComputedAt  time.Time `json:"computedAt"`
	CommitSHA   string    `json:"commitSha,omitempty"`
}

// CodeResources is a project's sandbox sizing override. Zero fields mean
// "use the daemon's global default".
type CodeResources struct {
	MemoryMiB int `json:"memoryMiB,omitempty"`
	CPUs      int `json:"cpus,omitempty"`
}

// CodeSecretEnv injects one credential field as an environment variable.
type CodeSecretEnv struct {
	Var   string `json:"var"`
	Field string `json:"field"`
}

// CodeSecretFile materializes one credential field as a file.
type CodeSecretFile struct {
	Path  string `json:"path"`
	Field string `json:"field"`
	Mode  string `json:"mode,omitempty"`
}

// CodeSecretRequirement declares a credential the project's code needs and
// where sessions receive it. It never holds a value: the value is resolved
// per user (personal credential first, then team) at session start.
type CodeSecretRequirement struct {
	Name        string           `json:"name"`
	Type        CredentialType   `json:"type"`
	Description string           `json:"description,omitempty"`
	Required    bool             `json:"required"`
	Env         []CodeSecretEnv  `json:"env,omitempty"`
	Files       []CodeSecretFile `json:"files,omitempty"`
}

// CodeSetupState is the persisted setup state of a project.
type CodeSetupState struct {
	RepoMap *CodeRepoMap                           `json:"repoMap,omitempty"`
	Steps   map[CodeSetupStepID]CodeSetupStepState `json:"steps,omitempty"`
	// EnvBranch is the branch the current env was built from. Legacy: kept
	// so old rows decode and for the one-time recipe import; unused otherwise.
	EnvBranch string `json:"envBranch,omitempty"`
	// RecipeOnDefault is legacy (recipes now live in Astonish). Unused.
	RecipeOnDefault bool `json:"recipeOnDefault,omitempty"`
	// PinnedTargets are Makefile targets shown as buttons in the session header.
	PinnedTargets []string `json:"pinnedTargets,omitempty"`
	// GitHost is the GitHub server of the repository (normalized web URL,
	// e.g. "https://github.com"). Empty on older rows: derived from RepoURL.
	GitHost string `json:"gitHost,omitempty"`
}

// Step returns the state of id, pending when absent.
func (s CodeSetupState) Step(id CodeSetupStepID) CodeSetupStepState {
	st, ok := s.Steps[id]
	if !ok || st.Status == "" {
		st.Status = CodeSetupPending
	}
	return st
}

// SetStep stores st for id, bounding the note.
func (s *CodeSetupState) SetStep(id CodeSetupStepID, st CodeSetupStepState) {
	if s.Steps == nil {
		s.Steps = map[CodeSetupStepID]CodeSetupStepState{}
	}
	if len(st.Note) > CodeSetupNoteLimit {
		st.Note = st.Note[:CodeSetupNoteLimit]
	}
	s.Steps[id] = st
}

// CodeStepID identifies one step of a project pipeline.
type CodeStepID string

const (
	CodeStepCreateRepo CodeStepID = "create_repo"
	CodeStepPush       CodeStepID = "push"
	CodeStepCodify     CodeStepID = "codify"
	CodeStepBuild      CodeStepID = "build"
	CodeStepCapture    CodeStepID = "capture"
	CodeStepProve      CodeStepID = "prove"
	CodeStepPublish    CodeStepID = "publish"
	CodeStepConnect    CodeStepID = "connect"
	CodeStepClone      CodeStepID = "clone"
	CodeStepOnboard    CodeStepID = "onboard"
	CodeStepBranch     CodeStepID = "branch"
	CodeStepFetch      CodeStepID = "fetch"
	CodeStepPR         CodeStepID = "pr"
	CodeStepMerge      CodeStepID = "merge"
	CodeStepSync       CodeStepID = "sync"
	// CodeStepSnapshot captures a running session as the environment layer.
	CodeStepSnapshot CodeStepID = "snapshot"
	// codify, build, capture, fetch and sync only render older rows.
)

// CodePipeline returns the ordered steps of the pipeline for kind. An empty
// or unknown kind returns the publish pipeline. The returned slice is a
// fresh copy the caller may modify.
func CodePipeline(kind CodeJobKind) []CodeStepID {
	switch kind {
	case CodeJobRebuild:
		return []CodeStepID{
			CodeStepFetch,
			CodeStepCodify,
			CodeStepBuild,
			CodeStepCapture,
			CodeStepProve,
			CodeStepPublish,
		}
	case CodeJobEnvironment:
		// The environment is a snapshot of a working session.
		return []CodeStepID{
			CodeStepSnapshot,
			CodeStepProve,
			CodeStepPublish,
		}
	case CodeJobImport:
		// Legacy: only used to render rows left by the removed pipeline.
		return []CodeStepID{CodeStepConnect}
	default:
		return []CodeStepID{
			CodeStepCreateRepo,
			CodeStepPush,
			CodeStepSnapshot,
			CodeStepProve,
			CodeStepPublish,
		}
	}
}

// CodePublishSteps lists the publish pipeline steps in execution order.
// Kept for compatibility; equal to CodePipeline(CodeJobPublish).
var CodePublishSteps = CodePipeline(CodeJobPublish)

// CodeStepStatus is the status of one pipeline step.
type CodeStepStatus string

const (
	CodeStepPending CodeStepStatus = "pending"
	CodeStepRunning CodeStepStatus = "running"
	CodeStepDone    CodeStepStatus = "done"
	CodeStepFailed  CodeStepStatus = "failed"
	// CodeStepWaiting marks a gate step (merge) waiting on an external event.
	CodeStepWaiting CodeStepStatus = "waiting"
)

// CodeStepLogLimit bounds the persisted log tail of a step (8 KiB).
const CodeStepLogLimit = 8 * 1024

// CodePublishStep is the persisted state of one pipeline step.
type CodePublishStep struct {
	ID         CodeStepID     `json:"id"`
	Status     CodeStepStatus `json:"status"`
	StartedAt  *time.Time     `json:"startedAt,omitempty"`
	FinishedAt *time.Time     `json:"finishedAt,omitempty"`
	Log        string         `json:"log,omitempty"` // tail ≤ CodeStepLogLimit
	Error      string         `json:"error,omitempty"`
}

// CodePublishState is the persisted publish pipeline state of a project.
type CodePublishState struct {
	Steps         []CodePublishStep `json:"steps,omitempty"`
	TargetVersion int               `json:"targetVersion,omitempty"`
	CommitSHA     string            `json:"commitSha,omitempty"`
	// Kind is the pipeline being run; empty (legacy rows) means publish.
	Kind   CodeJobKind `json:"kind,omitempty"`
	Reason string      `json:"reason,omitempty"`
	// SyncSessionID is the setup session an environment job pushes from.
	SyncSessionID string `json:"syncSessionId,omitempty"`
	// SnapshotSessionID is the session an environment job snapshots.
	SnapshotSessionID string `json:"snapshotSessionId,omitempty"`
}

// EffectiveKind returns the pipeline kind, defaulting to publish.
func (s CodePublishState) EffectiveKind() CodeJobKind {
	if s.Kind == "" {
		return CodeJobPublish
	}
	return s.Kind
}

// CodeProject is a team-visible Code Cloud project backed by a GitHub repo.
type CodeProject struct {
	ID            string            `json:"id"`
	Slug          string            `json:"slug"`
	Name          string            `json:"name"`
	RepoOwner     string            `json:"repoOwner"`
	RepoName      string            `json:"repoName"`
	RepoURL       string            `json:"repoUrl"`
	CloneURL      string            `json:"cloneUrl"`
	DefaultBranch string            `json:"defaultBranch"`
	Private       bool              `json:"private"`
	CurrentEnv    int               `json:"currentEnv"`
	Status        CodeProjectStatus `json:"status"`
	Publish       CodePublishState  `json:"publish"`
	Setup         CodeSetupState    `json:"setup"`
	Resources     CodeResources     `json:"resources"`
	// SecretRequirements declares the credentials the project's code needs.
	SecretRequirements []CodeSecretRequirement `json:"secretRequirements,omitempty"`
	Source             CodeProjectSource       `json:"source"`
	RemoteSHA          string                  `json:"remoteSha,omitempty"`
	CheckedAt          *time.Time              `json:"checkedAt,omitempty"`
	OriginSessionID    string                  `json:"originSessionId,omitempty"`
	CreatedBy          string                  `json:"createdBy"`
	CreatedAt          time.Time               `json:"createdAt"`
	UpdatedAt          time.Time               `json:"updatedAt"`
}

// CodeEnvStatus is the status of one environment version.
type CodeEnvStatus string

const (
	CodeEnvBuilding CodeEnvStatus = "building"
	CodeEnvProven   CodeEnvStatus = "proven"
	CodeEnvFailed   CodeEnvStatus = "failed"
	// CodeEnvSuperseded marks a proven version replaced by a newer one.
	CodeEnvSuperseded CodeEnvStatus = "superseded"
)

// CodeEnvVersion is one environment template version (Env vN) of a project.
type CodeEnvVersion struct {
	ID           string        `json:"id"`
	ProjectID    string        `json:"projectId"`
	Version      int           `json:"version"`
	TemplateSlug string        `json:"templateSlug"`
	LayerID      string        `json:"layerId"`
	LayerChain   []string      `json:"layerChain"`
	CommitSHA    string        `json:"commitSha"`
	EnvYAMLHash  string        `json:"envYamlHash"`
	SizeBytes    int64         `json:"sizeBytes"`
	Status       CodeEnvStatus `json:"status"`
	Reason       string        `json:"reason,omitempty"`
	ProofLog     string        `json:"proofLog,omitempty"`
	ProvenAt     *time.Time    `json:"provenAt,omitempty"`
	CreatedAt    time.Time     `json:"createdAt"`
}

// CodeSessionRole is the role of a session within a project.
type CodeSessionRole string

const (
	CodeSessionOrigin  CodeSessionRole = "origin"
	CodeSessionProject CodeSessionRole = "project"
)

// CodeSessionBinding binds a chat session to a project and env version.
type CodeSessionBinding struct {
	SessionID  string          `json:"sessionId"`
	ProjectID  string          `json:"projectId"`
	EnvVersion int             `json:"envVersion"`
	Role       CodeSessionRole `json:"role"`
	UserID     string          `json:"userId"`
	CreatedAt  time.Time       `json:"createdAt"`
}

var (
	// ErrCodeProjectNotFound is returned when a project (or a dependent
	// record such as an env version) does not exist.
	ErrCodeProjectNotFound = errors.New("code project not found")
	// ErrCodeEnvVersionNotFound is returned when an env version does not
	// exist. It wraps ErrCodeProjectNotFound so errors.Is matches both.
	ErrCodeEnvVersionNotFound = fmt.Errorf("%w: env version not found", ErrCodeProjectNotFound)
	// ErrCodeProjectExists is returned when a project slug or repo
	// owner/name pair is already taken.
	ErrCodeProjectExists = errors.New("code project already exists")
)

// CodeProjectStore persists team-scoped Code Cloud projects, their
// environment versions and session bindings.
type CodeProjectStore interface {
	CreateProject(ctx context.Context, p *CodeProject) error
	GetProject(ctx context.Context, id string) (*CodeProject, error)
	ListProjects(ctx context.Context) ([]*CodeProject, error)
	// UpdateProject updates name, status, current_env, publish_state,
	// origin session and repo fields.
	UpdateProject(ctx context.Context, p *CodeProject) error
	// SetProjectRemote records the default-branch tip and when it was
	// checked, writing only remote_sha and checked_at so concurrent
	// updates to other fields are not overwritten.
	SetProjectRemote(ctx context.Context, id, sha string, checkedAt time.Time) error
	DeleteProject(ctx context.Context, id string) error

	// PutEnvVersion upserts by (project, version).
	PutEnvVersion(ctx context.Context, v *CodeEnvVersion) error
	GetEnvVersion(ctx context.Context, projectID string, version int) (*CodeEnvVersion, error)
	ListEnvVersions(ctx context.Context, projectID string) ([]*CodeEnvVersion, error)
	// DeleteEnvVersion removes one env version row; it returns
	// ErrCodeEnvVersionNotFound when the version is absent.
	DeleteEnvVersion(ctx context.Context, projectID string, version int) error

	BindSession(ctx context.Context, b *CodeSessionBinding) error
	// GetBinding returns nil, nil when the session is unbound.
	GetBinding(ctx context.Context, sessionID string) (*CodeSessionBinding, error)
	ListBindings(ctx context.Context, projectID string) ([]*CodeSessionBinding, error)
	UnbindSession(ctx context.Context, sessionID string) error
}
