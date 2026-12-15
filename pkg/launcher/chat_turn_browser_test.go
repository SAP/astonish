package launcher

import (
	"context"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

type turnBrowserKey struct{}

type turnBrowserBackend struct {
	sandbox.Backend
	ctx context.Context
}

func (*turnBrowserBackend) Kind() sandbox.BackendKind { return sandbox.BackendKindDocker }
func (b *turnBrowserBackend) ExecStreaming(ctx context.Context, _ string, _ sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
	b.ctx = ctx
	return &turnBrowserStream{Reader: strings.NewReader("DONE: browser ready\n")}, nil
}

type turnBrowserStream struct{ *strings.Reader }

func (*turnBrowserStream) Write(p []byte) (int, error) { return len(p), nil }
func (*turnBrowserStream) Resize(int, int) error       { return nil }
func (*turnBrowserStream) Wait() (int, error)          { return 0, nil }
func (*turnBrowserStream) Close() error                { return nil }

type turnBrowserPool struct{ chatTurnTestPool }

func (p *turnBrowserPool) RunContext(ctx context.Context, id string, l sandbox.ComputeLease) (context.Context, func(), error) {
	c, done, err := p.chatTurnTestPool.RunContext(ctx, id, l)
	return context.WithValue(c, turnBrowserKey{}, "admitted"), done, err
}

// Live regression: Studio Chat browser_navigate failed with
// "sandbox/docker: missing or stale dispatch token". The browser manager is
// wired with the per-turn pool view, which hid managed compute, so BindRun was
// a no-op and Chromium launched under context.Background().
func TestChatTurnBrowserLaunchUsesAdmittedRunContext(t *testing.T) {
	pool := &turnBrowserPool{chatTurnTestPool{ToolNodePool: &catalogTestPool{}}}
	cfg := &ChatFactoryConfig{SessionWorkspaceBinding: &store.FileStorageBinding{Adapter: store.SharedFilesV1, ResourceID: "turn-owner"}}
	turn, err := BeginChatComputeTurn(t.Context(), cfg, &ChatCatalogResources{Pool: pool})
	if err != nil || turn == nil {
		t.Fatalf("turn: %v", err)
	}
	defer turn.Finish(context.Background(), false)
	backend := &turnBrowserBackend{}
	mgr := browser.NewManager(browser.DefaultConfig())
	if !sandbox.WireBackendBrowserManager(mgr, backend, nil, turn.Pool, nil) {
		t.Fatal("not wired")
	}
	if err := mgr.BindRun(turn.Context, "turn-owner"); err != nil {
		t.Fatal(err)
	}
	h, err := mgr.ContainerStartBrowserFunc("turn-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if backend.ctx == nil || backend.ctx.Value(turnBrowserKey{}) != "admitted" {
		t.Fatal("browser launched without the admitted Chat run context (dispatch token missing)")
	}
}

// sessionServiceBrowserBackend implements the session browser service, so the
// managed browser belongs to the session instead of the turn.
type sessionServiceBrowserBackend struct {
	turnBrowserBackend
	starts, stops int
	startCtx      context.Context
}

func (b *sessionServiceBrowserBackend) StartSessionService(ctx context.Context, _ string, _ sandbox.SessionServiceID, _ sandbox.Viewport) error {
	b.starts++
	b.startCtx = ctx
	return nil
}
func (b *sessionServiceBrowserBackend) StopSessionService(context.Context, string, sandbox.SessionServiceID) error {
	b.stops++
	return nil
}
func (b *sessionServiceBrowserBackend) SessionServiceStatus(context.Context, string, sandbox.SessionServiceID) (sandbox.SessionServiceState, error) {
	return sandbox.SessionServiceRunning, nil
}

// Regression: the shared browser died with the turn that started it, so
// "share with the user" could not outlive the reply. The browser now lives in
// the session service: turn close does not stop it, and the next turn reuses it.
func TestChatTurnBrowserSurvivesTurnClose(t *testing.T) {
	backend := &sessionServiceBrowserBackend{}
	owner := "turn-owner-" + t.Name()
	for turnNo := 1; turnNo <= 2; turnNo++ {
		pool := &turnBrowserPool{chatTurnTestPool{ToolNodePool: &catalogTestPool{}}}
		cfg := &ChatFactoryConfig{SessionWorkspaceBinding: &store.FileStorageBinding{Adapter: store.SharedFilesV1, ResourceID: owner}}
		turn, err := BeginChatComputeTurn(t.Context(), cfg, &ChatCatalogResources{Pool: pool})
		if err != nil || turn == nil {
			t.Fatalf("turn %d: %v", turnNo, err)
		}
		mgr := browser.NewManager(browser.DefaultConfig())
		if !sandbox.WireBackendBrowserManager(mgr, backend, nil, turn.Pool, nil) {
			t.Fatal("not wired")
		}
		if err := mgr.BindRun(turn.Context, owner); err != nil {
			t.Fatal(err)
		}
		h, err := mgr.ContainerStartBrowserFunc(owner)
		if err != nil {
			t.Fatalf("turn %d start: %v", turnNo, err)
		}
		if turnNo == 1 && (backend.startCtx == nil || backend.startCtx.Value(turnBrowserKey{}) != "admitted") {
			t.Fatal("session browser started outside the admitted Chat run")
		}
		_ = h.Close()
		if err := mgr.CloseRun(context.Background(), owner); err != nil {
			t.Fatalf("turn %d close: %v", turnNo, err)
		}
		turn.Finish(context.Background(), false)
		if backend.stops != 0 {
			t.Fatalf("turn %d close stopped the session browser", turnNo)
		}
		if backend.execCalls() != 0 {
			t.Fatal("managed browser launched through the in-overlay shell")
		}
	}
	if backend.starts != 1 {
		t.Fatalf("session browser started %d times across two turns, want 1", backend.starts)
	}
	sb := sandbox.LookupSessionBrowser(backend, owner)
	if sb == nil || sb.Status().State != sandbox.SessionBrowserRunning {
		t.Fatalf("session browser status after turns: %+v", sb)
	}
	sandbox.ResetSessionBrowser(backend, owner)
}

func (b *turnBrowserBackend) execCalls() int {
	if b.ctx == nil {
		return 0
	}
	return 1
}
