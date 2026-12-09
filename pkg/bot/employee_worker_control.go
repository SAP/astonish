package bot

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/store"
)

// EmployeeWorkerControlService is optional beside the synchronous Send API.
// Each implementation retains independent worker history, but joins the single
// workspace effect lane before steering/stop/continuation. Observe/Await wait on
// runtime events, never model polling. Every effect rechecks original authority,
// current lease and remaining shared budget; these inputs grant none of them.
type EmployeeWorkerControlService interface {
	Start(context.Context, EmployeeWorkerStartRequest) (*EmployeeWorkerControlReceipt, error)
	Observe(context.Context, EmployeeWorkerObserveRequest) (*EmployeeWorkerSnapshot, error)
	Steer(context.Context, EmployeeWorkerSteerRequest) (*EmployeeWorkerControlReceipt, error)
	Stop(context.Context, EmployeeWorkerStopRequest) (*EmployeeWorkerControlReceipt, error)
	Continue(context.Context, EmployeeWorkerContinueRequest) (*EmployeeWorkerControlReceipt, error)
	Await(context.Context, EmployeeWorkerAwaitRequest) (*EmployeeWorkerSnapshot, error)
}
type EmployeeWorkerStartRequest struct {
	Message string `json:"message" jsonschema:"Nonblank valid UTF-8 private instruction, at most 32768 bytes."`
}
type EmployeeWorkerObserveRequest struct {
	WorkerID         string `json:"worker_id" jsonschema:"Existing durable worker handle, nonblank valid UTF-8 and at most 256 bytes."`
	ExpectedSequence int64  `json:"expected_sequence" jsonschema:"Nonnegative sequence from the last snapshot; cursor for reads and compare-and-swap for mutations."`
}
type EmployeeWorkerSteerRequest struct {
	WorkerID         string `json:"worker_id" jsonschema:"Existing durable worker handle, nonblank valid UTF-8 and at most 256 bytes."`
	ExpectedSequence int64  `json:"expected_sequence" jsonschema:"Nonnegative sequence from the last snapshot; cursor for reads and compare-and-swap for mutations."`
	Message          string `json:"message" jsonschema:"Nonblank valid UTF-8 private instruction, at most 32768 bytes."`
}
type EmployeeWorkerStopRequest struct {
	WorkerID         string `json:"worker_id" jsonschema:"Existing durable worker handle, nonblank valid UTF-8 and at most 256 bytes."`
	ExpectedSequence int64  `json:"expected_sequence" jsonschema:"Nonnegative sequence from the last snapshot; cursor for reads and compare-and-swap for mutations."`
}
type EmployeeWorkerContinueRequest struct {
	WorkerID         string `json:"worker_id" jsonschema:"Existing durable worker handle, nonblank valid UTF-8 and at most 256 bytes."`
	ExpectedSequence int64  `json:"expected_sequence" jsonschema:"Nonnegative sequence from the last snapshot; cursor for reads and compare-and-swap for mutations."`
	Message          string `json:"message" jsonschema:"Nonblank valid UTF-8 private instruction, at most 32768 bytes."`
}
type EmployeeWorkerWaitCondition string

const (
	EmployeeWorkerWaitProgress EmployeeWorkerWaitCondition = "progress"
	EmployeeWorkerWaitBoundary EmployeeWorkerWaitCondition = "boundary"
	EmployeeWorkerWaitTerminal EmployeeWorkerWaitCondition = "terminal"
	EmployeeWorkerMaxWait                                  = 30 * time.Second
)

type EmployeeWorkerAwaitRequest struct {
	WorkerID         string                      `json:"worker_id" jsonschema:"Existing durable worker handle, nonblank valid UTF-8 and at most 256 bytes."`
	ExpectedSequence int64                       `json:"expected_sequence" jsonschema:"Nonnegative sequence from the last snapshot; cursor for reads and compare-and-swap for mutations."`
	Condition        EmployeeWorkerWaitCondition `json:"condition"`
	WaitMillis       int64                       `json:"wait_millis"`
}
type EmployeeWorkerSnapshot struct {
	WorkerID            string                    `json:"worker_id"`
	DispatchID          string                    `json:"dispatch_id"`
	Sequence            int64                     `json:"sequence"`
	Lifecycle           store.BotWorkerLifecycle  `json:"lifecycle"`
	Settlement          store.BotWorkerSettlement `json:"settlement"`
	ProgressFingerprint string                    `json:"progress_fingerprint,omitempty"`
	Result              *EmployeeChatResult       `json:"result,omitempty"`
}
type EmployeeWorkerControlReceipt struct {
	Command  store.BotWorkerCommandReceipt `json:"command"`
	Snapshot EmployeeWorkerSnapshot        `json:"snapshot"`
	Applied  bool                          `json:"applied"`
}

