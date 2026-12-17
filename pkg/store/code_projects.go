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

// CodeStepID identifies one step of the publish pipeline.
type CodeStepID string

const (
	CodeStepCreateRepo CodeStepID = "create_repo"
	CodeStepPush       CodeStepID = "push"
	CodeStepCodify     CodeStepID = "codify"
	CodeStepBuild      CodeStepID = "build"
	CodeStepCapture    CodeStepID = "capture"
	CodeStepProve      CodeStepID = "prove"
	CodeStepPublish    CodeStepID = "publish"
)

// CodePublishSteps lists the publish pipeline steps in execution order.
var CodePublishSteps = []CodeStepID{
	CodeStepCreateRepo,
	CodeStepPush,
	CodeStepCodify,
	CodeStepBuild,
	CodeStepCapture,
	CodeStepProve,
	CodeStepPublish,
}

// CodeStepStatus is the status of one publish pipeline step.
type CodeStepStatus string

const (
	CodeStepPending CodeStepStatus = "pending"
	CodeStepRunning CodeStepStatus = "running"
	CodeStepDone    CodeStepStatus = "done"
	CodeStepFailed  CodeStepStatus = "failed"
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
}

// CodeProject is a team-visible Code Cloud project backed by a GitHub repo.
type CodeProject struct {
	ID              string            `json:"id"`
	Slug            string            `json:"slug"`
	Name            string            `json:"name"`
	RepoOwner       string            `json:"repoOwner"`
	RepoName        string            `json:"repoName"`
	RepoURL         string            `json:"repoUrl"`
	CloneURL        string            `json:"cloneUrl"`
	DefaultBranch   string            `json:"defaultBranch"`
	Private         bool              `json:"private"`
	CurrentEnv      int               `json:"currentEnv"`
	Status          CodeProjectStatus `json:"status"`
	Publish         CodePublishState  `json:"publish"`
	OriginSessionID string            `json:"originSessionId,omitempty"`
	CreatedBy       string            `json:"createdBy"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// CodeEnvStatus is the status of one environment version.
type CodeEnvStatus string

const (
	CodeEnvBuilding CodeEnvStatus = "building"
	CodeEnvProven   CodeEnvStatus = "proven"
	CodeEnvFailed   CodeEnvStatus = "failed"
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
	DeleteProject(ctx context.Context, id string) error

	// PutEnvVersion upserts by (project, version).
	PutEnvVersion(ctx context.Context, v *CodeEnvVersion) error
	GetEnvVersion(ctx context.Context, projectID string, version int) (*CodeEnvVersion, error)
	ListEnvVersions(ctx context.Context, projectID string) ([]*CodeEnvVersion, error)

	BindSession(ctx context.Context, b *CodeSessionBinding) error
	// GetBinding returns nil, nil when the session is unbound.
	GetBinding(ctx context.Context, sessionID string) (*CodeSessionBinding, error)
	ListBindings(ctx context.Context, projectID string) ([]*CodeSessionBinding, error)
	UnbindSession(ctx context.Context, sessionID string) error
}
