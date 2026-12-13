package launcher

import (
	"context"
	"errors"
	"iter"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

type progressDispatchProbe struct {
	began, settled          int
	outcome                 store.BotProgressDispatchOutcome
	evidence                string
	beginUsage, actualUsage store.BotUsage
	fail                    error
}

func (p *progressDispatchProbe) Begin(_ context.Context, _ store.BotProgressDispatchKind, _ string, usage store.BotUsage) (*store.BotProgressDispatchReceipt, error) {
	p.beginUsage = usage
	p.began++
	if p.fail != nil {
		return nil, p.fail
	}
	return &store.BotProgressDispatchReceipt{DispatchID: uuid.New()}, nil
}
func (p *progressDispatchProbe) Settle(_ context.Context, _ uuid.UUID, o store.BotProgressDispatchOutcome, usage store.BotUsage, evidence string) error {
	p.actualUsage = usage
	p.evidence = evidence
	p.settled++
	p.outcome = o
	return nil
}
func (p *progressDispatchProbe) Boundary(context.Context) error { return nil }

type progressTestTool struct{ botRunnableTool }

func (progressTestTool) Name() string { return "unknown_write" }

func progressBindingForTest(p *progressDispatchProbe) *botFactoryBinding {
	ctx, _ := bot.WithToolOutcomes(context.Background())
	return &botFactoryBinding{owner: bot.WithProgressDispatch(ctx, p), progress: &botProgressBridge{}, req: bot.RunRequest{Version: store.BotVersion{Budget: store.BudgetSpec{RuntimePolicy: execution.NewBotProgressRuntimePolicy()}}}}
}
func TestBotProgressWorkerDispatchActivity(t *testing.T) {
	p := &progressDispatchProbe{}
	b := progressBindingForTest(p)
	activity := []bool{}
	b.owner = agent.WithBotWorkerBoundary(b.owner, &agent.BotWorkerBoundary{Activity: func(_ context.Context, kind store.BotProgressDispatchKind, active bool) {
		if kind != store.BotProgressDispatchTool {
			t.Fatal("wrong dispatch kind")
		}
		// Callbacks run outside bridge lock and may inspect the joined boundary.
		b.progress.mu.Lock()
		joinedActive := b.progress.active
		pending := len(b.progress.pending)
		b.progress.mu.Unlock()
		if active && (joinedActive != 1 || pending != 0) || !active && (joinedActive != 0 || pending != 1) {
			t.Fatalf("activity callback observed unjoined boundary: active=%t joined=%d pending=%d", active, joinedActive, pending)
		}
		activity = append(activity, active)
	}})
	finish, err := b.beginProgress(b.owner, store.BotProgressDispatchTool, "operation", store.BotUsage{})
	if err != nil {
		t.Fatal(err)
	}
	if len(activity) != 1 || !activity[0] || p.began != 1 {
		t.Fatal("activity before durable begin")
	}
	finish(store.BotProgressDispatchSettled, store.BotUsage{}, "joined")
	if len(activity) != 2 || activity[1] || p.settled != 0 {
		t.Fatal("activity treated as durable settlement")
	}
	if err := b.progress.drain(b.owner, nil); err != nil || p.settled != 1 {
		t.Fatal("missing joined settlement", err)
	}
}

func TestBotProgressDispatchToolWaitsForPersistedBoundary(t *testing.T) {
	p := &progressDispatchProbe{}
	b := progressBindingForTest(p)
	// tool.Context metadata is needed only for receipt lookup.
	ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
	_, err := b.progressTool(ctx, progressTestTool{}, map[string]any{}, func(c tool.Context, _ any) (map[string]any, error) {
		if p.began != 1 || p.settled != 0 {
			t.Fatal("execution before journal")
		}
		if _, ok := c.Deadline(); !ok {
			t.Fatal("no operation deadline")
		}
		if !errors.Is(b.progress.boundary(b.owner), bot.ErrProgressBoundaryUnsafe) {
			t.Fatal("live tool accepted as safe")
		}
		return map[string]any{"success": true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.settled != 0 {
		t.Fatal("settled before persisted response")
	}
	if err = b.progress.boundary(b.owner); err != nil {
		t.Fatal(err)
	}
	if p.beginUsage.CostMicros == nil || *p.beginUsage.CostMicros != 0 || p.actualUsage.CostMicros == nil || *p.actualUsage.CostMicros != 0 {
		t.Fatalf("free tool lost known-zero cost: begin=%+v actual=%+v", p.beginUsage, p.actualUsage)
	}
	if p.outcome != store.BotProgressDispatchUncertain {
		t.Fatal("response prose attested external effect")
	}
}

type pricedProgressModel struct {
	model.LLM
	response *model.LLMResponse
	unknown  bool
}

func (m *pricedProgressModel) Price(in, out int64) (*int64, error) {
	if m.unknown {
		return nil, nil
	}
	cost := in + 2*out
	return &cost, nil
}
func (m *pricedProgressModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(m.response, nil)
		// Repeated cumulative trailers must not add a second charge.
		yield(m.response, nil)
	}
}

func TestBotProgressModelKnownPriceAndUnknownCost(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response *model.LLMResponse
		unknown  bool
		want     *int64
	}{
		{"priced", &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, CandidatesTokenCount: 4}}, false, new(int64(11))},
		{"unknown tariff", &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, CandidatesTokenCount: 4}}, true, nil},
		{"missing usage", &model.LLMResponse{}, false, nil},
		{"partial usage", &model.LLMResponse{Partial: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, CandidatesTokenCount: 4}}, false, nil},
		{"interrupted", &model.LLMResponse{Interrupted: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, CandidatesTokenCount: 4}}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &progressDispatchProbe{}
			b := progressBindingForTest(p)
			ledger, err := bot.NewRunAccounting(store.BudgetSpec{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			priced := &pricedProgressModel{response: tc.response, unknown: tc.unknown}
			inner, err := provider.NewAccountingLLM(priced, ledger, provider.BudgetLLMOptions{Price: priced.Price})
			if err != nil {
				t.Fatal(err)
			}
			llm := &botProgressLLM{LLM: inner, binding: b}
			for _, err := range llm.GenerateContent(b.owner, &model.LLMRequest{}, false) {
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := b.progress.boundary(b.owner); err != nil {
				t.Fatal(err)
			}
			got := p.actualUsage.CostMicros
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("cost=%v want=%v", got, tc.want)
			}
			if p.began != 1 || p.settled != 1 {
				t.Fatalf("double dispatch: %+v", p)
			}
		})
	}
}

