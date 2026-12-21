package daemon

import (
	"context"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
)

type composeTestRuntime struct{}

func (composeTestRuntime) Start(context.Context, bot.RunRequest, bot.EventSink) (bot.RunResult, error) {
	return bot.RunResult{}, nil
}
func (composeTestRuntime) Resume(context.Context, bot.RunRequest, bot.EventSink) (bot.RunResult, error) {
	return bot.RunResult{}, nil
}
func (composeTestRuntime) Cancel(context.Context, store.BotLease) error { return nil }

func composeTestWorker(t *testing.T) (*store.Services, *BotWorker) {
	t.Helper()
	registry := execution.NewBotTurnAuthorizationRegistry(4)
	t.Cleanup(registry.Close)
	w := &BotWorker{runtime: composeTestRuntime{}, config: BotWorkerConfig{
		TurnRegistry:  registry,
		MandatePolicy: mandatePolicyStub,
		Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
			return nil, nil
		},
	}}
	svc := &store.Services{BotTurnRegistry: registry}
	return svc, w
}

func mandatePolicyStub(context.Context, store.BotMandateRef) (store.BotMandatePolicy, error) {
	return store.BotMandatePolicy{}, nil
}

// The cloud layout: API pods must admit Bot work (create+start, messages, Home
// setup, files) so worker pods can run it, without running worker loops.
func TestComposeBotWorkerAPIModeAdmitsWithoutLoops(t *testing.T) {
	svc, w := composeTestWorker(t)
	svc.BotMandatePolicy = mandatePolicyStub
	if composeBotWorker(svc, w, config.DaemonModeAPI, nil, true) {
		t.Fatal("API mode must not start Bot worker loops")
	}
	if !svc.BotInteractiveReady {
		t.Fatal("API mode with durable mandate policy must accept interactive admission")
	}
	if svc.BotHomeSetup == nil || svc.BotFilesFactory == nil || svc.BotAuthorizedOperationFactory == nil {
		t.Fatal("API mode must serve Home setup, files and authorized operations")
	}
	if svc.BotRunStateNotify != nil {
		t.Fatal("API mode must not install in-process dispatch notifications")
	}
	if !w.schedulerReady.Load() {
		t.Fatal("trigger readiness must follow the deployment's scheduler")
	}
}

// Without the durable mandate policy, admission would rely on the process-local
// turn registry, which a worker pod cannot see: fail closed.
func TestComposeBotWorkerAPIModeWithoutMandatePolicyFailsClosed(t *testing.T) {
	svc, w := composeTestWorker(t)
	if composeBotWorker(svc, w, config.DaemonModeAPI, nil, true) {
		t.Fatal("API mode must not start Bot worker loops")
	}
	if svc.BotInteractiveReady {
		t.Fatal("interactive admission must stay disabled without the durable mandate policy")
	}
}

func TestComposeBotWorkerSchedulerDisabledLeavesTriggersUnready(t *testing.T) {
	svc, w := composeTestWorker(t)
	svc.BotMandatePolicy = mandatePolicyStub
	composeBotWorker(svc, w, config.DaemonModeAPI, nil, false)
	if w.schedulerReady.Load() {
		t.Fatal("triggers must not be ready when the scheduler is disabled")
	}
}

func TestComposeBotWorkerCombinedAndWorkerModesStartLoops(t *testing.T) {
	for _, mode := range []string{config.DaemonModeDefault, config.DaemonModeWorker} {
		svc, w := composeTestWorker(t)
		if !composeBotWorker(svc, w, mode, nil, true) {
			t.Fatalf("%s: worker loops must start", mode)
		}
		if !svc.BotInteractiveReady || svc.BotRunStateNotify == nil || svc.BotHomeSetup == nil || svc.BotFilesFactory == nil {
			t.Fatalf("%s: full in-process composition expected", mode)
		}
	}
}
