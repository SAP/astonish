package agent

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"testing"
)

func TestBotEmployeeWorkerControlArgumentRecovery(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
	}{
		{"employee_worker_start", map[string]any{"message": " "}},
		{"employee_worker_observe", map[string]any{"worker_id": "", "expected_sequence": 0}},
		{"employee_worker_steer", map[string]any{"worker_id": "worker", "expected_sequence": 0, "message": " "}},
		{"employee_worker_stop", map[string]any{"worker_id": "worker", "expected_sequence": -1}},
		{"employee_worker_continue", map[string]any{"worker_id": "worker", "expected_sequence": 0, "message": " "}},
		{"employee_worker_await", map[string]any{"worker_id": "worker", "expected_sequence": 0, "condition": "terminal", "wait_millis": 120000}},
		{"employee_worker_start", map[string]any{"message": 42}},
		{"employee_worker_steer", map[string]any{"worker_id": "worker", "expected_sequence": "wrong", "message": "correct"}},
		{"employee_worker_continue", map[string]any{"worker_id": "worker", "expected_sequence": 0}},
		{"employee_worker_await", map[string]any{"worker_id": "worker", "expected_sequence": 0, "condition": "terminal", "wait_millis": "wrong"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := botPolicyContext(t, botBoundaryContext(t), nil, nil)
			base, _ = bot.WithToolOutcomes(base)
			p := &workerControlProbe{}
			hook := &BotWorkerBoundary{}
			base = WithBotWorkerBoundary(base, hook)
			base = bot.WithEmployeeWorkerControlService(base, p)
			ctx := employeeChatReceiptContext{Context: &contextToolContext{minimalReadonlyContext{Context: base}}, id: "invalid-call"}
			var bindErr error
			bindings := 0
			ts, err := NewBotEmployeeWorkerControlTools(&bot.RunRequest{}, func(c tool.Context) (tool.Context, error) { bindings++; return c, bindErr })
			if err != nil {
				t.Fatal(err)
			}
			for _, sealed := range ts {
				if sealed.Name() != tc.name {
					continue
				}
				_, err := sealed.(proposalCaptureRunnable).Run(ctx, tc.args)
				var argumentErr *bot.ToolArgumentError
				if !errors.As(err, &argumentErr) || p.calls != 0 || bindings != 1 {
					t.Fatalf("not bound corrective rejection: err=%v calls=%d bindings=%d", err, p.calls, bindings)
				}
				if !hook.ControlOnly {
					t.Fatal("corrective boundary did not preserve live-worker control lane")
				}
				outcome, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID())
				if !ok || !outcome.NonexecutionFor(ctx, ctx.FunctionCallID(), tc.name, tc.args) || outcome.Nonexecution.Disposition != bot.ToolFeedbackCorrectCall {
					t.Fatalf("missing exact nonexecution: %+v", outcome)
				}
				if outcome.NonexecutionFor(ctx, "foreign-call", tc.name, tc.args) || outcome.NonexecutionFor(ctx, ctx.FunctionCallID(), tc.name, map[string]any{}) {
					t.Fatal("nonexecution receipt transferable")
				}
				for _, failure := range []error{store.ErrBotForbidden, store.ErrBotConflict, context.Canceled} {
					bindErr = failure
					_, err = sealed.(proposalCaptureRunnable).Run(ctx, tc.args)
					if !errors.Is(err, failure) || errors.As(err, &argumentErr) {
						t.Fatalf("binding failure normalized: %v", err)
					}
					if _, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID()); ok {
						t.Fatal("authority rejection minted corrective receipt")
					}
				}
				detached := employeeChatReceiptContext{Context: &contextToolContext{minimalReadonlyContext{Context: context.Background()}}, id: "detached"}
				_, err = sealed.(proposalCaptureRunnable).Run(detached, tc.args)
				if err == nil || errors.As(err, &argumentErr) {
					t.Fatalf("detached invocation normalized: %v", err)
				}
			}
		})
	}
}
