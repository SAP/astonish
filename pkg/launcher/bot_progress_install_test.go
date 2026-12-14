package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"google.golang.org/adk/model"
)

type boundaryOnceProbe struct {
	progressDispatchProbe
	calls int
	err   error
}

func (p *boundaryOnceProbe) Boundary(context.Context) error { p.calls++; return p.err }

func TestBotProgressInstalledBoundaryExactlyOnce(t *testing.T) {
	p := &boundaryOnceProbe{}
	controller := &bot.ProgressController{Boundary: p.Boundary}
	owner := bot.WithProgressController(bot.WithProgressDispatch(context.Background(), p), controller)
	b := &botFactoryBinding{owner: owner}
	b.installProgressBridge()
	settled := 0
	b.progress.pending = append(b.progress.pending, func(context.Context) error { settled++; return nil })
	if err := controller.Boundary(owner); err != nil {
		t.Fatal(err)
	}
	if p.calls != 1 || settled != 1 {
		t.Fatalf("boundary=%d settlement=%d; want exactly one each", p.calls, settled)
	}
	p.err = store.ErrBotForbidden
	if err := controller.Boundary(owner); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("revocation lost: %v", err)
	}
	if p.calls != 2 || settled != 1 {
		t.Fatalf("subsequent boundary cached authority or replayed settlement: %d %d", p.calls, settled)
	}
	b.progress.active = 1
	if err := controller.Boundary(owner); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
		t.Fatal(err)
	}
	if p.calls != 2 {
		t.Fatal("authorized while tool was active")
	}
}

func TestBotProgressParentJoinBeforeSettlement(t *testing.T) {
	joined := false
	hook := &agent.BotWorkerBoundary{Drain: func(context.Context) error { joined = true; return nil }}
	owner := agent.WithBotWorkerBoundary(context.Background(), hook)
	b := &botFactoryBinding{owner: owner}
	b.installProgressBridge()
	b.progress.pending = append(b.progress.pending, func(context.Context) error {
		if !joined {
			t.Fatal("parent settlement loaded work before terminal join")
		}
		return nil
	})
	if err := hook.Drain(owner); err != nil {
		t.Fatal(err)
	}
}

func TestBotProgressWorkerControllerIsolation(t *testing.T) {
	calls := 0
	controller := &bot.ProgressController{Boundary: func(context.Context) error { calls++; return nil }}
	owner := bot.WithProgressController(context.Background(), controller)
	originalDrainCalls := 0
	original := &agent.BotWorkerBoundary{Drain: func(context.Context) error { originalDrainCalls++; return nil }, Boundary: func(context.Context, *model.LLMRequest) error { return store.ErrBotForbidden }}
	owner = agent.WithBotWorkerBoundary(owner, original)
	b := &botFactoryBinding{owner: owner, workerOnly: true}
	b.installProgressBridge()
	settled := 0
	b.progress.pending = append(b.progress.pending, func(context.Context) error { settled++; return nil })
	hook := agent.BotWorkerBoundaryFromContext(b.owner)
	if hook == nil || hook.Drain == nil || !hook.WorkerOnly || original.WorkerOnly {
		t.Fatal("missing settlement-only worker hook")
	}
	if err := hook.Drain(b.owner); err != nil {
		t.Fatal(err)
	}
	if settled != 1 || calls != 0 {
		t.Fatalf("settled=%d parent evaluations=%d", settled, calls)
	}
	if agent.BotWorkerBoundaryFromContext(owner) != original || hook == original || originalDrainCalls != 1 {
		t.Fatal("mutated parent hook or lost original drain")
	}
	if err := hook.Boundary(b.owner, nil); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("worker cooperative boundary lost")
	}
	if err := controller.Boundary(owner); err != nil || calls != 1 {
		t.Fatal("parent boundary changed")
	}
	b.progress.active = 1
	if !errors.Is(hook.Drain(b.owner), bot.ErrProgressBoundaryUnsafe) {
		t.Fatal("active dispatch not fenced")
	}
}

func TestBotProgressSettlementReadOperationLifetime(t *testing.T) {
	var retained context.Context
	p := &botProgressBridge{}
	p.pending = append(p.pending, func(ctx context.Context) error {
		retained = ctx
		if entstore.WithBotContentReadOperationFromContext(context.Background(), ctx) == context.Background() {
			t.Fatal("settlement missing operation scope")
		}
		return nil
	})
	if err := p.drain(context.Background(), func(ctx context.Context) error {
		if ctx != retained {
			t.Fatal("settlement and boundary did not share operation")
		}
		return store.ErrBotForbidden
	}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal(err)
	}
	if entstore.WithBotContentReadOperationFromContext(context.Background(), retained) != context.Background() {
		t.Fatal("operation leaked beyond failed boundary")
	}
}
