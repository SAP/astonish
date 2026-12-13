package agent

import (
	"context"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
)

// BotWorkerBoundary is invocation-owned cooperative control. Boundary runs only
// after preparation is released and joined dispatches can be settled. It may
// update the next request with accepted steering. PermitTool must recheck the
// workspace lane immediately before policy/credential callbacks, never execute it.
type BotWorkerBoundary struct {
	// WorkerOnly suppresses the owner's semantic progress evaluator in private
	// execution. Parent orchestration still evaluates after its control boundary.
	WorkerOnly bool
	// ControlOnly allows owner intervention without a semantic checkpoint.
	ControlOnly bool
	// DispatchOwner identifies the service-owned private worker holding a receipt.
	DispatchOwner string
	Boundary      func(context.Context, *model.LLMRequest) error
	PermitTool    func(context.Context) error
	// Drain settles joined usage without invoking the Employee's semantic evaluator.
	Drain func(context.Context) error
	// Activity reports joined dispatch bookkeeping, not productive evidence.
	Activity func(context.Context, store.BotProgressDispatchKind, bool)
}
type botWorkerBoundaryKey struct{}

func WithBotWorkerBoundary(ctx context.Context, boundary *BotWorkerBoundary) context.Context {
	return context.WithValue(ctx, botWorkerBoundaryKey{}, boundary)
}
func BotWorkerBoundaryFromContext(ctx context.Context) *BotWorkerBoundary {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(botWorkerBoundaryKey{}).(*BotWorkerBoundary)
	return b
}
func WithBotWorkerBoundaryFromContext(dst, src context.Context) context.Context {
	if b := BotWorkerBoundaryFromContext(src); b != nil {
		return WithBotWorkerBoundary(dst, b)
	}
	return dst
}
func runBotWorkerBoundary(ctx context.Context, req *model.LLMRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b := BotWorkerBoundaryFromContext(ctx); b != nil {
		if b.Drain != nil {
			if err := b.Drain(ctx); err != nil {
				return err
			}
		}
		if b.Boundary != nil {
			return b.Boundary(ctx, req)
		}
	}
	return nil
}
func permitBotWorkerTool(ctx context.Context, called tool.Tool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Sealed Employee orchestration controls the worker holding the effect lane.
	// Waiting for that same lane would deadlock Stop/Await/Observe. The exact
	// trusted adapter still checks live authority in Run; names grant nothing.
	switch concrete := called.(type) {
	case *botEmployeeChatTool:
		if b := BotWorkerBoundaryFromContext(ctx); b != nil && b.ControlOnly {
			if !concrete.workerControl {
				return bot.ErrProgressBoundaryUnsafe
			}
			switch concrete.Name() {
			case "employee_worker_observe", "employee_worker_await", "employee_worker_steer", "employee_worker_stop":
				return nil
			default:
				return bot.ErrProgressBoundaryUnsafe
			}
		}
		return nil
	case *botEmployeeArtifactInspectionTool, *botSelfFilesTool:
		if b := BotWorkerBoundaryFromContext(ctx); b != nil && b.ControlOnly {
			return bot.ErrProgressBoundaryUnsafe
		}
		return nil
	}
	if b := BotWorkerBoundaryFromContext(ctx); b != nil && b.PermitTool != nil {
		return b.PermitTool(ctx)
	}
	return nil
}
