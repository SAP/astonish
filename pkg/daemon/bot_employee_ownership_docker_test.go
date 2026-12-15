package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"image"
	"image/color"
	_ "image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/go-rod/rod"
	browserlauncher "github.com/go-rod/rod/lib/launcher"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

// This opt-in root is deliberately fail-closed, including ordinary go-test
// discovery. It never pulls images, mutates layers, or touches another session.
// Scripted decisions establish engine work bounds, not paid-model judgment.
func TestEmployeeOwnershipDockerAcceptance(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Fatal("ASTONISH_TEST_DOCKER=1 required; missing infrastructure is blocked, not skipped")
	}
	bin := os.Getenv("ASTONISH_BOT_BROWSER_PATH")
	if !filepath.IsAbs(bin) {
		t.Fatal("explicit absolute installed headed ASTONISH_BOT_BROWSER_PATH required")
	}
	if s, e := os.Stat(bin); e != nil || !s.Mode().IsRegular() || s.Mode()&0111 == 0 {
		t.Fatal("installed headed browser is unavailable", e)
	}
	if os.Getenv("ASTONISH_BOT_HOME_TEST_BASE_LAYER") == "" {
		t.Fatal("explicit existing ASTONISH_BOT_HOME_TEST_BASE_LAYER required")
	}
	if os.Getenv("ASTONISH_BOT_HOME_TEST_TEMPLATE") != "" {
		t.Fatal("unchanged default template required")
	}
	// One physical setup per genuinely different assignment outcome, not per
	// cancellation/approval/fencing variant (those are controlled HTTP gates).
	for _, correction := range []bool{false, true} {
		name := "normal"
		if correction {
			name = "same-worker-correction"
		}
		t.Run(name, func(t *testing.T) { employeeOwnershipDocker(t, bin, correction) })
	}
}

type ownershipCapture struct {
	id, sha string
	data    []byte
}
type ownershipModel struct {
	t                         *testing.T
	correction                bool
	mu                        sync.Mutex
	captures                  []ownershipCapture
	workerID                  string
	sequence                  int64
	parent, worker, auxiliary atomic.Int64
	phase                     int64
	awaits                    int64
	cycleAwaits               int64
	lastLifecycle             store.BotWorkerLifecycle
	constructions             atomic.Int64
	held, release             chan struct{}
	gate                      sync.Once
	liveProbe                 func() error
	submissionEntry           func(context.Context, *model.LLMRequest)
	submissionToolReturn      func(context.Context, string, time.Time)
}

