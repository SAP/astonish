package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/store"
	"golang.org/x/net/websocket"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/adk/tool/toolconfirmation"
)

type browserWaitReceiptContext struct{ botFactoryToolContext }

func (browserWaitReceiptContext) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }
func (browserWaitReceiptContext) SessionID() string                                    { return "wait-session" }
func (browserWaitReceiptContext) FunctionCallID() string                               { return "wait-call" }

func TestBotBrowserWaitJoinedReceipt(t *testing.T) {
	for _, mode := range []string{"unknown-deadline", "nil-context", "joined-condition", "captured-main", "captured-ready", "captured-text", "expression", "assignment", "callback-effect", "callback-throw", "outer-timeout", "canceled", "missing-identity", "non-bot-expression", "success"} {
		t.Run(mode, func(t *testing.T) {
			base := context.Background()
			if mode != "missing-identity" && mode != "non-bot-expression" {
				base = execution.WithBotRunIdentity(base, execution.BotRunIdentity{ActorID: uuid.NewString()})
			}
			if mode == "canceled" {
				ctx, cancel := context.WithCancel(base)
				cancel()
				base = ctx
			}
			base, _ = bot.WithToolOutcomes(base)
			tc := browserWaitReceiptContext{botFactoryToolContext{base: base}}
			args := map[string]any{"text": "absent", "timeout": 20}
			if mode == "expression" {
				args["expression"] = "fetch('/effect')"
			}
			switch mode {
			case "captured-main", "non-bot-expression":
				args["expression"] = `document.querySelector('main') && Array.from(document.querySelectorAll('main img')).some(i=>i.complete && i.naturalWidth>0) && !document.querySelector('[role="dialog"]')`
			case "captured-ready":
				args["expression"] = `document.readyState==='complete' && Array.from(document.images).filter(i=>i.complete && i.naturalWidth>100).length>3`
			case "captured-text":
				args = map[string]any{"expression": `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30)`, "timeout": 30000, "selector": "", "state": "", "text": "", "textGone": "", "url": ""}
			case "assignment":
				args["expression"] = `document.body.innerHTML = ''`
			case "callback-effect":
				args["expression"] = `Array.from(document.images).some(i=>fetch('/effect'))`
			case "callback-throw":
				args["expression"] = `Array.from(document.images).some(i=>{throw new Error('bad')})`
			}
			cause := fmt.Errorf("wait failed: %w", context.DeadlineExceeded)
			if mode != "unknown-deadline" {
				cause = joinedConditionFixture(t)
			}
			if mode == "outer-timeout" {
				cause = fmt.Errorf("browser tool timed out after 4m0s: %w: %w", common.ErrToolInvocationUnsettled, context.DeadlineExceeded)
			}
			if mode == "success" {
				cause = nil
			}
			raw, err := functiontool.New(functiontool.Config{Name: "browser_wait_for", Description: "condition wait"}, func(tool.Context, tools.BrowserWaitForArgs) (map[string]any, error) {
				return map[string]any{"success": cause == nil}, cause
			})
			if err != nil {
				t.Fatal(err)
			}
			wrapped := &botBrowserWaitTool{raw.(botRunnableTool)}
			if !pureToolDeclaration(wrapped) {
				t.Fatal("first-party request processor lost pure declaration")
			}
			if mode == "nil-context" {
				wrapped = &botBrowserWaitTool{&nilContextBrowserWaitFixture{botRunnableTool: raw.(botRunnableTool), cause: cause}}
			}
			var runCtx tool.Context = tc
			if mode == "nil-context" {
				runCtx = nil
			}
			result, runErr := wrapped.Run(runCtx, args)
			outcome, ok := bot.TakeToolOutcome(base, tc.FunctionCallID())
			if mode == "joined-condition" || mode == "captured-main" || mode == "captured-ready" || mode == "captured-text" {
				if runErr != nil || result["error"] == nil || !ok || !outcome.Verified || len(outcome.Unchanged) != 1 || !bot.ValidObservation(outcome.Unchanged[0]) || len(outcome.Changed) != 0 || len(outcome.Artifacts) != 0 {
					t.Fatalf("joined wait not attested exclusively: result=%v err=%v outcome=%+v", result, runErr, outcome)
				}
			} else {
				if !errors.Is(runErr, cause) || ok {
					t.Fatalf("unsafe timeout normalized: mode=%s result=%v err=%v outcome=%+v", mode, result, runErr, outcome)
				}
			}
		})
	}
}

