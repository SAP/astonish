package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/sandbox"
	"iter"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	billable "github.com/SAP/astonish/pkg/provider/usage"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
)

// Dispatch settlement is delayed until the next persisted model boundary. The
// adapter installs bot.WithProgressDispatch and bot.WithProgressController before
// factory construction. Ordinary Chat and legacy Bot requests have neither hook.
// The shared dispatch capability owns lease/revision fencing and durable usage.
type botProgressBridge struct {
	mu      sync.Mutex
	active  int
	pending []func(context.Context) error
}

func (p *botProgressBridge) boundary(ctx context.Context) error {
	return p.drain(ctx, func(ctx context.Context) error {
		if d := bot.ProgressDispatchFromContext(ctx); d != nil {
			return d.Boundary(ctx)
		}
		return nil
	})
}

// drain settles persisted dispatches before exactly one authoritative boundary.
func (p *botProgressBridge) drain(ctx context.Context, boundary func(context.Context) error) (err error) {
	observe := entstore.ObserveBotExecutionStage(ctx, entstore.BotStageBookkeeping)
	defer func() { observe(err) }()
	defer func() {
		if err != nil {
			entstore.EndImmutableReadWindow(ctx)
		}
	}()
	ctx, end := entstore.WithBotContentReadOperationIfAbsent(ctx)
	defer end()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active != 0 {
		return bot.ErrProgressBoundaryUnsafe
	}
	for len(p.pending) != 0 {
		if err := p.pending[0](ctx); err != nil {
			return err
		}
		p.pending = p.pending[1:]
	}
	if boundary != nil {
		return boundary(ctx)
	}
	return nil
}

func (b *botFactoryBinding) beginProgress(ctx context.Context, kind store.BotProgressDispatchKind, operation any, usage store.BotUsage) (func(store.BotProgressDispatchOutcome, store.BotUsage, string), error) {
	if !bot.ProgressExecutionEnabled(b.req) {
		return func(store.BotProgressDispatchOutcome, store.BotUsage, string) {}, nil
	}
	d := bot.ProgressDispatchFromContext(b.owner)
	if d == nil || b.progress == nil {
		return nil, store.ErrBotUnsupported
	}
	raw, err := json.Marshal(operation)
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	b.progress.mu.Lock()
	b.progress.active++
	b.progress.mu.Unlock()
	receipt, err := d.Begin(ctx, kind, digest, usage)
	if err != nil || receipt == nil {
		b.progress.mu.Lock()
		b.progress.active--
		b.progress.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return nil, store.ErrBotInvalid
	}
	activity := func(active bool) {
		if hook := agent.BotWorkerBoundaryFromContext(b.owner); hook != nil && hook.Activity != nil {
			hook.Activity(ctx, kind, active)
		}
	}
	activity(true)
	return func(outcome store.BotProgressDispatchOutcome, actual store.BotUsage, evidence string) {
		b.progress.mu.Lock()
		b.progress.active--
		b.progress.pending = append(b.progress.pending, func(c context.Context) error { return d.Settle(c, receipt.DispatchID, outcome, actual, evidence) })
		b.progress.mu.Unlock()
		activity(false)
	}, nil
}

