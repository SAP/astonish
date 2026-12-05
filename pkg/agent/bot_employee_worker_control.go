package agent

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"io"
)

// NewBotEmployeeWorkerControlTools builds only the six pinned local adapters.
// bind must reject worker/research/title/control modes and check current owner,
// lease, revocation, isolation and the original shared budget on every invocation.
func NewBotEmployeeWorkerControlTools(original *bot.RunRequest, bind func(tool.Context) (tool.Context, error)) ([]tool.Tool, error) {
	if original == nil || bind == nil {
		return nil, fmt.Errorf("invalid Employee worker binding")
	}
	var out []tool.Tool
	seal := func(t tool.Tool, err error) error {
		if err != nil {
			return err
		}
		r, ok := t.(proposalCaptureRunnable)
		if !ok {
			return store.ErrBotUnsupported
		}
		out = append(out, &botEmployeeChatTool{proposalCaptureRunnable: r, workerControl: true, bind: func(c tool.Context) (tool.Context, error) {
			b, err := bind(c)
			if err != nil {
				return nil, err
			}
			if b == nil {
				return nil, store.ErrBotForbidden
			}
			return workerInvocationToolContext{Context: b, invocation: bot.EmployeeWorkerInvocation{FunctionCallID: c.FunctionCallID(), OriginalRun: original}}, nil
		}})
		return nil
	}
	service := func(c tool.Context) (bot.EmployeeWorkerControlService, error) {
		s := bot.EmployeeWorkerControlServiceFromContext(c)
		if s == nil {
			return nil, store.ErrBotUnsupported
		}
		return s, nil
	}
	if err := seal(functiontool.New(functiontool.Config{Name: "employee_worker_start", Description: "Start independent private Chat work and return its durable handle before completion. No assignment completion is implied."}, func(c tool.Context, r bot.EmployeeWorkerStartRequest) (*bot.EmployeeWorkerControlReceipt, error) {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		s, e := service(c)
		if e != nil {
			return nil, e
		}
		return s.Start(c, r)
	})); err != nil {
		return nil, err
	}
	if err := seal(functiontool.New(functiontool.Config{Name: "employee_worker_observe", Description: "Read private worker state without provider polling. Use its sequence as the next command cursor."}, func(c tool.Context, r bot.EmployeeWorkerObserveRequest) (*bot.EmployeeWorkerSnapshot, error) {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		s, e := service(c)
		if e != nil {
			return nil, e
		}
		return s.Observe(c, r)
	})); err != nil {
		return nil, err
	}
	if err := seal(functiontool.New(functiontool.Config{Name: "employee_worker_steer", Description: "Queue a narrow correction for the same worker at a joined boundary. Accepted is not necessarily applied."}, func(c tool.Context, r bot.EmployeeWorkerSteerRequest) (*bot.EmployeeWorkerControlReceipt, error) {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		s, e := service(c)
		if e != nil {
			return nil, e
		}
		return s.Steer(c, r)
	})); err != nil {
		return nil, err
	}
	if err := seal(functiontool.New(functiontool.Config{Name: "employee_worker_stop", Description: "Request cancellation, join and settle private work before cleanup. Unknown effects remain fenced."}, func(c tool.Context, r bot.EmployeeWorkerStopRequest) (*bot.EmployeeWorkerControlReceipt, error) {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		s, e := service(c)
		if e != nil {
			return nil, e
		}
		return s.Stop(c, r)
	})); err != nil {
		return nil, err
	}
	if err := seal(functiontool.New(functiontool.Config{Name: "employee_worker_continue", Description: "Continue a joined worker with retained history and original authority. Never replay unknown effects."}, func(c tool.Context, r bot.EmployeeWorkerContinueRequest) (*bot.EmployeeWorkerControlReceipt, error) {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		s, e := service(c)
		if e != nil {
			return nil, e
		}
		return s.Continue(c, r)
	})); err != nil {
		return nil, err
	}
	if err := seal(functiontool.New(functiontool.Config{Name: "employee_worker_await", Description: "Wait on a meaningful runtime state change, boundary or terminal event without model polling."}, func(c tool.Context, r bot.EmployeeWorkerAwaitRequest) (*bot.EmployeeWorkerSnapshot, error) {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		s, e := service(c)
		if e != nil {
			return nil, e
		}
		return s.Await(c, r)
	})); err != nil {
		return nil, err
	}
	return out, nil
}

type workerInvocationToolContext struct {
	tool.Context
	invocation bot.EmployeeWorkerInvocation
}

func (c workerInvocationToolContext) Value(key any) any {
	return bot.WithEmployeeWorkerInvocation(c.Context, c.invocation).Value(key)
}

func employeeWorkerControlReturnMatchesCall(out map[string]any, callID string) bool {
	if r, ok := out["result"].(*bot.EmployeeWorkerControlReceipt); ok {
		return r != nil && r.Command.CommandID == callID
	}
	if command, ok := out["command"].(map[string]any); ok {
		return command["command_id"] == callID
	}
	// Observe/Await snapshots have no mutation receipt.
	return out["command"] == nil
}

func employeeWorkerControlServiceReturned(out map[string]any, err error) bool {
	if err != nil || out == nil {
		return false
	}
	valid := func(s bot.EmployeeWorkerSnapshot) bool {
		if s.WorkerID == "" || s.DispatchID == "" || s.Sequence < 1 {
			return false
		}
		switch s.Lifecycle {
		case store.BotWorkerQueued, store.BotWorkerRunning, store.BotWorkerParked, store.BotWorkerWaitingApproval, store.BotWorkerStopRequested, store.BotWorkerStopped, store.BotWorkerCompleted, store.BotWorkerFailed, store.BotWorkerFenced:
		default:
			return false
		}
		return s.Settlement == store.BotWorkerEffectsKnown || s.Settlement == store.BotWorkerEffectsUnsettled || s.Settlement == store.BotWorkerEffectsUnknown
	}
	switch r := out["result"].(type) {
	case *bot.EmployeeWorkerControlReceipt:
		return r != nil && r.Command.CommandID != "" && r.Command.Sequence > 0 && valid(r.Snapshot)
	case *bot.EmployeeWorkerSnapshot:
		return r != nil && valid(*r)
	}
	// functiontool projects plain structs to maps, but wraps artifact-bearing
	// ones. Decode only the exact sealed service projection, never a success flag.
	// A projected snapshot legitimately has a "result" field containing the
	// completed private result. Only a result-only map is functiontool's wrapper;
	// worker_id distinguishes the plain snapshot, still decoded strictly below.
	if _, wrapped := out["result"]; wrapped && out["worker_id"] == nil {
		return false
	}
	raw, marshalErr := json.Marshal(out)
	if marshalErr != nil || len(raw) > store.BotWorkerControlMaxEnvelopeBytes {
		return false
	}
	decode := func(dst any) bool {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		return d.Decode(dst) == nil && d.Decode(new(any)) == io.EOF
	}
	if _, receipt := out["command"]; receipt {
		var r bot.EmployeeWorkerControlReceipt
		if !decode(&r) {
			return false
		}
		digest, digestErr := hex.DecodeString(r.Command.RequestDigest)
		return digestErr == nil && len(digest) == 32 && r.Command.CommandID != "" && r.Command.ReceiptID != "" && len(r.Command.RequestDigest) == 64 && r.Command.Sequence > 0 && r.Command.Sequence <= r.Snapshot.Sequence && valid(r.Snapshot)
	}
	var s bot.EmployeeWorkerSnapshot
	return decode(&s) && valid(s)
}