// Exercise the genuine factory/handler/join boundary; no test constructor can
// mint the sealed error used by the launcher.
func joinedConditionFixture(t *testing.T) error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/version" {
			_ = json.NewEncoder(w).Encode(map[string]any{"webSocketDebuggerUrl": "ws://127.0.0.1:9222/devtools/browser/test"})
			return
		}
		websocket.Server{Handshake: func(*websocket.Config, *http.Request) error { return nil }, Handler: func(c *websocket.Conn) {
			defer c.Close()
			for {
				var msg struct {
					ID        int    `json:"id"`
					Method    string `json:"method"`
					SessionID string `json:"sessionId"`
				}
				if websocket.JSON.Receive(c, &msg) != nil {
					return
				}
				result := map[string]any{}
				target := map[string]any{"targetId": "page", "type": "page", "url": "https://fixture.invalid/", "attached": true}
				switch msg.Method {
				case "Browser.getVersion":
					result = map[string]any{"product": "Chrome/130.0", "protocolVersion": "1.3"}
				case "Target.getTargets":
					result = map[string]any{"targetInfos": []any{target}}
				case "Target.attachToTarget":
					result = map[string]any{"sessionId": "page-session"}
				case "Target.getTargetInfo":
					result = map[string]any{"targetInfo": target}
				case "Runtime.evaluate":
					result = map[string]any{"result": map[string]any{"type": "object", "objectId": "window"}}
				case "Runtime.callFunctionOn":
					result = map[string]any{"result": map[string]any{"type": "boolean", "value": false}}
				}
				if websocket.JSON.Send(c, map[string]any{"id": msg.ID, "sessionId": msg.SessionID, "result": result}) != nil {
					return
				}
			}
		}}.ServeHTTP(w, r)
	}))
	defer server.Close()
	mgr := browser.NewManager(browser.DefaultConfig())
	mgr.SandboxEnabled = true
	mgr.SetSessionID("fixture")
	mgr.ContainerResolveFunc = func(id string) (string, string, error) { return id, "127.0.0.1", nil }
	mgr.ContainerStartBrowserFunc = func(string) (io.Closer, error) { return io.NopCloser(strings.NewReader("")), nil }
	mgr.ContainerDialFunc = func(string, int) (net.Conn, error) { return net.Dial("tcp", server.Listener.Addr().String()) }
	defer mgr.Cleanup()
	available, err := tools.GetBrowserToolsForSandbox(mgr)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range available {
		if candidate.Name() == "browser_wait_for" {
			_, err = candidate.(botRunnableTool).Run(browserWaitReceiptContext{botFactoryToolContext{base: context.Background()}}, map[string]any{"text": "absent", "timeout": 5})
			if !tools.IsJoinedBrowserWaitTimeout(err) {
				t.Fatalf("fixture did not return joined deadline: %v", err)
			}
			return err
		}
	}
	t.Fatal("missing wait tool")
	return nil
}

type nilContextBrowserWaitFixture struct {
	botRunnableTool
	cause error
}

func (f *nilContextBrowserWaitFixture) Run(tool.Context, any) (map[string]any, error) {
	return nil, f.cause
}

func TestBotBrowserDetachedEffectRemainsUncertain(t *testing.T) {
	p := &progressDispatchProbe{}
	b := progressBindingForTest(p)
	identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"unknown_write", "browser_snapshot"}})
	if err != nil {
		t.Fatal(err)
	}
	b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
	ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
	_, err = b.progressTool(ctx, progressTestTool{}, map[string]any{}, func(tool.Context, any) (map[string]any, error) {
		return nil, fmt.Errorf("detached browser: %w: %w", common.ErrToolInvocationUnsettled, context.DeadlineExceeded)
	})
	if !errors.Is(err, common.ErrToolInvocationUnsettled) {
		t.Fatal(err)
	}
	if err = b.progress.boundary(b.owner); err != nil {
		t.Fatal(err)
	}
	if p.outcome != store.BotProgressDispatchUncertain || p.evidence != "" {
		t.Fatalf("detached effect settled: %+v", p)
	}
	binding := bot.NewToolNonexecutionOutcome(ctx, ctx.FunctionCallID(), "unknown_write", map[string]any{}, bot.ToolFeedbackTerminal).Nonexecution
	if bot.TakeToolInvocationCompletion(ctx, ctx.FunctionCallID()).ValidFor(identity, ctx.FunctionCallID(), "unknown_write", binding.ArgumentDigest) {
		t.Fatal("detached receipt minted")
	}
	// An unrelated legitimate completion must not erase the uncertain dispatch.
	if !bot.RecordToolInvocationCompletion(ctx, "later-read", "browser_snapshot", map[string]any{}, map[string]any{"success": true}, nil) {
		t.Fatal("later legitimate joined completion blocked")
	}
	if p.outcome != store.BotProgressDispatchUncertain {
		t.Fatal("later completion erased unsettled effect")
	}
}
