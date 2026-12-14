package tools

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/common"
	"google.golang.org/adk/tool"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/execution"
)

func TestProtectedBrowserWaitProvenance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		joined bool
	}{
		{"negative", &protectedWaitCondition{context.DeadlineExceeded}, true},
		{"rejected", &protectedWaitCondition{errors.New("CDP protected side-effect rejection")}, true},
		{"transport", context.DeadlineExceeded, false},
		{"canceled", &protectedWaitCondition{context.Canceled}, false},
		{"unsettled", &protectedWaitCondition{common.ErrToolInvocationUnsettled}, false},
		{"text-forgery", errors.New("EvalError: Possible side-effect in debug-evaluate"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := safeBrowserFunc(func(tool.Context, struct{}) (BrowserWaitForResult, error) { return BrowserWaitForResult{}, tc.cause })
			_, err := fn(nil, struct{}{})
			if IsJoinedProtectedBrowserWaitCondition(err) != tc.joined {
				t.Fatalf("joined=%v err=%v", tc.joined, err)
			}
		})
	}
	release := make(chan struct{})
	done := make(chan struct{})
	fn := safeBrowserFuncWithTimeout(func(tool.Context, struct{}) (BrowserWaitForResult, error) {
		defer close(done)
		<-release
		return BrowserWaitForResult{}, &protectedWaitCondition{context.DeadlineExceeded}
	}, time.Millisecond)
	_, err := fn(nil, struct{}{})
	close(release)
	<-done
	if IsJoinedProtectedBrowserWaitCondition(err) || !errors.Is(err, common.ErrToolInvocationUnsettled) {
		t.Fatalf("detached protected handler settled: %v", err)
	}
}

// This is an opt-in live test: a fresh product Manager with an isolated profile,
// installed headed Chrome and no connection to an existing daemon session.
func TestProtectedBrowserWaitHeadedAcceptance(t *testing.T) {
	if os.Getenv("ASTONISH_PROTECTED_WAIT_ACCEPTANCE") != "1" {
		t.Skip("requires installed headed Chrome")
	}
	cfg := browser.DefaultConfig()
	cfg.UserDataDir = t.TempDir()
	mgr := browser.NewManager(cfg)
	defer mgr.Cleanup()
	pg, err := mgr.CurrentPage()
	if err != nil {
		t.Fatal(err)
	}
	var effects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/effect" {
			effects.Add(1)
		}
		_, _ = w.Write([]byte("<main>Ready</main>"))
	}))
	defer server.Close()
	if err = pg.Navigate(server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err = pg.Eval(`() => { document.body.innerHTML = '<main>Ready</main>'; window.waitMutation = 0; window.waitTimer = 0; }`); err != nil {
		t.Fatal(err)
	}
	ctx := &toolContextStub{Context: execution.WithBotRunIdentity(context.Background(), execution.BotRunIdentity{ActorID: "trusted-bot"}), sessionID: "protected-wait"}
	wait := safeBrowserFunc(BrowserWaitFor(mgr))
	for _, tc := range []struct {
		name, expression string
		success          bool
	}{
		{"geometry-positive", `[...document.querySelectorAll('main')].some(e => e.getBoundingClientRect().width > 0 && e.textContent.includes('Ready'))`, true},
		{"geometry-negative", `[...document.querySelectorAll('main')].some(e => e.getBoundingClientRect().width > 0 && e.textContent.includes('Missing'))`, false},
		{"mutation", `(window.waitMutation = 1, false)`, false},
		{"fetch", `(fetch('/effect'), false)`, false},
		{"timer", `(setTimeout(() => window.waitTimer = 1, 0), false)`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := wait(ctx, BrowserWaitForArgs{Expression: tc.expression, Timeout: 100})
			if result.Success != tc.success {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if tc.success && err != nil {
				t.Fatal(err)
			}
			if !tc.success && err == nil {
				t.Fatal("negative check fabricated success")
			}
			if !tc.success && !IsJoinedProtectedBrowserWaitCondition(err) {
				t.Fatalf("protected joined provenance missing: %v", err)
			}
			if tc.name == "geometry-negative" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("not a negative timeout: %v", err)
			}
			state, e := pg.Eval(`() => [window.waitMutation, window.waitTimer]`)
			if e != nil {
				t.Fatal(e)
			}
			if state.Value.Arr()[0].Int() != 0 || state.Value.Arr()[1].Int() != 0 {
				t.Fatalf("protected evaluation executed effects: %s", state.Value.JSON("", ""))
			}
			if effects.Load() != 0 {
				t.Fatalf("protected fetch reached server: %d", effects.Load())
			}
			t.Logf("%s success=%v error=%v", tc.name, result.Success, err)
		})
	}
	for _, expression := range []string{`(() => { throw new Error('bad condition'); })()`, `(() => { while(true) {} })()`} {
		_, err := wait(ctx, BrowserWaitForArgs{Expression: expression, Timeout: 100})
		if err == nil || IsJoinedProtectedBrowserWaitCondition(err) {
			t.Fatalf("ordinary exception/engine deadline acquired protected settlement: %v", err)
		}
	}
	for _, args := range []BrowserWaitForArgs{
		{Text: "Ready", Timeout: 100},
		{TextGone: "Missing", Timeout: 100},
		{Selector: "main", Timeout: 100},
		{URL: "127.0.0.1", Timeout: 100},
		{State: "load", Timeout: 100},
	} {
		result, err := wait(ctx, args)
		if err != nil || !result.Success {
			t.Fatalf("protected standard condition: %+v %+v %v", args, result, err)
		}
	}
	// Ordinary Chat retains unrestricted historical expression behavior.
	ordinary := &toolContextStub{Context: context.Background(), sessionID: "ordinary"}
	result, err := wait(ordinary, BrowserWaitForArgs{Expression: `(window.waitMutation = 7, true)`, Timeout: 100})
	if err != nil || !result.Success {
		t.Fatalf("ordinary compatibility: %+v %v", result, err)
	}
	state, err := pg.Eval(`() => window.waitMutation`)
	if err != nil || state.Value.Int() != 7 {
		t.Fatalf("ordinary behavior changed: %v %v", state, err)
	}
}
