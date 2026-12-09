package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/pkg/config"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/adk/tool/toolconfirmation"
	"image"
	"image/png"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/common"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

type browserAcceptanceRunnable interface {
	tool.Tool
	Declaration() *genai.FunctionDeclaration
	Run(tool.Context, any) (map[string]any, error)
	ProcessRequest(tool.Context, *model.LLMRequest) error
}

type browserAcceptanceCaptureTool struct {
	browserAcceptanceRunnable
	model *botChatBrowserAcceptanceModel
}

func (t *browserAcceptanceCaptureTool) Run(ctx tool.Context, args any) (map[string]any, error) {
	if strings.Contains(t.Name(), "search") || t.Name() == launcher.BotConfiguredSearchToolName {
		t.model.mu.Lock()
		t.model.searchInvocations++
		t.model.mu.Unlock()
		return nil, fmt.Errorf("browser-only acceptance unexpectedly invoked %s", t.Name())
	}
	result, err := t.browserAcceptanceRunnable.Run(ctx, args)
	if err == nil {
		t.model.mu.Lock()
		observeErr := t.model.observe(result)
		if t.Name() == "browser_take_screenshot" {
			raw, _ := json.Marshal(result["artifact"])
			var receipt common.GeneratedArtifactReceipt
			if err := json.Unmarshal(raw, &receipt); err != nil || receipt.ArtifactID == "" {
				observeErr = fmt.Errorf("missing production saved receipt: %s", raw)
			} else {
				if t.model.originalSHA == "" || receipt.SHA256 != t.model.originalSHA || receipt.SizeBytes != int64(t.model.imageBytes) {
					observeErr = fmt.Errorf("production receipt differs from original producer bytes")
				}
			}
		}
		t.model.mu.Unlock()
		if observeErr != nil {
			return result, observeErr
		}
	}
	return result, err
}

// browserAcceptanceProducerTool is installed inside Chat's scoped wrapper. Run
// therefore receives the final owner-bound, policy-guarded producer context.
type browserAcceptanceProducerTool struct {
	browserAcceptanceRunnable
	model *botChatBrowserAcceptanceModel
}

type browserAcceptanceObserverContext struct {
	tool.Context
	observed context.Context
}

func (c browserAcceptanceObserverContext) Value(key any) any { return c.observed.Value(key) }

func (t *browserAcceptanceProducerTool) Run(ctx tool.Context, args any) (map[string]any, error) {
	if t.model.captureLiveSandbox != nil {
		if err := t.model.captureLiveSandbox(); err != nil {
			return nil, fmt.Errorf("live sandbox evidence: %w", err)
		}
		t.model.mu.Lock()
		t.model.liveSandboxCaptured = true
		t.model.mu.Unlock()
	}
	t.model.mu.Lock()
	t.model.captureCount++
	t.model.mu.Unlock()
	observed := common.WithGeneratedImageObserver(ctx, func(data []byte, format string) {
		// Chain the observer on the actual final producer context: this is the
		// production agent image queue, not an inherited factory callback.
		common.ObserveGeneratedImage(ctx, data, format)
		cfg, actual, err := image.DecodeConfig(bytes.NewReader(data))
		t.model.mu.Lock()
		defer t.model.mu.Unlock()
		if err != nil || actual != format {
			return
		}
		t.model.originalSHA = fmt.Sprintf("%x", sha256.Sum256(data))
		t.model.imageBytes = len(data)
		t.model.imageFormat = format
		t.model.width = cfg.Width
		t.model.height = cfg.Height
		t.model.imageCaptured = true
	})
	return t.browserAcceptanceRunnable.Run(browserAcceptanceObserverContext{Context: ctx, observed: observed}, args)
}