type progressCallContext struct {
	tool.Context
	base context.Context
}

func (c progressCallContext) Deadline() (time.Time, bool) { return c.base.Deadline() }
func (c progressCallContext) Done() <-chan struct{}       { return c.base.Done() }
func (c progressCallContext) Err() error                  { return c.base.Err() }
func (c progressCallContext) Value(k any) any             { return c.base.Value(k) }
func (progressCallContext) FunctionCallID() string        { return "call" }

type progressModelProbe struct {
	model.LLM
	p      *progressDispatchProbe
	called bool
}

func (p *progressModelProbe) GenerateContent(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(y func(*model.LLMResponse, error) bool) {
		p.called = true
		if p.p.began != 1 {
			panic("unrecorded provider")
		}
		y(&model.LLMResponse{}, nil)
	}
}
func TestBotProgressDispatchInteractiveNative(t *testing.T) {
	f := newBotFactoryFixture(t)
	f.req.Run.ExecutionMode = execution.BotExecutionModeChatInteractive
	f.req.Run.CallerCeiling = &execution.BotCallerCeiling{Principal: f.req.Principal, ExpiresAt: time.Now().Add(time.Hour)}
	f.req.Authorization = interactiveFactoryAuthorization{}
	f.req.Policy = nil
	f.cfg.Prepare = func(context.Context, bot.RunRequest, *BotChatScope) (*BotChatSafeResources, error) {
		return &BotChatSafeResources{PolicyRuntime: agent.BotPolicyRuntime{Guard: workCapabilityFixtureGuard{}, Classifier: botFactoryTestClassifier{}}, ChatConfig: &config.AppConfig{}, Catalog: &ChatCatalogResources{Pool: &interactiveOutcomePool{node: &fileOutcomeNode{}}}, WorkspaceDir: t.TempDir(), VerifyIsolation: func(context.Context) error { return nil }, Cleanup: func() {}}, nil
	}
	resources, err := f.constructWorker(t)
	if err != nil {
		t.Fatal(err)
	}
	defer resources.Cleanup()
	var target *chatRuntimeTool
	if entry := resources.Agent.ToolIndex.GetToolEntry("read_file"); entry != nil {
		target = entry.Tool.(*chatRuntimeTool)
	}
	if target == nil {
		t.Fatal("missing native read")
	}
	p := &progressDispatchProbe{}
	binding := target.binding.hooks.Dispatch.(botSharedDispatch).b
	binding.req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
	binding.owner = bot.WithProgressDispatch(binding.owner, p)
	binding.installProgressBridge()
	ctx := accountingToolContext{botFactoryHandoffContext: botFactoryHandoffContext{base: agent.WithBotPrivateWorkerExecution(binding.bind(f.ctx)), session: uuid.NewSHA1(f.req.Run.ID, []byte("private-fixture-worker")).String()}}
	// Missing file still proves the shared native read completed, not an uncertain write.
	_, err = target.Run(ctx, map[string]any{"path": filepath.Join(t.TempDir(), "nonexistent-progress-read")})
	if err == nil || !strings.Contains(err.Error(), "no such file or directory") {
		t.Fatalf("expected native missing-file error: %v", err)
	}
	if p.began != 1 || p.settled != 0 {
		t.Fatalf("premature/unrecorded dispatch: %+v", p)
	}
	if err := binding.progress.boundary(binding.owner); err != nil {
		t.Fatal(err)
	}
	if p.settled != 1 || p.outcome != store.BotProgressDispatchSettled {
		t.Fatalf("read classified as uncertain write: %+v", p)
	}
}