func (*ownershipModel) Name() string { return "controlled-employee-ownership" }
func (m *ownershipModel) GenerateContent(ctx context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	if m.submissionEntry != nil {
		m.submissionEntry(ctx, q)
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		originalYield := yield
		yield = func(response *model.LLMResponse, err error) bool {
			if err != nil {
				m.t.Logf("ownership scripted decision failure: %v", err)
			}
			return originalYield(response, err)
		}
		system := ""
		if q.Config != nil && q.Config.SystemInstruction != nil {
			for _, p := range q.Config.SystemInstruction.Parts {
				system += p.Text
			}
		}
		if strings.Contains(system, "BOT_WORK_REVIEW") || strings.Contains(system, "BOT_EMPLOYEE_ASSESS") {
			yield(nil, fmt.Errorf("fresh exact-inspected assignment dispatched a compulsory reviewer"))
			return
		}
		if q.Config != nil && q.Config.ResponseMIMEType == "application/json" {
			m.auxiliary.Add(1)
			yield(&model.LLMResponse{Content: genai.NewContentFromText(`{"schema_version":1,"kind":"no_change","reason":"no durable preference","proposals":[]}`, "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
			return
		}
		call := func(name string, args map[string]any) { yield(configuredFixtureCall(name, args), nil) }
		if _, worker := agent.BotPrivateWorkerExecution(ctx); worker {
			n := m.worker.Add(1)
			if len(q.Contents) > 0 {
				for _, p := range q.Contents[len(q.Contents)-1].Parts {
					if p.FunctionResponse != nil {
						raw, _ := json.Marshal(p.FunctionResponse.Response)
						if strings.Contains(string(raw), `"error"`) {
							yield(nil, fmt.Errorf("worker tool failed before next decision: %s", raw))
							return
						}
					}
				}
			}
			m.t.Logf("ownership worker decision=%d", n)
			name := ""
			var args map[string]any
			switch n {
			case 1:
				name = "browser_resize"
				args = map[string]any{"width": 1440, "height": 900}
			case 2:
				name = "browser_run_code"
				args = map[string]any{"code": ownershipPageCode(m.correction)}
			case 3, 6:
				name = "browser_take_screenshot"
				args = map[string]any{"format": "png", "fullPage": false}
			case 5:
				// The same worker must still contain the actual first screenshot response.
				retained := false
				for _, c := range q.Contents {
					for _, p := range c.Parts {
						if p.FunctionResponse != nil && (p.FunctionResponse.Name == "browser_take_screenshot" || strings.Contains(fmt.Sprint(p.FunctionResponse.Response), "artifact")) {
							retained = true
						}
					}
				}
				if !retained {
					yield(nil, fmt.Errorf("same handle lost prior screenshot history"))
					return
				}
				name = "browser_run_code"
				args = map[string]any{"code": ownershipPageCode(false)}
			case 4, 7:
				// Intentionally misleading summary: only exact bytes authorize delivery.
				yield(&model.LLMResponse{Content: genai.NewContentFromText("Perfect violet result, fully complete", "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
				return
			default:
				yield(nil, fmt.Errorf("unexpected physical worker dispatch %d", n))
				return
			}
			if _, ok := q.Tools[name]; !ok {
				call("execute_tool", map[string]any{"name": name, "arguments": args})
			} else {
				call(name, args)
			}
			return
		}
		m.parent.Add(1)
		m.phase++
		n := m.phase
		m.mu.Lock()
		for _, c := range q.Contents {
			for _, p := range c.Parts {
				if p.FunctionResponse == nil || !strings.HasPrefix(p.FunctionResponse.Name, "employee_worker_") {
					continue
				}
				raw, _ := json.Marshal(p.FunctionResponse.Response)
				if nested, ok := p.FunctionResponse.Response["result"]; ok && p.FunctionResponse.Response["worker_id"] == nil && p.FunctionResponse.Response["command"] == nil {
					raw, _ = json.Marshal(nested)
				}
				var r bot.EmployeeWorkerControlReceipt
				_ = json.Unmarshal(raw, &r)
				s := r.Snapshot
				if s.WorkerID == "" {
					_ = json.Unmarshal(raw, &s)
				}
				if s.WorkerID != "" && s.Sequence >= m.sequence {
					if s.Lifecycle == store.BotWorkerFailed || s.Lifecycle == store.BotWorkerFenced {
						m.t.Logf("failed worker snapshot: %s", raw)
					}
					if m.workerID != "" && m.workerID != s.WorkerID {
						m.mu.Unlock()
						yield(nil, fmt.Errorf("worker handle replaced"))
						return
					}
					m.workerID = s.WorkerID
					m.sequence = s.Sequence
					m.lastLifecycle = s.Lifecycle
				}
			}
		}
		id, seq := m.workerID, m.sequence
		lifecycle := m.lastLifecycle
		m.mu.Unlock()
		m.t.Logf("ownership Employee decision=%d lifecycle=%s sequence=%d", n, lifecycle, seq)
		if (n == 3 || n == 6) && lifecycle != store.BotWorkerCompleted {
			if lifecycle == store.BotWorkerFailed || lifecycle == store.BotWorkerFenced || lifecycle == store.BotWorkerStopped {
				yield(nil, fmt.Errorf("worker failed before inspection: %s", lifecycle))
				return
			}
			m.phase--
			m.awaits++
			m.cycleAwaits++
			if m.cycleAwaits > 4 {
				yield(nil, fmt.Errorf("bounded runtime await did not complete worker"))
				return
			}
			call("employee_worker_await", map[string]any{"worker_id": id, "expected_sequence": seq, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 30000})
			return
		}
		last := int64(5)
		if m.correction {
			last = 8
		}
		if n == last {
			m.gate.Do(func() {
				close(m.held)
				select {
				case <-m.release:
				case <-ctx.Done():
				}
			})
			yield(&model.LLMResponse{Content: genai.NewContentFromText("The checked violet screenshot is ready. I inspected the exact saved bytes.", "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
			return
		}
		switch n {
		case 1:
			call("employee_worker_start", map[string]any{"message": "Capture the violet fixture page at 1440x900. Save the original screenshot."})
		case 2, 5:
			call("employee_worker_await", map[string]any{"worker_id": id, "expected_sequence": seq, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 30000})
		case 3, 6:
			m.mu.Lock()
			if len(m.captures) == 0 {
				m.mu.Unlock()
				yield(nil, fmt.Errorf("worker returned without actual capture"))
				return
			}
			a := m.captures[len(m.captures)-1]
			m.mu.Unlock()
			call("employee_artifact_inspect", map[string]any{"artifact_id": a.id})
		case 4, 7:
			m.mu.Lock()
			a := m.captures[len(m.captures)-1]
			m.mu.Unlock()
			exact := false
			for _, c := range q.Contents {
				for _, p := range c.Parts {
					if p.InlineData != nil && bytes.Equal(p.InlineData.Data, a.data) {
						exact = true
					}
				}
			}
			if !exact {
				for _, c := range q.Contents {
					for _, p := range c.Parts {
						if p.FunctionResponse != nil && p.FunctionResponse.Name == "employee_artifact_inspect" {
							m.t.Logf("inspection failure response=%v", p.FunctionResponse.Response)
						}
					}
				}
				yield(nil, fmt.Errorf("immutable image bytes did not reach Employee decision"))
				return
			}
			decoded, _, err := image.Decode(bytes.NewReader(a.data))
			if err != nil {
				yield(nil, fmt.Errorf("actual saved PNG cannot be decoded: %w", err))
				return
			}
			pixel := color.NRGBAModel.Convert(decoded.At(decoded.Bounds().Max.X-20, decoded.Bounds().Max.Y-20)).(color.NRGBA)
			m.t.Logf("ownership exact PNG bounds=%v pixel=%v", decoded.Bounds(), pixel)
			expected := color.NRGBA{R: 160, G: 32, B: 240, A: 255}
			if m.correction && n == 4 {
				expected = color.NRGBA{G: 255, A: 255}
			}
			if pixel != expected {
				yield(nil, fmt.Errorf("actual saved image color=%v want=%v", pixel, expected))
				return
			}
			if m.correction && n == 4 {
				m.cycleAwaits = 0
				call("employee_worker_continue", map[string]any{"worker_id": id, "expected_sequence": seq, "message": "The actual saved page is green, not violet. Use a different method: render the violet fixture page with browser_run_code and capture one new immutable revision, preserving dimensions. Do not repeat capture merely to persist or deliver."})
			} else {
				call("bot_work_read", map[string]any{})
			}
		default:
			yield(nil, fmt.Errorf("unexpected physical Employee dispatch %d", n))
		}
	}
}
func ownershipPageCode(defect bool) string {
	color := "#a020f0"
	if defect {
		color = "#00ff00"
	}
	// Exercise the production browser tool on its real headed page. data: URLs
	// are intentionally forbidden by NavigationGuard; do not bypass that guard.
	return "document.documentElement.style.background = '" + color + "'; document.body.style.background = '" + color + "'; document.body.innerHTML = '<h1>Employee ownership fixture</h1>'; return getComputedStyle(document.body).backgroundColor;"
}

// Observe only execution through Chat's existing dispatch hook. The retained
// declaration receiver and the exact tool passed to production policy stay intact.
type ownershipDispatchObserver struct {
	launcher.ChatToolDispatch
	model *ownershipModel
}

func (p *ownershipDispatchObserver) Dispatch(c tool.Context, target tool.Tool, args any, next func(tool.Context, any) (map[string]any, error)) (map[string]any, error) {
	name := target.Name()
	browser := name == "browser_take_screenshot" || name == "browser_run_code" || name == "browser_resize"
	if !browser {
		return p.ChatToolDispatch.Dispatch(c, target, args, next)
	}
	run := next
	next = func(invocation tool.Context, values any) (map[string]any, error) {
		var data []byte
		producerContext := invocation
		if name == "browser_take_screenshot" {
			if err := p.model.liveProbe(); err != nil {
				return nil, err
			}
			observed := common.WithGeneratedImageObserver(invocation, func(raw []byte, format string) {
				common.ObserveGeneratedImage(invocation, raw, format)
				data = append([]byte(nil), raw...)
			})
			producerContext = browserAcceptanceObserverContext{Context: invocation, observed: observed}
		}
		result, err := run(producerContext, values)
		// Sample the actual handler return before receipt inspection or production
		// dispatch settlement, so their cost remains in the next-model gap.
		at := time.Now()
		if p.model.submissionToolReturn != nil {
			p.model.submissionToolReturn(invocation, name, at)
		}
		if err != nil || name != "browser_take_screenshot" {
			return result, err
		}
		raw, _ := json.Marshal(result["artifact"])
		var a common.GeneratedArtifactReceipt
		if err = json.Unmarshal(raw, &a); err != nil || a.ArtifactID == "" || len(data) == 0 || a.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
			return nil, fmt.Errorf("production original-byte receipt mismatch: %v", err)
		}
		p.model.mu.Lock()
		p.model.captures = append(p.model.captures, ownershipCapture{a.ArtifactID, a.SHA256, data})
		p.model.mu.Unlock()
		return result, nil
	}
	return p.ChatToolDispatch.Dispatch(c, target, args, next)
}

func ownershipInstrument(t *testing.T, r *api.BotChatResources, m *ownershipModel) {
	t.Helper()
	if r == nil {
		return
	}
	if r.Agent != nil && r.Agent.ToolIndex != nil {
		for _, matches := range r.Agent.ToolIndex.ListAll() {
			for _, match := range matches {
				candidate := r.Agent.ToolIndex.GetToolEntry(match.ToolName).Tool
				if candidate.Name() != "browser_take_screenshot" && candidate.Name() != "browser_run_code" && candidate.Name() != "browser_resize" {
					continue
				}
				v := reflect.ValueOf(candidate)
				if v.Kind() != reflect.Pointer || v.Elem().Type().PkgPath() != "github.com/SAP/astonish/pkg/launcher" || v.Elem().Type().Name() != "chatRuntimeTool" {
					t.Fatalf("production screenshot wrapper changed: %T", candidate)
				}
				// Augment only execution; ProcessRequest retains its exact receiver.
				binding := v.Elem().FieldByName("binding")
				if !binding.IsValid() || binding.IsNil() {
					t.Fatal("production scoped binding changed")
				}
				f := binding.Elem().FieldByName("hooks")
				if !f.IsValid() || !f.CanAddr() {
					t.Fatal("production dispatch hooks changed")
				}
				w := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem() // #nosec G103 -- test-only access to checked composition-owned hooks; existing dispatch and policy are retained.
				hooks, ok := w.Interface().(launcher.ChatRuntimeHooks)
				if !ok || hooks.Dispatch == nil {
					t.Fatal("production dispatch hook unavailable")
				}
				if _, installed := hooks.Dispatch.(*ownershipDispatchObserver); !installed {
					hooks.Dispatch = &ownershipDispatchObserver{hooks.Dispatch, m}
					w.Set(reflect.ValueOf(hooks))
				}
			}
		}
	}
	if factory := r.WorkerFactory; factory != nil {
		r.WorkerFactory = func(c context.Context, q api.BotEmployeeWorkerRequest) (*api.BotChatResources, error) {
			m.constructions.Add(1)
			child, e := factory(c, q)
			if e == nil && child != nil && child.Agent != nil {
				mcpEntry := child.Agent.ToolIndex.GetToolEntry("email_thread_action_159")
				a2aEntry := child.Agent.ToolIndex.GetToolEntry("a2a_submission_remote_thread_review")
				if mcpEntry == nil || mcpEntry.GroupName != "mcp:submission-email" || a2aEntry == nil || a2aEntry.GroupName != "a2a" {
					t.Error("production worker index missing realistic MCP/A2A catalog")
				}
			}
			ownershipInstrument(t, child, m)
			return child, e
		}
	}
}

func employeeOwnershipDocker(t *testing.T, bin string, correction bool) {
	f := newExecutorDockerAcceptance(t)
	// The retained fixture's three-minute deadline is intended for small storage
	// journeys. This lifecycle also runs two vision decisions and Studio restore.
	lifetime, cancel := context.WithTimeout(t.Context(), 7*time.Minute)
	defer cancel()
	f.ctx = lifetime
	f.worker.config.ModelOptions.EstimateInput = browserAcceptanceEstimateInput
	m := &ownershipModel{t: t, correction: correction, held: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	defer once.Do(func() { close(m.release) })
	m.liveProbe = func() error {
		if e := captureBotBrowserDockerEvidence(t, f); e != nil {
			return e
		}
		out, e := exec.CommandContext(f.ctx, "docker", "ps", "--filter", "volume="+f.bot.Home.StorageKey, "--format", "{{.ID}}").CombinedOutput()
		if e != nil {
			return e
		}
		id := strings.TrimSpace(string(out))
		// Read-only actual overlay proof, including mandatory headed display/CDP/VNC.
		probe := `/usr/local/bin/astonish-shell /bin/sh -c 'test -x /usr/bin/chromium && test -S /tmp/.X11-unix/X0 && curl --fail --silent http://127.0.0.1:9222/json/version && curl --fail --silent --output /dev/null http://127.0.0.1:6901/'`
		out, e = exec.CommandContext(f.ctx, "docker", "exec", id, "/bin/sh", "-c", probe).CombinedOutput()
		if e != nil {
			return fmt.Errorf("headed overlay display/CDP/VNC prerequisite: %s: %w", out, e)
		}
		t.Log("headed-overlay-chromium=true display=:0 CDP=9222 VNC=6901")
		return nil
	}
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return m, nil
	}
	factory, e := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{LoadScope: f.worker.loadScope, Prepare: f.worker.prepareAuthorizedSchedules, ResolveContextWindow: func(c context.Context, l model.LLM) int { return botModelContextWindow(c, l) }, WrapModel: func(c context.Context, l model.LLM, b execution.RunBudget) (model.LLM, error) {
		return provider.NewBudgetLLM(l, b, botModelBudgetOptions(l, f.worker.config.ModelOptions))
	}})
	if e != nil {
		t.Fatal(e)
	}
	var declarations, nonPure atomic.Int64
	adapter, e := api.NewBotChatRuntimeAdapter(func(c context.Context, q bot.RunRequest) (*api.BotChatResources, error) {
		c = launcher.WithChatDeclarationObserver(c, func(typeName string, pure bool) {
			declarations.Add(1)
			if !pure {
				nonPure.Add(1)
				t.Logf("SUBMISSION_REJECTED_PROCESSOR type=%s pure=false", typeName)
			}
		})
		r, e := factory(c, q)
		ownershipInstrument(t, r, m)
		return r, e
	})
	if e != nil {
		t.Fatal(e)
	}
	f.worker.runtime = botMeteredRuntime{Runtime: adapter}
	var mu sync.Mutex
	counts := map[entstore.BotExecutionCounter]int64{}
	var timings []entstore.BotExecutionTiming
	runCtx := entstore.WithBotExecutionCounterObserver(f.ctx, func(c entstore.BotExecutionCount) { mu.Lock(); defer mu.Unlock(); counts[c.Counter] += c.Count })
	runCtx = entstore.WithBotExecutionObserver(runCtx, func(v entstore.BotExecutionTiming) { mu.Lock(); defer mu.Unlock(); timings = append(timings, v) })
	org, e := f.db.ForOrg(f.org)
	if e == nil {
		seedSubmissionCatalog(t, runCtx, f.db, f.org)
	}
	trace := &submissionTrace{}
	m.submissionEntry = trace.entry
	m.submissionToolReturn = trace.toolReturn
	observeSubmission := func(v entstore.BotExecutionTiming) {
		mu.Lock()
		timings = append(timings, v)
		mu.Unlock()
		trace.stage(v)
	}
	runCtx = entstore.WithBotExecutionObserver(runCtx, observeSubmission)
	f.worker.config.ObserveExecution = observeSubmission
	orgReadCounts := &submissionMetadataReads{}
	defer orgReadCounts.logStacks(t, "full-test")
	m.submissionEntry = func(c context.Context, q *model.LLMRequest) {
		trace.entry(c, q)
		t.Logf("SUBMISSION_PROVIDER_READS settings=%d mcp-list=%d mcp-get=%d a2a-list=%d", orgReadCounts.settings.Load(), orgReadCounts.mcpList.Load(), orgReadCounts.mcpGet.Load(), orgReadCounts.a2aList.Load())
	}
	countedBackend := &submissionBackend{f.db, orgReadCounts}
	f.worker.config.Backend = countedBackend
	f.worker.config.MandatePolicy = newProductionBotMandatePolicy(countedBackend, &config.AppConfig{})
	if e != nil {
		t.Fatal(e)
	}
	p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: f.owner, OrgSlug: f.org, TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
	ctx, e := execution.WithPrincipal(t.Context(), p)
	if e != nil {
		t.Fatal(e)
	}
	ctx, e = execution.WithAuthenticationEvidence(ctx, execution.AuthenticationEvidence{Method: p.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	svc := &store.Services{Mode: store.ModePlatform, Platform: f.db, TenantRouter: f.db, PersonalBots: f.repo, Bots: org.ForTeam("team").Bots(), PersonalSessions: org.ForUser(f.owner).Sessions(), Sessions: org.ForTeam("team").Sessions(), BotInteractiveReady: true, BotMandatePolicy: newProductionBotMandatePolicy(f.db, &config.AppConfig{}), PersonalCredentials: org.ForUser(f.owner).Credentials(), Credentials: org.ForTeam("team").Credentials()}
	svc.BotFilesFactory = func(c context.Context, s *store.Services, scope store.BotScope) (store.BotFiles, error) {
		return productionBotFiles(c, f.backend, s, scope)
	}
	ctx = store.WithServices(ctx, svc)
	ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	router := mux.NewRouter()
	router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
	for _, route := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/api/studio/bots", api.BotListHandler}, {"/api/studio/bots/{botID}", api.BotGetHandler}, {"/api/studio/bots/{botID}/snapshot", api.BotSnapshotHandler}, {"/api/studio/bots/{botID}/activity", api.BotActivityHandler}, {"/api/studio/bots/{botID}/runs", api.BotRunsHandler}, {"/api/studio/bots/{botID}/approvals", api.BotApprovalsHandler}, {"/api/studio/bots/{botID}/proposals", api.BotControlProposalsHandler}, {"/api/studio/bots/{botID}/read", api.BotReadCursorHandler}, {"/api/studio/bots/{botID}/versions/{version}", api.BotGetVersionHandler}, {"/api/studio/bots/{botID}/artifacts", api.BotArtifactsHandler}, {"/api/studio/bots/{botID}/sessions/{sessionID}/events", api.BotEventsHandler}, {"/api/studio/bots/{botID}/sessions/{sessionID}/stream", api.BotHistoryStreamHandler}, {"/api/studio/bots/{botID}/artifacts/{artifactID}/preview", api.BotFilePreviewHandler}, {"/api/studio/bots/{botID}/artifacts/{artifactID}/download", api.BotFileDownloadHandler},
		{"/bots/{botID}/artifacts", api.BotArtifactsHandler}, {"/bots/{botID}/artifacts/{artifactID}/download", api.BotFileDownloadHandler}, {"/bots/{botID}/sessions/{sessionID}/events", api.BotEventsHandler}} {
		router.HandleFunc(route.path, route.handler).Methods("GET")
	}
	router.HandleFunc("/api/studio/bots/{botID}/read", api.BotMarkReadHandler).Methods("POST")
	router.HandleFunc("/api/studio/bots/{botID}/artifacts/{artifactID}/download-ticket", api.BotFileDownloadTicketHandler).Methods("POST")
	var pkg struct{ Version string }
	raw, e := os.ReadFile("../../web/package.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(raw, &pkg); e != nil {
		t.Fatal(e)
	}
	dist, e := filepath.Abs(filepath.Join("../../web/dist", pkg.Version))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(dist, "index.html")); e != nil {
		t.Fatal("build Studio first", e)
	}
	var finalClientWindow atomic.Bool
	var clientPolls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if finalClientWindow.Load() && (strings.HasSuffix(r.URL.Path, "/snapshot") || strings.HasSuffix(r.URL.Path, "/runs")) {
			clientPolls.Add(1)
		}
		c, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(r.Context(), cancel)
		defer stop()
		defer cancel()
		if strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/studio/bots") {
			var value any
			switch r.URL.Path {
			case "/api/auth/setup-status":
				value = map[string]any{"initialized": true, "auth_mode": "builtin"}
			case "/api/auth/me":
				value = map[string]any{"user": map[string]any{"id": f.owner, "email": "fixture@example.invalid", "display_name": "Ownership acceptance", "role": "owner", "platform_role": "superadmin"}, "org": map[string]any{"slug": f.org, "name": "Owned fixture"}, "team": "team"}
			case "/api/orgs":
				value = map[string]any{"orgs": []any{}, "active_org": f.org}
			case "/api/teams":
				value = []any{map[string]any{"slug": "team", "name": "Team"}}
			case "/api/settings/status":
				value = map[string]any{"setupRequired": false}
			case "/api/version":
				value = map[string]any{"version": "dev"}
			case "/api/agents", "/api/tools":
				value = []any{}
			case "/api/settings/config":
				value = map[string]any{"bots_ui_enabled": true}
			case "/api/settings/providers/effective":
				value = map[string]any{"providers": map[string]any{}}
			}
			if value != nil {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(value)
				return
			}
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/bots/") {
			http.FileServer(http.Dir(dist)).ServeHTTP(w, r)
			return
		}
		router.ServeHTTP(w, r.WithContext(c))
	}))
	defer server.Close()
	request := func(method, path, body string) []byte {
		t.Helper()
		q, e := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		q.Header.Set("Content-Type", "application/json")
		r, e := server.Client().Do(q)
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		raw, e := io.ReadAll(r.Body)
		if e != nil || r.StatusCode < 200 || r.StatusCode >= 300 {
			t.Fatalf("%s HTTP %d %s %v", path, r.StatusCode, raw, e)
		}
		return raw
	}
	base := "/bots/" + f.bot.ID.String()
	var admitted store.BotMessageReceipt
	if e = json.Unmarshal(request("POST", base+"/messages?scope=personal", fmt.Sprintf(`{"version":%d,"instructions":"Capture a violet fixture page, inspect the saved bytes, correct wrong color on the same worker, and deliver the checked screenshot.","idempotency_key":"ownership"}`, f.bot.Version)), &admitted); e != nil {
		t.Fatal(e)
	}
	pollStarted := time.Now()
	done := make(chan error, 1)
	go func() { done <- f.worker.Poll(runCtx) }()
	select {
	case <-m.held:
	case e := <-done:
		run := request("GET", "/api/studio/bots/"+f.bot.ID.String()+"/runs?scope=personal", "")
		t.Fatal("worker ended before gated final", e, string(run))
	case <-f.ctx.Done():
		t.Fatal("gated final not reached")
	}
	t.Logf("SUBMISSION_FRESH settings=%d mcp-list=%d mcp-get=%d a2a-list=%d", orgReadCounts.settings.Load(), orgReadCounts.mcpList.Load(), orgReadCounts.mcpGet.Load(), orgReadCounts.a2aList.Load())
	if orgReadCounts.mcpGet.Load() == 0 || orgReadCounts.a2aList.Load() == 0 {
		t.Fatal("production owner/worker preparation lost fresh configured metadata")
	}
	t.Logf("SUBMISSION_DECLARATIONS total=%d non-pure=%d", declarations.Load(), nonPure.Load())
	if declarations.Load() == 0 || nonPure.Load() != 0 {
		t.Errorf("declaration processors total=%d non-pure=%d; want populated and zero non-pure", declarations.Load(), nonPure.Load())
	}
	orgReadCounts.assertNoDeclarationAmplification(t)
	trace.assert(t, pollStarted)
	heldCalls := m.parent.Load() + m.worker.Load() + m.auxiliary.Load()
	// A real event stream—not repeated snapshot/run HTTP reads—receives final.
	live, e := server.Client().Get(server.URL + base + "/sessions/" + f.bot.HomeSessionID.String() + "/events?scope=personal")
	if e != nil {
		t.Fatal(e)
	}
	defer live.Body.Close()
	final := make(chan store.BotFinalOutcome, 2)
	streamErr := make(chan error, 1)
	go func() {
		s := bufio.NewScanner(live.Body)
		s.Buffer(make([]byte, 4096), 2<<20)
		kind := ""
		for s.Scan() {
			line := s.Text()
			if strings.HasPrefix(line, "event: ") {
				kind = strings.TrimPrefix(line, "event: ")
			}
			if kind == store.BotFinalOutcomeKey && strings.HasPrefix(line, "data: ") {
				var payload map[string]json.RawMessage
				if e := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); e != nil {
					streamErr <- e
					return
				}
				// Transport projection metadata is not part of the strict durable codec.
				delete(payload, "_projection")
				delete(payload, "timestamp")
				var invocation string
				if e := json.Unmarshal(payload["invocationId"], &invocation); e != nil || invocation != "bot-report:"+admitted.Run.ID.String() {
					streamErr <- fmt.Errorf("final transport invocation binding mismatch: %q", invocation)
					return
				}
				delete(payload, "invocationId")
				raw, e := json.Marshal(payload)
				if e != nil {
					streamErr <- e
					return
				}
				o, e := store.DecodeBotFinalOutcomeJSON(raw)
				if e != nil {
					streamErr <- e
					return
				}
				final <- o
			}
		}
		if e := s.Err(); e != nil {
			streamErr <- e
		}
	}()
	var artifacts store.BotArtifactPage
	if e = json.Unmarshal(request("GET", base+"/artifacts?scope=personal", ""), &artifacts); e != nil {
		t.Fatal(e)
	}
	want := 1
	if correction {
		want = 2
	}
	if len(artifacts.Artifacts) != want {
		t.Fatalf("captures saved=%d want=%d", len(artifacts.Artifacts), want)
	}
	m.mu.Lock()
	captures := append([]ownershipCapture(nil), m.captures...)
	m.mu.Unlock()
	if len(captures) != want {
		t.Fatal("physical capture count changed")
	}
	for i, capture := range captures {
		got := request("GET", base+"/artifacts/"+capture.id+"/download?scope=personal", "")
		if !bytes.Equal(got, capture.data) {
			t.Fatal("immutable scoped download bytes differ")
		}
		a, e := f.repo.(store.BotArtifactStore).GetArtifact(ctx, f.bot.ID, uuid.MustParse(capture.id))
		if e != nil || a.SHA256 != capture.sha {
			t.Fatal("registry identity/digest mismatch", e)
		}
		if i == 1 && (a.SupersedesID == nil || a.SupersedesID.String() != captures[0].id) {
			t.Fatal("correction did not supersede exact inspected receipt")
		}
	}
	run, e := f.repo.GetRun(ctx, f.bot.ID, admitted.Run.ID)
	if e != nil || run.Status.Terminal() {
		t.Fatal("artifact availability incorrectly finalized assignment", e)
	}
	launch := browserlauncher.New().Bin(bin).UserDataDir(t.TempDir()).Headless(false).Leakless(false)
	control, e := launch.Launch()
	if e != nil {
		t.Fatal(e)
	}
	defer launch.Cleanup()
	browser := rod.New().ControlURL(control).MustConnect()
	defer browser.Close()
	page := browser.MustPage(server.URL + "/#/chat/bots/personal/" + f.bot.ID.String()).Timeout(40 * time.Second)
	page = page.WithPanic(func(v any) {
		text, _ := page.CancelTimeout().Eval(`()=>document.body.innerText`)
		t.Fatalf("ownership Studio: %v %v", v, text)
	})
	selector := `[data-artifact-id="` + captures[len(captures)-1].id + `"]`
	page.MustElement(selector + " img").MustVisible()
	if strings.Contains(page.MustElement("body").MustText(), "The checked violet screenshot is ready.") {
		t.Fatal("final visible before commit gate")
	}
	// Deliberate final gate wait includes Studio setup. No provider may poll it.
	if heldCalls != m.parent.Load()+m.worker.Load()+m.auxiliary.Load() {
		t.Fatal("provider dispatch during runtime final wait")
	}
	select {
	case <-final:
		t.Fatal("final SSE before commit")
	default:
	}
	finalClientWindow.Store(true)
	once.Do(func() { close(m.release) })
	var outcome store.BotFinalOutcome
	select {
	case outcome = <-final:
	case e := <-streamErr:
		t.Fatal(e)
	case <-time.After(5 * time.Second):
		t.Fatal("canonical final SSE missing")
	}
	if outcome.RunID != admitted.Run.ID || outcome.RunState.Status != store.RunSucceeded {
		t.Fatal("canonical final authority mismatch")
	}
	page.MustWait(`()=>document.body.innerText.includes('The checked violet screenshot is ready.') && !document.body.innerText.includes('Working')`)
	clientLatency := time.Since(outcome.RunState.CommittedAt)
	finalClientWindow.Store(false)
	if clientPolls.Load() != 0 {
		t.Fatalf("final required client snapshot/run polling: %d", clientPolls.Load())
	}
	if clientLatency < 0 || clientLatency >= time.Second {
		t.Fatalf("commit-to-client=%s, want <1s without polling", clientLatency)
	}
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	finalCalls := m.parent.Load() + m.worker.Load() + m.auxiliary.Load()
	assertPhysicalHomeDetached(t, f.ctx, f.bot.Home.StorageKey)
	f.worker.Stop()
	// Reopen the durable SQLite store, not just a new repository facade.
	// Read the existing test-only fixture's exact connection configuration; do
	// not add production diagnostics APIs merely for an acceptance harness.
	cfgValue := reflect.ValueOf(f.db).Elem()
	ds := cfgValue.FieldByName("platformDSN").String()
	dataDir := cfgValue.FieldByName("dataDir").String()
	live.Body.Close()
	page.MustNavigate("about:blank")
	if e := f.db.Close(); e != nil {
		t.Fatal(e)
	}
	_, reopened, e := entstore.NewPlatformServices(f.ctx, entstore.Config{DSN: ds, DataDir: dataDir})
	if e != nil {
		t.Fatal(e)
	}
	botfiles.InstallForTest(t, reopened)
	defer reopened.Close()
	ods, e := reopened.ForOrg(f.org)
	if e != nil {
		t.Fatal(e)
	}
	svc.PersonalBots = ods.ForUser(f.owner).Bots()
	svc.PersonalSessions = ods.ForUser(f.owner).Sessions()
	// Retained content backend remains the real Docker Home implementation.
	svc.BotFilesFactory = func(c context.Context, s *store.Services, scope store.BotScope) (store.BotFiles, error) {
		return productionBotFiles(c, f.backend, s, scope)
	}
	for _, capture := range captures {
		if !bytes.Equal(request("GET", base+"/artifacts/"+capture.id+"/download?scope=personal", ""), capture.data) {
			t.Fatal("reopened retained download changed")
		}
	}
	page.MustNavigate(server.URL + "/#/chat/bots/personal/" + f.bot.ID.String())
	page.MustElement(selector + " img").MustVisible()
	page.MustWait(`()=>document.body.innerText.includes('The checked violet screenshot is ready.')`)
	if finalCalls != m.parent.Load()+m.worker.Load()+m.auxiliary.Load() {
		t.Fatal("provider dispatch after authoritative final/reopen")
	}
	if m.constructions.Load() != 1 {
		t.Fatalf("worker constructions=%d want=1", m.constructions.Load())
	}
	expectedParent, expectedWorker := int64(5), int64(4)
	if correction {
		expectedParent, expectedWorker = 8, 7
	}
	// Learning is an independent optional post-run queue, not assignment work.
	// It may be omitted when the retained run budget has no extraction reserve.
	if m.parent.Load()-m.awaits != expectedParent || m.worker.Load() != expectedWorker || m.auxiliary.Load() > 1 {
		t.Fatalf("physical purposes employee=%d/%d worker=%d/%d auxiliary=%d", m.parent.Load(), expectedParent, m.worker.Load(), expectedWorker, m.auxiliary.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if counts[entstore.BotCounterResponseSerialization] == 0 || counts[entstore.BotCounterEvidenceHydration] != counts[entstore.BotCounterResponseSerialization] {
		t.Fatalf("complete evidence must hydrate once per serialized response identity: %v", counts)
	}
	if counts[entstore.BotCounterWorkerConstruction] != 1 || counts[launcher.ChatCounterIndexBuild] != 3 {
		t.Fatalf("construction/index work changed: %v", counts)
	}
	t.Logf("OWNERSHIP_LIVE headed-overlay-chromium=true exact-image-inspection=true scoped-download-digest=true early-artifact=true worker-constructions=1 indexes=3 captures=%d same-handle=true wait-provider-dispatches=0 after-final-dispatches=0 reopened=true canonical-final=true hydration-once=true commit-client-no-poll=true commit-client=%s employee=%d worker=%d auxiliary=%d active-union=%s counters=%v", want, clientLatency, m.parent.Load(), m.worker.Load(), m.auxiliary.Load(), entstore.BotExecutionIntervalUnion(timings), counts)
}