func workerMessageValid(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= store.BotWorkerControlMaxMessageBytes
}
func validateWorkerRequest(id string, seq int64) error {
	if !utf8.ValidString(id) || strings.TrimSpace(id) == "" || len(id) > store.BotWorkerControlMaxIDBytes || seq < 0 {
		return store.ErrBotInvalid
	}
	return nil
}
func (r EmployeeWorkerStartRequest) Validate() error {
	if !workerMessageValid(r.Message) {
		return store.ErrBotInvalid
	}
	return nil
}
func (r EmployeeWorkerObserveRequest) Validate() error {
	return validateWorkerRequest(r.WorkerID, r.ExpectedSequence)
}
func (r EmployeeWorkerSteerRequest) Validate() error {
	if !workerMessageValid(r.Message) {
		return store.ErrBotInvalid
	}
	return validateWorkerRequest(r.WorkerID, r.ExpectedSequence)
}
func (r EmployeeWorkerStopRequest) Validate() error {
	return validateWorkerRequest(r.WorkerID, r.ExpectedSequence)
}
func (r EmployeeWorkerContinueRequest) Validate() error {
	if !workerMessageValid(r.Message) {
		return store.ErrBotInvalid
	}
	return validateWorkerRequest(r.WorkerID, r.ExpectedSequence)
}
func (r EmployeeWorkerAwaitRequest) Validate() error {
	if err := validateWorkerRequest(r.WorkerID, r.ExpectedSequence); err != nil {
		return err
	}
	if r.WaitMillis < 1 || r.WaitMillis > EmployeeWorkerMaxWait.Milliseconds() {
		return store.ErrBotInvalid
	}
	switch r.Condition {
	case EmployeeWorkerWaitProgress, EmployeeWorkerWaitBoundary, EmployeeWorkerWaitTerminal:
		return nil
	}
	return store.ErrBotInvalid
}

// SatisfiedBy never equates a saved file or worker completion with assignment
// completion. ExpectedSequence is a cursor for reads, a CAS for mutations.
func (r EmployeeWorkerAwaitRequest) SatisfiedBy(s EmployeeWorkerSnapshot) bool {
	if s.WorkerID != r.WorkerID || s.Sequence <= r.ExpectedSequence {
		return false
	}
	switch r.Condition {
	case EmployeeWorkerWaitProgress:
		return true
	case EmployeeWorkerWaitBoundary:
		return s.Settlement == store.BotWorkerEffectsKnown && (s.Lifecycle == store.BotWorkerParked || s.Lifecycle == store.BotWorkerWaitingApproval || s.Lifecycle == store.BotWorkerStopped || s.Lifecycle == store.BotWorkerCompleted || s.Lifecycle == store.BotWorkerFailed)
	case EmployeeWorkerWaitTerminal:
		return s.Lifecycle == store.BotWorkerStopped || s.Lifecycle == store.BotWorkerCompleted || s.Lifecycle == store.BotWorkerFailed || s.Lifecycle == store.BotWorkerFenced
	}
	return false
}

type employeeWorkerControlKey struct{}

func WithEmployeeWorkerControlService(ctx context.Context, s EmployeeWorkerControlService) context.Context {
	return context.WithValue(ctx, employeeWorkerControlKey{}, s)
}
func EmployeeWorkerControlServiceFromContext(ctx context.Context) EmployeeWorkerControlService {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(employeeWorkerControlKey{}).(EmployeeWorkerControlService)
	return s
}
func WithEmployeeWorkerControlServiceFromContext(dst, src context.Context) context.Context {
	if s := EmployeeWorkerControlServiceFromContext(src); s != nil {
		return WithEmployeeWorkerControlService(dst, s)
	}
	return dst
}

// Trusted invocation metadata is supplied by a server tool adapter, not public
// JSON. OriginalRun retains original caps/policy; CurrentLease follows renewals
// only. Implementations must not manufacture a fresh RunRequest on Continue.
type EmployeeWorkerInvocation struct {
	FunctionCallID string
	OriginalRun    *RunRequest
}
type employeeWorkerInvocationKey struct{}

func WithEmployeeWorkerInvocation(ctx context.Context, v EmployeeWorkerInvocation) context.Context {
	return context.WithValue(ctx, employeeWorkerInvocationKey{}, v)
}
func EmployeeWorkerInvocationFromContext(ctx context.Context) (EmployeeWorkerInvocation, bool) {
	if ctx == nil {
		return EmployeeWorkerInvocation{}, false
	}
	v, ok := ctx.Value(employeeWorkerInvocationKey{}).(EmployeeWorkerInvocation)
	return v, ok && v.OriginalRun != nil && strings.TrimSpace(v.FunctionCallID) != "" && len(v.FunctionCallID) <= store.BotWorkerControlMaxIDBytes
}