// This test-only probe cannot be installed outside the owner rebinding boundary:
// an outer context observer is intentionally discarded by the production factory.
// Access only the pinned Chat executable field; keep its binding, dispatch,
// authorization and accounting unchanged and fail if the structure changes.
func installBrowserAcceptanceProducerObserver(t *testing.T, candidate tool.Tool, m *botChatBrowserAcceptanceModel) {
	t.Helper()
	v := reflect.ValueOf(candidate)
	if v.Kind() != reflect.Pointer || v.Elem().Type().PkgPath() != "github.com/SAP/astonish/pkg/launcher" || v.Elem().Type().Name() != "chatRuntimeTool" {
		t.Fatalf("screenshot acceptance requires the production scoped Chat wrapper, got %T", candidate)
	}
	field := v.Elem().FieldByName("chatRuntimeRunnable")
	if !field.IsValid() || field.Kind() != reflect.Interface || !field.CanAddr() {
		t.Fatal("production scoped screenshot executable structure changed")
	}
	writable := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem() // #nosec G103 -- test-only access to the checked production wrapper field; binding and policy remain unchanged.
	executable, ok := writable.Interface().(browserAcceptanceRunnable)
	if !ok {
		t.Fatal("production screenshot executable is not runnable")
	}
	if _, installed := executable.(*browserAcceptanceProducerTool); !installed {
		writable.Set(reflect.ValueOf(&browserAcceptanceProducerTool{browserAcceptanceRunnable: executable, model: m}))
	}
}

