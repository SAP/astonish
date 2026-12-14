package agent

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/execution"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
)

// botEmployeeChatTool is internal orchestration, not an executable-action grant.
// Only trusted composition may seal its local functiontool and live owner binding.
type botEmployeeChatTool struct {
	proposalCaptureRunnable
	bind            func(tool.Context) (tool.Context, error)
	workerControl   bool
	workerArguments func(any) error
	inspection      bool
	// selfFiles: the trusted adapter records its own file observations.
	selfFiles bool
}

// BotEmployeeArtifactInspectionReceipt is a local byte-read receipt, not a quality verdict.
type BotEmployeeArtifactInspectionReceipt struct {
	ArtifactID string `json:"artifact_id"`
	RunID      string `json:"run_id"`
	HomeID     string `json:"home_id"`
	MediaType  string `json:"media_type"`
	SHA256     string `json:"sha256"`
	SizeBytes  int64  `json:"size_bytes"`
	Status     string `json:"status"`
	Text       string `json:"text,omitempty"`
	Offset     int    `json:"offset,omitempty"`
	NextOffset int    `json:"next_offset,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Limitation string `json:"limitation,omitempty"`
}

// botEmployeeArtifactInspectionTool is a distinct sealed native capability.
type botEmployeeArtifactInspectionTool struct{ botEmployeeChatTool }

// botSelfFilesTool is the Employee's sealed capability to maintain its own
// IDENTITY.md, MEMORY.md notes and saved references. It grants no other file
// access; the trusted adapter enforces the exact path allowlist and CAS fence.
type botSelfFilesTool struct{ botEmployeeChatTool }

// NewBotSelfFilesTool requires the original live owner binding.
func NewBotSelfFilesTool(t tool.Tool, bind func(tool.Context) (tool.Context, error)) (tool.Tool, error) {
	r, ok := t.(proposalCaptureRunnable)
	if !ok || bind == nil || t.Name() != "bot_self_update" {
		return nil, fmt.Errorf("invalid Bot self-file capability")
	}
	return &botSelfFilesTool{botEmployeeChatTool{proposalCaptureRunnable: r, bind: bind, selfFiles: true}}, nil
}

func (t *botSelfFilesTool) ProcessRequest(ctx tool.Context, req *model.LLMRequest) error {
	if err := t.proposalCaptureRunnable.ProcessRequest(ctx, req); err != nil {
		return err
	}
	if req != nil && req.Tools != nil {
		req.Tools[t.Name()] = t
	}
	return nil
}

// NewBotEmployeeArtifactInspectionTool requires the original live owner binding.
func NewBotEmployeeArtifactInspectionTool(t tool.Tool, bind func(tool.Context) (tool.Context, error)) (tool.Tool, error) {
	r, ok := t.(proposalCaptureRunnable)
	if !ok || bind == nil || t.Name() != "employee_artifact_inspect" {
		return nil, fmt.Errorf("invalid Bot Employee artifact inspection capability")
	}
	return &botEmployeeArtifactInspectionTool{botEmployeeChatTool{proposalCaptureRunnable: r, bind: bind, inspection: true}}, nil
}

func (t *botEmployeeArtifactInspectionTool) ProcessRequest(ctx tool.Context, req *model.LLMRequest) error {
	if err := t.proposalCaptureRunnable.ProcessRequest(ctx, req); err != nil {
		return err
	}
	if req != nil && req.Tools != nil {
		req.Tools[t.Name()] = t
	}
	return nil
}

// NewBotEmployeeChatTool seals the exact local Employee service adapter. bind must
// reject worker/control/title modes and check live owner, lease, revocation,
// capability, deadline, isolation and the original shared budget on every call.
func NewBotEmployeeChatTool(t tool.Tool, bind func(tool.Context) (tool.Context, error)) (tool.Tool, error) {
	r, ok := t.(proposalCaptureRunnable)
	if !ok || bind == nil || t.Name() != "employee_chat" {
		return nil, fmt.Errorf("invalid Bot Employee Chat capability")
	}
	return &botEmployeeChatTool{proposalCaptureRunnable: r, bind: bind}, nil
}

func (t *botEmployeeChatTool) Run(ctx tool.Context, args any) (map[string]any, error) {
	if ctx == nil {
		return nil, botPolicyDenied("Employee Chat requires live invocation")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id, ok := execution.BotRunIdentityFromContext(ctx)
	_, interactive := execution.BotTurnAuthorizerFromContext(ctx)
	if !ok || (execution.RunPolicyFromContext(ctx) == nil && !interactive) || (interactive && execution.RunPolicyFromContext(ctx) != nil) {
		return nil, botPolicyDenied("Employee Chat requires scoped Bot authority")
	}
	input, ok := args.(map[string]any)
	// Control argument feedback must not bypass the live owner/lease binding.
	if !t.workerControl {
		if !ok {
			return nil, botPolicyDenied("Employee Chat requires structured arguments")
		}
		if err := common.ValidateToolArguments(t, input); err != nil {
			return nil, err
		}
	}
	bound, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	if bound == nil {
		return nil, botPolicyDenied("Employee Chat binding unavailable")
	}
	if err := bound.Err(); err != nil {
		return nil, err
	}
	boundID, ok := execution.BotRunIdentityFromContext(bound)
	serviceAvailable := bot.EmployeeChatServiceFromContext(bound) != nil
	if t.workerControl {
		serviceAvailable = bot.EmployeeWorkerControlServiceFromContext(bound) != nil
	}
	if !ok || !reflect.DeepEqual(id, boundID) || ctx.SessionID() != bound.SessionID() || ctx.FunctionCallID() != bound.FunctionCallID() || !serviceAvailable {
		return nil, botPolicyDenied("Employee Chat binding mismatch")
	}
	if t.workerControl {
		if err := t.workerArguments(args); err != nil {
			if hook := BotWorkerBoundaryFromContext(bound); hook != nil && !hook.WorkerOnly {
				hook.ControlOnly = true
			}
			bot.RecordToolOutcome(bound, ctx.FunctionCallID(), bot.NewToolNonexecutionOutcome(bound, ctx.FunctionCallID(), t.Name(), args, bot.ToolFeedbackCorrectCall))
			return nil, &bot.ToolArgumentError{Cause: err}
		}
	}
	out, err := t.proposalCaptureRunnable.Run(bound, args)
	if t.selfFiles {
		// The trusted self-file adapter records exact file observations itself.
		return out, err
	}
	var argumentErr *bot.ToolArgumentError
	if t.workerControl && errors.As(err, &argumentErr) {
		// Only the pinned request Validate boundary mints this typed error.
		// Service, lease, authorization and execution failures remain untouched.
		if hook := BotWorkerBoundaryFromContext(bound); hook != nil && !hook.WorkerOnly {
			hook.ControlOnly = true
		}
		bot.RecordToolOutcome(bound, ctx.FunctionCallID(), bot.NewToolNonexecutionOutcome(bound, ctx.FunctionCallID(), t.Name(), args, bot.ToolFeedbackCorrectCall))
		return out, err
	}
	// Attest only that the internal service returned, never that worker prose is
	// true or an external effect succeeded. Worker outcomes are aggregated separately.
	returned := employeeChatServiceReturned(out, err)
	if t.workerControl {
		returned = employeeWorkerControlServiceReturned(out, err) && employeeWorkerControlReturnMatchesCall(out, ctx.FunctionCallID())
	}
	if t.inspection {
		returned = employeeArtifactInspectionReturned(out, err, boundID, input)
	}
	if returned {
		if actor, parseErr := uuid.Parse(boundID.ActorID); parseErr == nil {
			summary := "Private Employee Chat service returned; no external action attested"
			source := "bot-employee-chat://" + boundID.RunID.String() + "/" + url.PathEscape(ctx.FunctionCallID())
			if t.inspection {
				summary = "Immutable artifact inspection returned; no quality or external effect certified"
				source = "bot-artifact-inspection://" + boundID.RunID.String() + "/" + url.PathEscape(ctx.FunctionCallID())
			}
			bot.RecordToolOutcome(bound, ctx.FunctionCallID(), bot.ToolOutcome{Verified: true, Unchanged: []store.BotEvidence{{Kind: store.BotEvidenceObservation, Summary: summary, Source: source, ObservedAt: time.Now().UTC(), ActorID: actor}}})
		}
	}
	return out, err
}

// employeeChatServiceReturned validates the typed local service result projected
// by functiontool. A failed/cancelled worker still returned a definite service
// response; this is not ToolResultSucceeded and never certifies worker effects.
func employeeChatServiceReturned(out map[string]any, err error) bool {
	if err != nil || out == nil {
		return false
	}
	if result, wrapped := out["result"]; wrapped {
		// functiontool wraps structs containing artifact slices instead of projecting
		// their fields directly. This is the sealed local service result only.
		typed, ok := result.(*bot.EmployeeChatResult)
		if !ok || typed == nil {
			return false
		}
		out = map[string]any{"worker_id": typed.WorkerID, "status": string(typed.Status)}
	}
	workerID, ok := out["worker_id"].(string)
	if !ok {
		return false
	}
	worker, err := uuid.Parse(workerID)
	if err != nil || worker == uuid.Nil {
		return false
	}
	status, ok := out["status"].(string)
	if !ok {
		return false
	}
	switch bot.EmployeeChatStatus(status) {
	case bot.EmployeeChatCompleted, bot.EmployeeChatPartial, bot.EmployeeChatNeedsInput, bot.EmployeeChatFailed, bot.EmployeeChatCancelled:
		return true
	default:
		return false
	}
}

func employeeArtifactInspectionReturned(out map[string]any, err error, id execution.BotRunIdentity, input map[string]any) bool {
	if err != nil || out == nil {
		return false
	}
	var receipt *BotEmployeeArtifactInspectionReceipt
	if result, wrapped := out["result"]; wrapped {
		receipt, _ = result.(*BotEmployeeArtifactInspectionReceipt)
	} else {
		// functiontool projects this scalar-only local receipt into its declared fields.
		raw, marshalErr := json.Marshal(out)
		if marshalErr != nil {
			return false
		}
		receipt = &BotEmployeeArtifactInspectionReceipt{}
		if json.Unmarshal(raw, receipt) != nil {
			return false
		}
	}
	if receipt == nil || receipt.ArtifactID != input["artifact_id"] || receipt.RunID != id.RunID.String() || receipt.SizeBytes < 0 || receipt.MediaType == "" {
		return false
	}
	artifact, artifactErr := uuid.Parse(receipt.ArtifactID)
	home, homeErr := uuid.Parse(receipt.HomeID)
	digest, digestErr := hex.DecodeString(receipt.SHA256)
	if artifactErr != nil || artifact == uuid.Nil || homeErr != nil || home == uuid.Nil || digestErr != nil || len(digest) != 32 {
		return false
	}
	switch receipt.Status {
	case "text_read":
		return receipt.Offset >= 0 && receipt.NextOffset >= 0
	case "image_queued":
		return receipt.Width > 0 && receipt.Height > 0
	case "unverified":
		return receipt.Limitation != ""
	default:
		return false
	}
}

func (t *botEmployeeChatTool) ProcessRequest(ctx tool.Context, req *model.LLMRequest) error {
	if err := t.proposalCaptureRunnable.ProcessRequest(ctx, req); err != nil {
		return err
	}
	if req != nil && req.Tools != nil {
		req.Tools[t.Name()] = t
	}
	return nil
}
