package tools

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/common"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/agent"
	"google.golang.org/adk/memory"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool/toolconfirmation"
	"google.golang.org/genai"
)

// toolContextStub implements tool.Context (= agent.ToolContext) and context.Context.
// Embedding context.Context satisfies the context.Context portion of ReadonlyContext
// and makes the type assertion `any(ctx).(context.Context)` in
// ensureBrowserSessionAndContext succeed.
type toolContextStub struct {
	context.Context
	sessionID string
}

// --- ReadonlyContext methods ---

func (s *toolContextStub) UserContent() *genai.Content          { return nil }
func (s *toolContextStub) InvocationID() string                 { return "" }
func (s *toolContextStub) AgentName() string                    { return "" }
func (s *toolContextStub) ReadonlyState() session.ReadonlyState { return stubReadonlyState{} }
func (s *toolContextStub) UserID() string                       { return "" }
func (s *toolContextStub) AppName() string                      { return "" }
func (s *toolContextStub) SessionID() string                    { return s.sessionID }
func (s *toolContextStub) Branch() string                       { return "" }

// --- CallbackContext methods ---

func (s *toolContextStub) Artifacts() agent.Artifacts { return nil }
func (s *toolContextStub) State() session.State       { return stubState{} }

// --- ToolContext methods ---

func (s *toolContextStub) FunctionCallID() string         { return "" }
func (s *toolContextStub) Actions() *session.EventActions { return nil }
func (s *toolContextStub) SearchMemory(_ context.Context, _ string) (*memory.SearchResponse, error) {
	return nil, nil
}
func (s *toolContextStub) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }
func (s *toolContextStub) RequestConfirmation(_ string, _ any) error            { return nil }

// stubReadonlyState satisfies session.ReadonlyState.
type stubReadonlyState struct{}

func (stubReadonlyState) Get(string) (any, error)     { return nil, nil }
func (stubReadonlyState) All() iter.Seq2[string, any] { return func(yield func(string, any) bool) {} }

// stubState satisfies session.State.
type stubState struct{ stubReadonlyState }

func (stubState) Set(string, any) error { return nil }

// ---------------------------------------------------------------------------

func TestEnsureBrowserSessionAndContext_SetsSessionAndContext(t *testing.T) {
	mgr := browser.NewManager(browser.DefaultConfig())

	chain := []string{"@base", "abc123"}
	ctx := store.WithSandboxLayerChain(context.Background(), chain)
	stub := &toolContextStub{
		Context:   ctx,
		sessionID: "sess-42",
	}

	ensureBrowserSessionAndContext(mgr, stub)

	// Verify that SetRequestContext was called by checking the context
	// is propagated to ContainerEnsureReadyFunc via GetOrLaunch.
	var capturedCtx context.Context
	mgr.SandboxEnabled = true
	mgr.ContainerEnsureReadyFunc = func(gotCtx context.Context, _ string) error {
		capturedCtx = gotCtx
		return nil
	}
	mgr.ContainerResolveFunc = func(_ string) (string, string, error) {
		return "", "", fmt.Errorf("stop")
	}
	_, _ = mgr.GetOrLaunch()

	gotChain := store.SandboxLayerChainFromContext(capturedCtx)
	if len(gotChain) != 2 || gotChain[0] != "@base" || gotChain[1] != "abc123" {
		t.Errorf("request context chain = %v, want [@base abc123]", gotChain)
	}
}

func TestEnsureBrowserSessionAndContext_NilSafe(t *testing.T) {
	// Should not panic with nil mgr or nil ctx.
	ensureBrowserSessionAndContext(nil, nil)

	mgr := browser.NewManager(browser.DefaultConfig())
	ensureBrowserSessionAndContext(mgr, nil)
}

func TestSafeBrowserUnjoinedTimeout(t *testing.T) {
	release := make(chan struct{})
	done := make(chan struct{})
	fn := safeBrowserFuncWithTimeout(func(agent.ToolContext, struct{}) (BrowserWaitForResult, error) {
		defer close(done)
		<-release
		return BrowserWaitForResult{}, browserWaitConditionError(context.DeadlineExceeded)
	}, time.Millisecond)
	_, err := fn(nil, struct{}{})
	if !errors.Is(err, common.ErrToolInvocationUnsettled) || !errors.Is(err, context.DeadlineExceeded) || IsJoinedBrowserWaitTimeout(err) {
		t.Fatalf("detached operation lost unsettled cause: %v", err)
	}
	select {
	case <-done:
		t.Fatal("handler unexpectedly joined")
	default:
	}
	close(release)
	<-done
	if IsJoinedBrowserWaitTimeout(err) {
		t.Fatal("later return retroactively joined timeout")
	}
}

func TestSafeBrowserJoinedConditionProvenance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		joined bool
	}{
		{"condition", browserWaitConditionError(fmt.Errorf("wait failed: %w", context.DeadlineExceeded)), true},
		{"unknown", context.DeadlineExceeded, false},
		{"canceled", browserWaitConditionError(context.Canceled), false},
		{"ordinary", errors.New("browser tool timed out after 4m0s"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := safeBrowserFunc(func(agent.ToolContext, struct{}) (BrowserWaitForResult, error) {
				return BrowserWaitForResult{}, tc.cause
			})
			_, err := fn(nil, struct{}{})
			if IsJoinedBrowserWaitTimeout(err) != tc.joined || !errors.Is(err, tc.cause) {
				t.Fatalf("provenance mismatch: %v", err)
			}
		})
	}
}

func TestSafeBrowserStartupDeadlineNotCondition(t *testing.T) {
	mgr := browser.NewManager(browser.DefaultConfig())
	mgr.SandboxEnabled = true
	mgr.SetSessionID("startup")
	mgr.ContainerResolveFunc = func(string) (string, string, error) { return "", "", context.DeadlineExceeded }
	_, err := safeBrowserFunc(BrowserWaitFor(mgr))(nil, BrowserWaitForArgs{Text: "absent", Timeout: 1})
	if !errors.Is(err, context.DeadlineExceeded) || IsJoinedBrowserWaitTimeout(err) {
		t.Fatalf("startup deadline promoted: %v", err)
	}
}