// Observe the real guarded screenshot result before progressive dispatch strips
// binary data. No tool result, authorization, backend or model is substituted.
func installBrowserAcceptanceImageCapture(t *testing.T, w *BotWorker, m *botChatBrowserAcceptanceModel) {
	t.Helper()
	// Retain a real open-web episode even though the ordinary owner message
	// does not ask for research. This isolates the old dispatch gate without
	// fabricating title confirmation, changing admission, or granting research.
	prepare := w.config.Prepare
	w.config.Prepare = func(ctx context.Context, req bot.RunRequest, scope *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
		r, err := prepare(ctx, req, scope)
		if err != nil {
			return r, err
		}
		episode, err := launcher.NewBotResearchEpisode(req.Run.ID, req.Run.SessionID.String(), launcher.BotResearchOpenWeb, nil)
		if err != nil {
			return r, err
		}
		r.Research = episode
		m.mu.Lock()
		m.researchEpisode = episode
		m.mu.Unlock()
		return r, nil
	}
	factory, err := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{
		LoadScope: w.loadScope, Prepare: w.prepareAuthorizedSchedules,
		ResolveContextWindow: func(ctx context.Context, llm model.LLM) int { return botModelContextWindow(ctx, llm) },
		WrapModel: func(ctx context.Context, llm model.LLM, budget execution.RunBudget) (model.LLM, error) {
			return provider.NewBudgetLLM(llm, budget, botModelBudgetOptions(llm, w.config.ModelOptions))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var capture func(*api.BotChatResources)
	capture = func(r *api.BotChatResources) {
		if r == nil {
			return
		}
		if r.Agent != nil && r.Agent.ToolIndex != nil {
			var main []tool.Tool
			var groups []*agent.ToolGroup
			for name, matches := range r.Agent.ToolIndex.ListAll() {
				group := &agent.ToolGroup{Name: name}
				for _, match := range matches {
					entry := r.Agent.ToolIndex.GetToolEntry(match.ToolName)
					candidate := entry.Tool
					if candidate.Name() == "browser_take_screenshot" {
						installBrowserAcceptanceProducerObserver(t, candidate, m)
					}
					if candidate.Name() == "browser_take_screenshot" || strings.Contains(candidate.Name(), "search") || candidate.Name() == launcher.BotConfiguredSearchToolName {
						candidate = &browserAcceptanceCaptureTool{browserAcceptanceRunnable: candidate.(browserAcceptanceRunnable), model: m}
					}
					if entry.IsMainTool {
						main = append(main, candidate)
					} else {
						group.Tools = append(group.Tools, candidate)
					}
				}
				groups = append(groups, group)
			}
			if err := r.Agent.ToolIndex.PrimeTools(t.Context(), main, groups); err != nil {
				t.Fatal(err)
			}
		}
		if worker := r.WorkerFactory; worker != nil {
			r.WorkerFactory = func(ctx context.Context, req api.BotEmployeeWorkerRequest) (*api.BotChatResources, error) {
				child, err := worker(ctx, req)
				capture(child)
				return child, err
			}
		}
	}
	adapter, err := api.NewBotChatRuntimeAdapter(func(ctx context.Context, req bot.RunRequest) (*api.BotChatResources, error) {
		r, err := factory(ctx, req)
		capture(r)
		return r, err
	})
	if err != nil {
		t.Fatal(err)
	}
	w.runtime = botMeteredRuntime{Runtime: adapter}
}

type browserAcceptanceRegressionContext struct {
	tool.Context
	lifetime context.Context
}

func (c browserAcceptanceRegressionContext) ToolConfirmation() *toolconfirmation.ToolConfirmation {
	return nil
}
func (c browserAcceptanceRegressionContext) Deadline() (time.Time, bool) {
	return c.lifetime.Deadline()
}
func (c browserAcceptanceRegressionContext) Value(key any) any     { return c.lifetime.Value(key) }
func (c browserAcceptanceRegressionContext) Err() error            { return c.lifetime.Err() }
func (c browserAcceptanceRegressionContext) Done() <-chan struct{} { return c.lifetime.Done() }
func (c browserAcceptanceRegressionContext) SessionID() string     { return "observer-regression" }

type browserAcceptanceRegressionBinding struct{ owner context.Context }

func (b browserAcceptanceRegressionBinding) Bind(context.Context) (context.Context, error) {
	return b.owner, nil
}

type browserAcceptanceRegressionSink struct{ common.GeneratedArtifactSink }

func testBotChatBrowserAcceptanceProducerObserver(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	m := &botChatBrowserAcceptanceModel{}
	productionCalls := 0
	var productionBytes []byte
	sink := &browserAcceptanceRegressionSink{}
	owner := common.WithGeneratedImageObserver(common.WithGeneratedArtifactSink(t.Context(), sink), func(raw []byte, format string) {
		productionCalls++
		productionBytes = append([]byte(nil), raw...)
		if format != "png" {
			t.Fatal("production observer format changed")
		}
	})
	producer, err := functiontool.New(functiontool.Config{Name: "browser_take_screenshot", Description: "producer protocol fixture"}, func(ctx tool.Context, _ struct{}) (map[string]any, error) {
		if common.GeneratedArtifactSinkFromContext(ctx) != sink {
			t.Fatal("production sink replaced")
		}
		common.ObserveGeneratedImage(ctx, data.Bytes(), "png")
		return map[string]any{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := launcher.NewScopedChatRuntime(t.Context(), launcher.ChatRuntimeDependencies{
		Config: &launcher.ChatFactoryConfig{AppConfig: &config.AppConfig{}}, LLM: provider.NewPlaceholderLLM(), Sessions: session.InMemoryService(),
		Catalog: &launcher.ChatCatalog{MainThreadTools: []tool.Tool{producer}},
	}, launcher.ChatRuntimeHooks{Context: browserAcceptanceRegressionBinding{owner: owner}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Cleanup)
	candidate := runtime.ChatAgent.ToolIndex.GetToolEntry("browser_take_screenshot").Tool
	installBrowserAcceptanceProducerObserver(t, candidate, m)
	ambientCalls := 0
	incoming := common.WithGeneratedImageObserver(t.Context(), func([]byte, string) { ambientCalls++ })
	_, err = candidate.(browserAcceptanceRunnable).Run(browserAcceptanceRegressionContext{lifetime: incoming}, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !m.imageCaptured || m.originalSHA != fmt.Sprintf("%x", sha256.Sum256(data.Bytes())) || m.imageBytes != data.Len() || m.width != 2 || m.height != 3 {
		t.Fatalf("original producer observation lost across owner rebinding: captured=%t sha=%q bytes=%d dimensions=%dx%d", m.imageCaptured, m.originalSHA, m.imageBytes, m.width, m.height)
	}
	if m.captureCount != 1 {
		t.Fatalf("actual bound producer capture count=%d want=1", m.captureCount)
	}
	if productionCalls != 1 || !bytes.Equal(productionBytes, data.Bytes()) || ambientCalls != 0 {
		t.Fatalf("observer chaining changed: production=%d ambient=%d exactBytes=%t", productionCalls, ambientCalls, bytes.Equal(productionBytes, data.Bytes()))
	}
}