// All tools, including direct email and MCP branches, enter this wrapper after
// authorization and reservation. Calls remain joined on cancellation: returning
// early from a goroutine would permit evaluation while an effect is still live.
func (b *botFactoryBinding) progressTool(ctx botBoundToolContext, t botRunnableTool, args any, run func(tool.Context, any) (map[string]any, error)) (map[string]any, error) {
	if !bot.ProgressExecutionEnabled(b.req) {
		result, err := run(ctx, args)
		provenance := bot.ToolInvocationUnknown
		if replaced, ok := botComputeReplacedResult(t, err); ok {
			result, err, provenance = replaced, nil, bot.ToolInvocationComputeReplaced
		} else if botProgressReadOnly(ctx, t, args) {
			provenance = bot.ToolInvocationPinnedRead
		} else if botShellProcessExited(t, args, result, err) {
			provenance = bot.ToolInvocationExitedProcess
		}
		bot.RecordToolInvocationCompletion(ctx, ctx.FunctionCallID(), t.Name(), args, result, err, provenance)
		return result, err
	}
	finish, err := b.beginProgress(ctx, store.BotProgressDispatchTool, struct {
		Name string
		Args any
	}{t.Name(), args}, store.BotUsage{ToolCalls: 1, CostMicros: new(int64)})
	if err != nil {
		return nil, err
	}
	call, cancel := context.WithTimeout(ctx, time.Duration(b.req.Version.Budget.RuntimePolicy.ToolCallTimeoutSeconds)*time.Second)
	defer cancel()
	entstore.EndImmutableReadWindow(ctx)
	observe := entstore.ObserveBotExecutionStage(ctx, entstore.BotStageTool)
	result, callErr := run(preserveBotToolBinding(ctx, botProgressToolContext{Context: ctx, call: call}), args)
	computeReplaced := false
	if replaced, ok := botComputeReplacedResult(t, callErr); ok && call.Err() == nil {
		// The effect was confined to the Bot's own sandbox and files, which
		// remain inspectable on the replacement compute. Settle the dispatch and
		// return feedback the agent can act on instead of fencing the run.
		result, callErr, computeReplaced = replaced, nil, true
	}
	observe(errors.Join(callErr, call.Err()))
	if ctx.Err() == nil && callErr == nil {
		entstore.BeginImmutableReadWindow(ctx)
	}
	callErr = errors.Join(callErr, call.Err())
	outcome := store.BotProgressDispatchUncertain
	pinnedRead := botProgressPinnedRead(t, args)
	if botProgressReadOnly(ctx, t, args) {
		outcome = store.BotProgressDispatchSettled
	}
	evidence := ""
	if outcome == store.BotProgressDispatchSettled {
		// Pinned implementation or the trusted classifier proves this dispatch
		// is a read, even if no content receipt was produced (for example a
		// controlled search adapter). This is not evidence of successful facts.
		evidence = "trusted-read-dispatch:" + ctx.FunctionCallID()
	}
	// A completed failed invocation is recoverable only with typed read provenance.
	provenance := bot.ToolInvocationUnknown
	if computeReplaced {
		provenance = bot.ToolInvocationComputeReplaced
	} else if outcome == store.BotProgressDispatchSettled {
		provenance = bot.ToolInvocationPinnedRead
	} else if botShellProcessExited(t, args, result, callErr) {
		// A one-shot sandbox shell whose process exited (or was killed at its
		// timeout) is joined; the agent sees the exit status and output and
		// must diagnose, fix and run again. Effects remain unverified.
		provenance = bot.ToolInvocationExitedProcess
	}
	invocationCompleted := bot.RecordToolInvocationCompletion(ctx, ctx.FunctionCallID(), t.Name(), args, result, callErr, provenance)
	if invocationCompleted {
		outcome = store.BotProgressDispatchSettled
		evidence = "tool invocation joined and returned; external effects not independently verified:" + ctx.FunctionCallID()
		if !bot.ToolInvocationSucceeded(result, callErr) {
			evidence = "tool invocation joined and returned a failure; external effects not independently verified:" + ctx.FunctionCallID()
		}
	}
	// Only an out-of-band exact trusted receipt can prove a write settled. Do
	// not infer nonexecution from an error or a response's status/success fields.
	if receipt, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID()); ok {
		bot.RecordToolOutcome(ctx, ctx.FunctionCallID(), receipt)
		// A pinned built-in read (botProgressPinnedRead, e.g. web_fetch) has no
		// effect to verify: a receipt that only records a failed source access
		// (a transport error) is not verified but leaves the read settled.
		// Classifier-read tools may persist state, so they keep the strict rule.
		// A conflicting receipt or an explicitly unresolved effect is uncertain.
		if invocationCompleted && (receipt.ReceiptConflict || len(receipt.Unverified) != 0 || !receipt.Verified && !pinnedRead) {
			outcome = store.BotProgressDispatchUncertain
			evidence = ""
		}
		if receipt.NonexecutionFor(ctx, ctx.FunctionCallID(), t.Name(), args) {
			outcome = store.BotProgressDispatchNotExecuted
			evidence = "tool-receipt:" + ctx.FunctionCallID()
		} else if receipt.Nonexecution == nil && !receipt.ReceiptConflict && receipt.Verified && len(receipt.Unverified) == 0 {
			outcome = store.BotProgressDispatchSettled
			evidence = "tool-receipt:" + ctx.FunctionCallID()
		}
	}
	finish(outcome, store.BotUsage{CostMicros: new(int64)}, evidence)
	return result, callErr
}

