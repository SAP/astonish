package tools

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/common"
	"google.golang.org/adk/tool"
)

// ensureBrowserSessionAndContext sets up the browser Manager with the current
// session ID and request context. This should be called at the start of every
// browser tool to ensure the Manager can provision sandboxes with the correct
// overlay layer chain.
func ensureBrowserSessionAndContext(mgr *browser.Manager, ctx tool.Context) {
	if mgr == nil || ctx == nil {
		return
	}
	mgr.EnsureSessionID(ctx.SessionID())
	// ADK's tool.Context embeds context.Context, so this assertion always
	// succeeds in production. The ok-guard is belt-and-suspenders for any
	// future context type that doesn't embed context.Context.
	if reqCtx, ok := any(ctx).(context.Context); ok {
		mgr.SetRequestContext(reqCtx)
	}
}

// recordBrowserGuardRejection attests that the navigation guard refused the
// exact invocation before any browser operation started. Bot progress then
// settles the call as not executed instead of uncertain, so a blocked URL is
// ordinary tool feedback rather than a run-stopping unsettled dispatch.
func recordBrowserGuardRejection(ctx tool.Context, name string, args any) {
	if ctx == nil || !bot.ToolOutcomesEnabled(ctx) || ctx.FunctionCallID() == "" {
		return
	}
	bot.RecordToolOutcome(ctx, ctx.FunctionCallID(), bot.NewToolNonexecutionOutcome(ctx, ctx.FunctionCallID(), name, args, bot.ToolFeedbackCorrectCall))
}

// browserToolTimeout is the maximum time any single browser tool call can take.
// It exceeds the Kubernetes sandbox readiness window plus browser startup so a
// browser-first turn waits for provisioning instead of timing out while the pod
// continues starting. Individual operations retain their shorter timeouts.
const browserToolTimeout = 4 * time.Minute

// safeBrowserFunc wraps a browser tool handler with panic recovery and a
// per-tool timeout. This prevents two critical issues:
//
//  1. Panic in a tool goroutine: The ADK dispatches parallel tool calls in
//     goroutines with sync.WaitGroup. If a goroutine panics, wg.Done() never
//     fires and wg.Wait() blocks forever, hanging the entire sub-agent.
//
//  2. Indefinite blocking: If a browser tool blocks forever (dead CDP connection,
//     unresponsive page), the only backstop is the 10-minute task timeout. The
//     per-tool timeout ensures individual operations fail fast.
//
// Usage: wrap the handler function before passing to functiontool.New:
//
//	functiontool.New(cfg, safeBrowserFunc(BrowserNavigate(mgr, guard)))
func safeBrowserFunc[TArgs, TResults any](fn func(tool.Context, TArgs) (TResults, error)) func(tool.Context, TArgs) (TResults, error) {
	return safeBrowserFuncWithTimeout(fn, browserToolTimeout)
}

func safeBrowserFuncWithTimeout[TArgs, TResults any](fn func(tool.Context, TArgs) (TResults, error), timeout time.Duration) func(tool.Context, TArgs) (TResults, error) {
	return func(ctx tool.Context, args TArgs) (result TResults, err error) {
		type outcome struct {
			result TResults
			err    error
		}

		ch := make(chan outcome, 1)

		go func() {
			// Panic recovery: convert panics to errors so the goroutine
			// completes normally and wg.Done() executes in the ADK.
			defer func() {
				if r := recover(); r != nil {
					stack := string(debug.Stack())
					ch <- outcome{err: fmt.Errorf("browser tool panic: %v\n%s", r, stack)}
				}
			}()

			res, fnErr := fn(ctx, args)
			ch <- outcome{result: res, err: fnErr}
		}()

		select {
		case out := <-ch:
			var condition *browserConditionTimeout
			if errors.As(out.err, &condition) && errors.Is(out.err, context.DeadlineExceeded) && !errors.Is(out.err, context.Canceled) && !errors.Is(out.err, common.ErrToolInvocationUnsettled) {
				out.err = &joinedBrowserWaitTimeout{cause: out.err}
			}
			var protected *protectedWaitCondition
			if errors.As(out.err, &protected) && !errors.Is(out.err, context.Canceled) && !errors.Is(out.err, common.ErrToolInvocationUnsettled) {
				out.err = &joinedProtectedWaitCondition{cause: out.err}
			}
			return out.result, out.err
		case <-time.After(timeout):
			var zero TResults
			return zero, fmt.Errorf("browser tool timed out after %s: %w: %w", timeout, common.ErrToolInvocationUnsettled, context.DeadlineExceeded)
		}
	}
}

// browserConditionTimeout is minted only by BrowserWaitFor after a page condition
// operation returns. Startup deadlines do not carry this provenance.
type browserConditionTimeout struct{ cause error }

func (e *browserConditionTimeout) Error() string { return e.cause.Error() }
func (e *browserConditionTimeout) Unwrap() error { return e.cause }

func browserWaitConditionError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return &browserConditionTimeout{cause: err}
	}
	return err
}

// joinedBrowserWaitTimeout can only be minted after safeBrowserFunc receives the
// built-in condition handler's result. Neither error text nor a deadline suffices.
type joinedBrowserWaitTimeout struct{ cause error }

func (e *joinedBrowserWaitTimeout) Error() string { return e.cause.Error() }
func (e *joinedBrowserWaitTimeout) Unwrap() error { return e.cause }

// IsJoinedBrowserWaitTimeout recognizes sealed first-party joined provenance.
// It says nothing about whether the requested expression is read-only.
func IsJoinedBrowserWaitTimeout(err error) bool {
	var joined *joinedBrowserWaitTimeout
	return errors.As(err, &joined) && errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) && !errors.Is(err, common.ErrToolInvocationUnsettled)
}
