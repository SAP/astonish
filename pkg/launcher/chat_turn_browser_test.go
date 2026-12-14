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