// botProgressReadOnly uses only trusted concrete/classifier provenance. The same
// proof is required for legacy and progress-enabled receipt consumers.
func botProgressReadOnly(ctx context.Context, t botRunnableTool, args any) bool {
	if botProgressPinnedRead(t, args) {
		return true
	}
	classifier := agent.BotPolicyRuntimeFromContext(ctx).Classifier
	if classifier == nil {
		return false
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return false
	}
	action, err := classifier.DescribeAction(ctx, t.Name(), raw)
	if err != nil || !action.ConstraintsVerified || action.Effect != execution.EffectRead {
		return false
	}
	expected := execution.ActionDescriptor{Tool: t.Name(), Effect: execution.EffectUnknown, Arguments: raw}
	actual := execution.ActionDescriptor{Tool: action.Tool, Effect: execution.EffectUnknown, Arguments: action.Arguments}
	want, e1 := expected.Digest()
	got, e2 := actual.Digest()
	return e1 == nil && e2 == nil && want == got
}

// Only pinned built-in implementations qualify; an MCP name or annotation is
// never proof of read semantics. A failed read settles an operation, not evidence
// that the requested source was retrieved.
func botProgressPinnedRead(t botRunnableTool, args any) bool {
	switch concrete := t.(type) {
	case *botKnowledgeRecallTool:
		return true
	case *botSkillLookupTool:
		return true
	case *botWorkflowTool:
		// The factory-pinned generic question handler has no external effect.
		// Interactive caller-ceiling dispatch intentionally has no autonomous
		// classifier; never infer this from a remote tool's name or result.
		return concrete.kind == botWorkflowSlides && concrete.Name() == "ask_user"
	case *botConfinedFileTool:
		// Only the concrete retained-Home read adapters qualify; confined writes
		// still require their independent readback receipt to settle.
		return t.Name() == "read_file" || t.Name() == "find_files" || t.Name() == "file_tree"
	case *sandbox.NodeTool, *botSandboxTool:
	default:
		return false
	}
	switch t.Name() {
	case "read_file", "find_files", "grep_search", "file_tree", "web_fetch":
		return true
	case "http_request":
		raw, err := json.Marshal(args)
		if err != nil {
			return false
		}
		var values struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(raw, &values) != nil {
			return false
		}
		method := strings.ToUpper(values.Method)
		return method == "" || method == "GET" || method == "HEAD"
	}
	return false
}

// botComputeRestartedMessage is the feedback the agent receives when its
// sandbox compute was lost during a call and replaced.
const botComputeRestartedMessage = "The compute environment was restarted; /workspace and installed packages are preserved. This command did not finish and may have partly run - check its outputs before re-running it."

// botComputeReplacedResult converts the in-process typed replacement error of a
// trusted sandbox tool into agent feedback. Result JSON can never mint it.
func botComputeReplacedResult(t botRunnableTool, err error) (map[string]any, bool) {
	if err == nil || !errors.Is(err, sandbox.ErrComputeReplaced) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, false
	}
	switch t.(type) {
	case *botSandboxTool, *sandbox.NodeTool, *botHTTPTool:
	default:
		return nil, false
	}
	result := map[string]any{"compute_restarted": true, "completed": false, "success": false, "message": botComputeRestartedMessage}
	var replaced *sandbox.ComputeReplacedError
	if errors.As(err, &replaced) {
		result["cause"] = string(replaced.Cause)
	}
	return result, true
}