// Live regression (run b6e4fbaa): a failed skill_lookup (missing bundled
// file) settled as an uncertain possibly-effectful dispatch, poisoning the
// progress boundary and failing the whole assignment. The scoped skill lookup
// adapter is a pinned read; an untrusted tool with the same name is not.
func TestBotProgressPinnedSkillLookupRead(t *testing.T) {
	fn, err := functiontool.New(functiontool.Config{Name: "skill_lookup"}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	if !botProgressPinnedRead(&botSkillLookupTool{fn.(botRunnableTool)}, nil) {
		t.Fatal("scoped skill_lookup not pinned as read")
	}
	if botProgressPinnedRead(progressNamedTool{name: "skill_lookup"}, nil) {
		t.Fatal("untrusted skill_lookup name acquired read semantics")
	}
}

func TestBotProgressPinnedConfinedReads(t *testing.T) {
	r, scope, _, _ := confinedFixture(t)
	ts, err := BotFileTools(r, scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range ts {
		want := candidate.Name() == "read_file" || candidate.Name() == "find_files" || candidate.Name() == "file_tree"
		if got := botProgressPinnedRead(candidate.(botRunnableTool), nil); got != want {
			t.Fatalf("%s pinned read=%v want=%v", candidate.Name(), got, want)
		}
		if botProgressPinnedRead(progressNamedTool{name: candidate.Name()}, nil) {
			t.Fatalf("untrusted name %s acquired read semantics", candidate.Name())
		}
	}
}

func TestBotProgressDispatchTrustedClassification(t *testing.T) {
	for _, receipt := range []bool{false, true} {
		p := &progressDispatchProbe{}
		b := progressBindingForTest(p)
		if !receipt {
			b.owner = agent.WithBotPolicyRuntime(b.owner, agent.BotPolicyRuntime{Classifier: BotCatalogueClassifier{}})
		}
		ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
		_, _ = b.progressTool(ctx, progressNamedTool{name: "ask_user"}, nil, func(c tool.Context, _ any) (map[string]any, error) {
			if receipt {
				bot.RecordToolOutcome(c, c.FunctionCallID(), bot.ToolOutcome{Verified: true})
			}
			return nil, errors.New("transport returned an error")
		})
		if err := b.progress.boundary(b.owner); err != nil {
			t.Fatal(err)
		}
		if p.outcome != store.BotProgressDispatchSettled {
			t.Fatalf("receipt=%v outcome=%v", receipt, p.outcome)
		}
		wantEvidence := "trusted-read-dispatch:call"
		if receipt {
			wantEvidence = "tool-receipt:call"
		}
		if p.evidence != wantEvidence {
			t.Fatalf("receipt=%v evidence=%q want=%q", receipt, p.evidence, wantEvidence)
		}
	}
}

type progressNamedTool struct {
	botRunnableTool
	name string
}

func (t progressNamedTool) Name() string { return t.name }

func TestBotProgressDispatchCancellationDrainsChild(t *testing.T) {
	p := &progressDispatchProbe{}
	b := progressBindingForTest(p)
	lifetime, cancel := context.WithCancel(b.owner)
	ctx := botBoundToolContext{Context: progressCallContext{base: lifetime}, owner: b.owner}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = b.progressTool(ctx, progressTestTool{}, nil, func(c tool.Context, _ any) (map[string]any, error) {
			close(started)
			<-c.Done()
			<-release // a child must acknowledge cancellation before returning
			return nil, c.Err()
		})
	}()
	<-started
	cancel()
	if err := b.progress.boundary(b.owner); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
		t.Errorf("live child accepted: %v", err)
	}
	select {
	case <-done:
		t.Error("returned while child still live")
	default:
	}
	close(release)
	<-done
	if err := b.progress.boundary(b.owner); err != nil {
		t.Fatal(err)
	}
	if p.outcome != store.BotProgressDispatchUncertain {
		t.Fatalf("cancellation proved nonexecution: %s", p.outcome)
	}
}

func TestBotProgressDispatchProviderFailClosed(t *testing.T) {
	p := &progressDispatchProbe{fail: store.ErrBotConflict}
	b := progressBindingForTest(p)
	inner := &progressModelProbe{p: p}
	llm := &botProgressLLM{LLM: inner, binding: b}
	for _, err := range llm.GenerateContent(b.owner, &model.LLMRequest{}, false) {
		if !errors.Is(err, store.ErrBotConflict) {
			t.Fatal(err)
		}
	}
	if inner.called {
		t.Fatal("provider dispatched despite journal failure")
	}
}
