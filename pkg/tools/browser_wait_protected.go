package tools

import (
	"context"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/common"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"google.golang.org/adk/tool"
)

// protectedWaitCondition is private provenance: only a returned protected CDP
// evaluation (or a deadline between returned negative evaluations) may mint it.
// Transport/context deadlines never carry this proof.
type protectedWaitCondition struct{ cause error }

func (e *protectedWaitCondition) Error() string { return e.cause.Error() }
func (e *protectedWaitCondition) Unwrap() error { return e.cause }

type joinedProtectedWaitCondition struct{ cause error }

func (e *joinedProtectedWaitCondition) Error() string { return e.cause.Error() }
func (e *joinedProtectedWaitCondition) Unwrap() error { return e.cause }

// IsJoinedProtectedBrowserWaitCondition recognizes only received first-party
// protected results, not caller-supplied text or an arbitrary timeout.
func IsJoinedProtectedBrowserWaitCondition(err error) bool {
	var joined *joinedProtectedWaitCondition
	return errors.As(err, &joined) && !errors.Is(err, context.Canceled) && !errors.Is(err, common.ErrToolInvocationUnsettled)
}

func protectedBrowserWait(ctx tool.Context, pg *rod.Page, args BrowserWaitForArgs, timeout time.Duration) (BrowserWaitForResult, error) {
	start := time.Now()
	deadline := start.Add(timeout)
	predicates := []string{"true"}
	switch strings.ToLower(args.State) {
	case "":
	case "load", "domcontentloaded":
		predicates = append(predicates, `document.readyState === 'complete'`)
	case "networkidle":
		bounded := pg.Context(ctx).Timeout(timeout)
		bounded.WaitRequestIdle(500*time.Millisecond, nil, nil, nil)()
		if err := bounded.GetContext().Err(); err != nil {
			return BrowserWaitForResult{}, err
		}
	default:
		return BrowserWaitForResult{}, fmt.Errorf("unknown state %q", args.State)
	}
	if args.Text != "" {
		predicates = append(predicates, fmt.Sprintf(`document.body && document.body.innerText.includes(%q)`, args.Text))
	}
	if args.TextGone != "" {
		predicates = append(predicates, fmt.Sprintf(`!document.body || !document.body.innerText.includes(%q)`, args.TextGone))
	}
	if args.URL != "" {
		predicates = append(predicates, fmt.Sprintf(`window.location.href.includes(%q)`, args.URL))
	}
	if args.Selector != "" {
		predicates = append(predicates, fmt.Sprintf(`(() => { const e = document.querySelector(%q); return !!e && e.getBoundingClientRect().width > 0 && e.getBoundingClientRect().height > 0 && getComputedStyle(e).visibility !== 'hidden'; })()`, args.Selector))
	}
	if args.Expression != "" {
		predicates = append(predicates, args.Expression)
	}
	for i := range predicates {
		predicates[i] = "(" + predicates[i] + ")"
	}
	expression := "!!(" + strings.Join(predicates, " && ") + ")"
	observedNegative := false
	for {
		if err := ctx.Err(); err != nil {
			return BrowserWaitForResult{}, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if !observedNegative {
				return BrowserWaitForResult{}, context.DeadlineExceeded
			}
			return BrowserWaitForResult{}, &protectedWaitCondition{fmt.Errorf("protected browser condition unavailable: %w", context.DeadlineExceeded)}
		}
		// The Page is the same top-level page context used by Rod's RuntimeEvaluate
		// plumbing. Direct CDP is required: Rod EvalOptions lacks ThrowOnSideEffect.
		// Never retry without protection, await a promise, or use user gestures.
		callCtx, cancel := context.WithTimeout(ctx, remaining)
		res, err := (proto.RuntimeEvaluate{Expression: expression, ReturnByValue: true, ThrowOnSideEffect: true, Timeout: proto.RuntimeTimeDelta(min(remaining.Milliseconds(), 250))}).Call(pg.Context(callCtx))
		cancel()
		if err != nil {
			return BrowserWaitForResult{}, fmt.Errorf("protected browser evaluation failed: %w", err)
		}
		if res.ExceptionDetails != nil {
			rejected := fmt.Errorf("protected browser evaluation rejected: %w", &rod.EvalError{RuntimeExceptionDetails: res.ExceptionDetails})
			if exception := res.ExceptionDetails.Exception; exception != nil && exception.ClassName == "EvalError" && exception.Description == "EvalError: Possible side-effect in debug-evaluate" {
				return BrowserWaitForResult{}, &protectedWaitCondition{rejected}
			}
			return BrowserWaitForResult{}, rejected
		}
		if res.Result == nil || res.Result.Type != proto.RuntimeRemoteObjectTypeBoolean {
			return BrowserWaitForResult{}, fmt.Errorf("protected browser evaluation returned no boolean")
		}
		if res.Result.Value.Bool() {
			return BrowserWaitForResult{Success: true, ElapsedMs: int(time.Since(start).Milliseconds())}, nil
		}
		observedNegative = true
		timer := time.NewTimer(min(time.Until(deadline), 50*time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return BrowserWaitForResult{}, ctx.Err()
		case <-timer.C:
		}
	}
}