// botShellProcessExited proves only that the trusted sandbox shell transport
// joined a one-shot process: an observed exit code, or a timeout kill. Background
// sessions, interactive waits, transport errors and remote tools never qualify.
func botShellProcessExited(t botRunnableTool, args any, result map[string]any, err error) bool {
	if err != nil || result == nil || t.Name() != "shell_command" {
		return false
	}
	switch t.(type) {
	case *botSandboxTool, *sandbox.NodeTool:
	default:
		return false
	}
	raw, e := json.Marshal(args)
	if e != nil {
		return false
	}
	var values struct {
		Background bool `json:"background"`
	}
	if json.Unmarshal(raw, &values) != nil || values.Background {
		return false
	}
	if waiting, _ := result["waiting_for_input"].(bool); waiting {
		return false
	}
	if _, ok := result["stdout"].(string); !ok {
		return false
	}
	if timedOut, _ := result["timed_out"].(bool); timedOut {
		return true
	}
	code, ok := result["exit_code"].(float64)
	if !ok {
		switch v := result["exit_code"].(type) {
		case int:
			code, ok = float64(v), true
		case json.Number:
			f, e := v.Float64()
			code, ok = f, e == nil
		}
	}
	return ok && code == float64(int(code))
}

type botProgressToolContext struct {
	tool.Context
	call context.Context
}

func (c botProgressToolContext) Deadline() (time.Time, bool) { return c.call.Deadline() }
func (c botProgressToolContext) Done() <-chan struct{}       { return c.call.Done() }
func (c botProgressToolContext) Err() error                  { return c.call.Err() }

type botProgressLLM struct {
	model.LLM
	binding *botFactoryBinding
}

func (l *botProgressLLM) SupportsModelPreflight() bool {
	next, ok := l.LLM.(interface{ SupportsModelPreflight() bool })
	return ok && next.SupportsModelPreflight()
}

func (l *botProgressLLM) EstimateInputTokens(ctx context.Context, request *model.LLMRequest) (int64, error) {
	return provider.EstimateModelInput(ctx, l.LLM, request)
}

func (l *botProgressLLM) GenerateContent(ctx context.Context, request *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if l.binding.req.Version.Budget.RuntimePolicy.EffectiveMode() != execution.BotRuntimeModeProgressV1 {
			for r, e := range l.LLM.GenerateContent(ctx, request, stream) {
				if !yield(r, e) {
					return
				}
			}
			return
		}
		finish, err := l.binding.beginProgress(ctx, store.BotProgressDispatchModel, request.Contents, store.BotUsage{CostMicros: new(int64)})
		if err != nil {
			yield(nil, err)
			return
		}
		call := provider.WithGenerationHealthCheck(ctx, l.binding.checkDuringGeneration)
		if policy := l.binding.req.Version.Budget.RuntimePolicy; policy.GenerationHealth == nil {
			var cancel context.CancelFunc
			call, cancel = context.WithTimeout(call, time.Duration(policy.ModelCallTimeoutSeconds)*time.Second)
			defer cancel()
		}
		var usage store.BotUsage
		failed := false
		joined := false
		call = billable.ObserveSettlement(call, func(s billable.Settlement) {
			usage.InputTokens = s.Usage.InputTokens
			usage.OutputTokens = s.Usage.OutputTokens
			usage.CostMicros = s.Usage.CostMicros
		})
		defer func() {
			// Inner accounting publishes the authoritative settlement, even unknown
			// cost. Do not reconstruct provenance or invoke its tariff a second time.
			finish(store.BotProgressDispatchSettled, usage, "")
			if call.Err() == nil && !failed && joined {
				entstore.BeginImmutableReadWindow(ctx)
			} else {
				entstore.EndImmutableReadWindow(ctx)
			}
		}()
		for r, e := range l.LLM.GenerateContent(call, request, stream) {
			failed = failed || e != nil || r != nil && (r.ErrorCode != "" || r.Interrupted)
			if r != nil && r.UsageMetadata != nil {
				input, output := bot.ModelUsageTokens(r.UsageMetadata)
				// Usage snapshots are cumulative, including repeated trailers.
				usage.InputTokens = max(usage.InputTokens, input)
				usage.OutputTokens = max(usage.OutputTokens, output)
			}
			// A consumer may drain a failed generation to observe BudgetLLM's
			// trailing settlement error before authorizing a bounded correction.
			if !yield(r, e) {
				return
			}
		}
		joined = true
		if call.Err() != nil {
			yield(nil, call.Err())
		}
	}
}
