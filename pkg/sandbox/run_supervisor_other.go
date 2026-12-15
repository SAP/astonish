//go:build !linux

package sandbox

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"io"
)

// RunSupervisorConfig is outer, trusted configuration. Neither its socket nor
// its cgroup hierarchy may be mounted in the workload root. WorkerBinary must
// be the immutable outer astonish executable, never an overlay executable.
type RunSupervisorConfig struct {
	Socket       string
	RootFS       string
	CgroupRoot   string
	WorkerBinary string
	Incarnation  ComputeIncarnation
	UID          uint32
	GID          uint32
	// RevokeAuthorities revokes only named, run-scoped grants owned by the caller.
	RevokeAuthorities func(context.Context, ComputeRunToken, []string) error
}

type RunSupervisorRequest struct {
	Operation    string            `json:"operation"`
	BootID       uuid.UUID         `json:"boot_id"`
	Token        ComputeRunToken   `json:"token"`
	Argv         []string          `json:"argv,omitempty"`
	Env          []string          `json:"env,omitempty"`
	Workdir      string            `json:"workdir,omitempty"`
	TTY          bool              `json:"tty,omitempty"`
	Rows         uint16            `json:"rows,omitempty"`
	Cols         uint16            `json:"cols,omitempty"`
	SecretFiles  map[string][]byte `json:"secret_files,omitempty"`
	AuthorityIDs []string          `json:"authority_ids,omitempty"`
	Service      SessionServiceID  `json:"service,omitempty"`
	Viewport     Viewport          `json:"viewport,omitempty"`
}

type RunSupervisorFrameType string

const (
	RunSupervisorFrameStdin  RunSupervisorFrameType = "stdin"
	RunSupervisorFrameEOF    RunSupervisorFrameType = "eof"
	RunSupervisorFrameResize RunSupervisorFrameType = "resize"
	RunSupervisorFrameStdout RunSupervisorFrameType = "stdout"
	RunSupervisorFrameStderr RunSupervisorFrameType = "stderr"
	RunSupervisorFrameExit   RunSupervisorFrameType = "exit"
	RunSupervisorFrameOK     RunSupervisorFrameType = "ok"
	RunSupervisorFrameError  RunSupervisorFrameType = "error"
)

// Receipt is deliberately local: it does not erase intentional workspace copies
// or revoke arbitrary external persistent API keys.
type RunSupervisorRevocationReceipt struct {
	BootID                   uuid.UUID       `json:"boot_id"`
	Token                    ComputeRunToken `json:"token"`
	ProcessesJoined          bool            `json:"processes_joined"`
	EphemeralGrantRemoved    bool            `json:"ephemeral_grant_removed"`
	ScopedAuthoritiesRevoked bool            `json:"scoped_authorities_revoked"`
}

type RunSupervisorFrame struct {
	Type     RunSupervisorFrameType          `json:"type"`
	Data     []byte                          `json:"data,omitempty"`
	Error    string                          `json:"error,omitempty"`
	BootID   uuid.UUID                       `json:"boot_id,omitempty"`
	ExitCode int                             `json:"exit_code,omitempty"`
	Rows     uint16                          `json:"rows,omitempty"`
	Cols     uint16                          `json:"cols,omitempty"`
	Receipt  *RunSupervisorRevocationReceipt `json:"receipt,omitempty"`
	// ServiceState answers service-status ("running" or "stopped").
	ServiceState string `json:"service_state,omitempty"`
}

const (
	RunSupervisorHello     = "hello"
	RunSupervisorOpen      = "open"
	RunSupervisorLaunch    = "launch"
	RunSupervisorSeal      = "seal"
	RunSupervisorTerminate = "terminate"
	runSupervisorWorker    = "worker"
)

var ErrRunSupervisorUnsupported = errors.New("sandbox: protected run supervisor unavailable")

// RunSupervisorContextReader must return promptly when its context is canceled.
// The supervisor joins each ReadContext call and never closes caller-owned input.
type RunSupervisorContextReader interface {
	ReadContext(context.Context, []byte) (int, error)
}

// RunSupervisorOwnedInput explicitly transfers input cleanup to the pump owner.
// Close must be idempotent, return promptly, and unblock any concurrent Read.
// Cleanup joins that read before publishing a result; an arbitrary ReadCloser
// without this wrapper remains caller-owned and is not implicitly closed.
type RunSupervisorOwnedInput struct{ io.ReadCloser }

func (r RunSupervisorOwnedInput) ReadContext(context.Context, []byte) (int, error) {
	return 0, ErrRunSupervisorUnsupported
}
func RunSupervisorInput(context.Context, io.Reader) (io.Reader, error) {
	return nil, ErrRunSupervisorUnsupported
}

type RunSupervisor struct{}

func NewRunSupervisor(RunSupervisorConfig) (*RunSupervisor, error) {
	return nil, ErrRunSupervisorUnsupported
}
func (*RunSupervisor) BootID() uuid.UUID               { return uuid.Nil }
func (*RunSupervisor) Open(RunSupervisorRequest) error { return ErrRunSupervisorUnsupported }
func (*RunSupervisor) Seal(RunSupervisorRequest) error { return ErrRunSupervisorUnsupported }
func (*RunSupervisor) TerminateAndVerifyEmpty(context.Context, RunSupervisorRequest) error {
	return ErrRunSupervisorUnsupported
}
func (*RunSupervisor) Launch(context.Context, RunSupervisorRequest, io.Reader, io.Writer, io.Writer) (int, error) {
	return -1, ErrRunSupervisorUnsupported
}
func (*RunSupervisor) Serve(context.Context) error { return ErrRunSupervisorUnsupported }
func RunSupervisorWorker() error                   { return ErrRunSupervisorUnsupported }
func MountSupervisorPublic(context.Context, string, string, uint32, uint32) error {
	return ErrRunSupervisorUnsupported
}
func RunSupervisorIDMapUserNS() error { return ErrRunSupervisorUnsupported }

func RunSupervisorExecWorker() error { return ErrRunSupervisorUnsupported }
func CallRunSupervisor(context.Context, string, RunSupervisorRequest, io.Reader, io.Writer, io.Writer) (RunSupervisorFrame, error) {
	return RunSupervisorFrame{}, ErrRunSupervisorUnsupported
}

func (*RunSupervisor) TerminateAndRevoke(context.Context, RunSupervisorRequest) (*RunSupervisorRevocationReceipt, error) {
	return nil, ErrRunSupervisorUnsupported
}
func CallRunSupervisorFrames(context.Context, string, RunSupervisorRequest, <-chan RunSupervisorFrame, io.Writer, io.Writer) (RunSupervisorFrame, error) {
	return RunSupervisorFrame{}, ErrRunSupervisorUnsupported
}

func (*RunSupervisor) StartService(context.Context, RunSupervisorRequest) error {
	return ErrRunSupervisorUnsupported
}
func (*RunSupervisor) StopService(context.Context, RunSupervisorRequest) error {
	return ErrRunSupervisorUnsupported
}
func (*RunSupervisor) ServiceStatus(RunSupervisorRequest) (SessionServiceState, error) {
	return "", ErrRunSupervisorUnsupported
}
