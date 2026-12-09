package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
)

// legacyScreenshotModel deliberately uses blocking employee_chat, not worker_start.
// Negative waits are actual browser responses; neither error text nor final prose
// may invent an effect receipt or replace inspection of the original saved image.
type legacyScreenshotModel struct {
	timingMu sync.Mutex
	timings  []struct {
		purpose string
		at      time.Time
	}
	t                            *testing.T
	capture                      *ownershipModel
	parent, worker, waitFailures int
	workerOnly                   bool
	inspected                    bool
}

func (*legacyScreenshotModel) Name() string { return "legacy-screenshot-recovery" }
func (m *legacyScreenshotModel) GenerateContent(ctx context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if q.Config != nil && q.Config.ResponseMIMEType == "application/json" {
			yield(configuredFixtureText(`{"schema_version":1,"kind":"no_change","reason":"no durable preference","proposals":[]}`), nil)
			return
		}
		m.recordAssignment("provider/review-start", time.Now())
		defer func() { m.recordAssignment("provider/review-return", time.Now()) }()
		call := func(name string, args map[string]any) {
			if _, ok := q.Tools[name]; !ok {
				yield(configuredFixtureCall("execute_tool", map[string]any{"name": name, "arguments": args}), nil)
			} else {
				yield(configuredFixtureCall(name, args), nil)
			}
		}
		if _, private := agent.BotPrivateWorkerExecution(ctx); private {
			m.worker++
			hook := agent.BotWorkerBoundaryFromContext(ctx)
			m.workerOnly = hook != nil && hook.WorkerOnly
			if len(q.Contents) > 0 {
				for _, p := range q.Contents[len(q.Contents)-1].Parts {
					if p.FunctionResponse != nil {
						raw, _ := json.Marshal(p.FunctionResponse.Response)
						if strings.Contains(string(raw), `"error"`) {
							if m.worker == 4 || m.worker == 5 || m.worker == 6 || m.worker == 7 {
								if p.FunctionResponse.Name != "browser_wait_for" {
									yield(nil, fmt.Errorf("unexpected fixture failure: %s", raw))
									return
								}
								m.t.Logf("actual joined wait failure: %s", raw)
							} else {
								yield(nil, fmt.Errorf("unexpected worker tool failure: %s", raw))
								return
							}
						}
					}
				}
			}
			if m.worker == 4 || m.worker == 5 || m.worker == 6 || m.worker == 7 {
				for _, content := range q.Contents {
					for _, part := range content.Parts {
						if part.FunctionResponse != nil {
							m.t.Logf("worker feedback decision=%d name=%s response=%v", m.worker, part.FunctionResponse.Name, part.FunctionResponse.Response)
						}
					}
				}
			}
			if m.worker == 4 || m.worker == 5 || m.worker == 6 || m.worker == 7 {
				found := false
				// Only the newest joined tool observation can discharge this wait;
				// earlier image-predicate errors must not stand in for the text wait.
				if len(q.Contents) == 0 {
					yield(nil, fmt.Errorf("missing joined browser wait observation at decision %d", m.worker))
					return
				}
				for _, content := range q.Contents[len(q.Contents)-1:] {
					for _, part := range content.Parts {
						if part.FunctionResponse != nil && part.FunctionResponse.Name == "browser_wait_for" {
							raw, _ := json.Marshal(part.FunctionResponse.Response)
							if strings.Contains(string(raw), "protected browser condition unavailable") && strings.Contains(string(raw), "context deadline exceeded") {
								found = true
							}
						}
					}
				}
				if !found {
					yield(nil, fmt.Errorf("missing actual browser wait failure at decision %d", m.worker))
					return
				}
				m.waitFailures++
			}
			switch m.worker {
			case 1:
				call("browser_navigate", map[string]any{"url": "https://example.com"})
			case 2:
				// Ensure the recorded main/image predicate fails specifically because
				// a dialog exists, rather than depending on example.com's content.
				call("browser_run_code", map[string]any{"code": `document.body.innerHTML = '<main><img src="data:image/svg+xml,%3Csvg xmlns=%22http://www.w3.org/2000/svg%22 width=%22200%22 height=%22200%22%3E%3C/svg%3E"></main><div role="dialog" hidden></div>'; return document.images.length;`})
			case 3:
				call("browser_wait_for", map[string]any{"expression": `document.querySelector('main') && Array.from(document.querySelectorAll('main img')).some(i=>i.complete && i.naturalWidth>0) && !document.querySelector('[role="dialog"]')`, "timeout": 20000})
			case 4:
				call("browser_wait_for", map[string]any{"expression": `document.readyState==='complete' && Array.from(document.images).filter(i=>i.complete && i.naturalWidth>100).length>3`, "timeout": 30000})
			case 5:
				// The incident's exact text predicate is false on the controlled page
				// (main has only an image), but must remain a recoverable observation.
				call("browser_wait_for", map[string]any{"expression": `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30)`, "timeout": 2000})
			case 6:
				// The exact spread/geometry predicate is false on this heading-free page.
				call("browser_wait_for", map[string]any{"expression": `document.readyState === 'complete' && [...document.querySelectorAll('h1,h2,h3')].some(e=>e.getBoundingClientRect().top < innerHeight && e.innerText.length>15)`, "timeout": 2000})
			case 7:
				call("browser_navigate", map[string]any{"url": "https://example.com"})
			case 8:
				call("browser_resize", map[string]any{"width": 1440, "height": 900})
			case 9:
				call("browser_run_code", map[string]any{"code": ownershipPageCode(false)})
			case 10:
				call("browser_take_screenshot", map[string]any{"format": "png", "fullPage": false})
			case 11:
				yield(configuredFixtureText("Saved the screenshot after four unavailable page waits."), nil)
			default:
				yield(nil, fmt.Errorf("unexpected worker decision %d", m.worker))
			}
			return
		}
		m.parent++
		switch m.parent {
		case 1:
			call("employee_chat", map[string]any{"message": "Navigate to example.com, wait for both recorded image predicates, the recorded main-link text predicate, and the recorded heading geometry predicate with bounded timeouts, recover by navigating again, render violet and save one screenshot. Return the saved receipt."})
		case 2:
			for _, c := range q.Contents {
				for _, p := range c.Parts {
					if p.FunctionResponse != nil && p.FunctionResponse.Name == "employee_chat" {
						raw, _ := json.Marshal(p.FunctionResponse.Response)
						m.t.Logf("legacy Send receipt: %s", raw)
						if strings.Contains(string(raw), `"failed"`) {
							yield(nil, fmt.Errorf("successful captured screenshot became failed legacy Send: %s", raw))
							return
						}
					}
				}
			}
			m.capture.mu.Lock()
			defer m.capture.mu.Unlock()
			if len(m.capture.captures) != 1 {
				yield(nil, fmt.Errorf("want one actual screenshot, got %d", len(m.capture.captures)))
				return
			}
			call("employee_artifact_inspect", map[string]any{"artifact_id": m.capture.captures[0].id})
		case 3:
			m.capture.mu.Lock()
			defer m.capture.mu.Unlock()
			for _, c := range q.Contents {
				for _, p := range c.Parts {
					if p.InlineData != nil && bytes.Equal(p.InlineData.Data, m.capture.captures[0].data) {
						m.inspected = true
					}
				}
			}
			if !m.inspected {
				yield(nil, fmt.Errorf("saved original image did not reach Employee inspection"))
				return
			}
			yield(configuredFixtureText("The inspected violet screenshot is ready."), nil)
		default:
			yield(nil, fmt.Errorf("unexpected Employee decision %d", m.parent))
		}
	}
}

func TestEmployeeLegacySendWaitScreenshotDocker(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Skip("explicit Docker opt-in required; skip is not acceptance")
	}
	f := newExecutorDockerAcceptance(t)
	f.worker.config.ModelOptions.EstimateInput = browserAcceptanceEstimateInput
	seedSubmissionCatalog(t, f.ctx, f.db, f.org)
	capture := &ownershipModel{t: t, liveProbe: func() error { return captureBotBrowserDockerEvidence(t, f) }}
	m := &legacyScreenshotModel{t: t, capture: capture}
	capture.submissionToolReturn = func(_ context.Context, name string, at time.Time) { m.recordAssignment("tool:"+name, at) }
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return m, nil
	}
	factory, e := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{LoadScope: f.worker.loadScope, Prepare: f.worker.prepareAuthorizedSchedules, ResolveContextWindow: func(c context.Context, l model.LLM) int { return botModelContextWindow(c, l) }, WrapModel: func(c context.Context, l model.LLM, b execution.RunBudget) (model.LLM, error) {
		return provider.NewBudgetLLM(l, b, botModelBudgetOptions(l, f.worker.config.ModelOptions))
	}})
	if e != nil {
		t.Fatal(e)
	}
	adapter, e := api.NewBotChatRuntimeAdapter(func(c context.Context, q bot.RunRequest) (*api.BotChatResources, error) {
		r, e := factory(c, q)
		ownershipInstrument(t, r, capture)
		instrumentLegacyAssignment(t, r, m)
		return r, e
	})
	if e != nil {
		t.Fatal(e)
	}
	f.worker.runtime = botMeteredRuntime{Runtime: adapter}
	org, e := f.db.ForOrg(f.org)
	if e != nil {
		t.Fatal(e)
	}
	svc := &store.Services{Mode: store.ModePlatform, Platform: f.db, TenantRouter: f.db, PersonalBots: f.repo, Bots: org.ForTeam("team").Bots(), PersonalSessions: org.ForUser(f.owner).Sessions(), Sessions: org.ForTeam("team").Sessions(), BotInteractiveReady: true, BotMandatePolicy: newProductionBotMandatePolicy(f.db, nil), PersonalCredentials: org.ForUser(f.owner).Credentials(), Credentials: org.ForTeam("team").Credentials()}
	principal := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: f.owner, OrgSlug: f.org, TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
	auth, e := execution.WithPrincipal(t.Context(), principal)
	if e != nil {
		t.Fatal(e)
	}
	auth, e = execution.WithAuthenticationEvidence(auth, execution.AuthenticationEvidence{Method: principal.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	ctx := store.WithTenantContext(store.WithServices(auth, svc), &store.TenantContext{UserID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	router := mux.NewRouter()
	router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(ctx)) }))
	defer server.Close()
	response, e := server.Client().Post(server.URL+"/bots/"+f.bot.ID.String()+"/messages?scope=personal", "application/json", strings.NewReader(fmt.Sprintf(`{"version":%d,"instructions":"Capture and inspect one violet screenshot after four failed page waits.","idempotency_key":"legacy-send"}`, f.bot.Version)))
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	var admitted store.BotMessageReceipt
	if e = json.NewDecoder(response.Body).Decode(&admitted); e != nil || response.StatusCode != http.StatusAccepted {
		t.Fatalf("admission: status=%d err=%v", response.StatusCode, e)
	}
	if e = f.worker.Poll(ctx); e != nil {
		t.Fatal(e)
	}
	run, e := f.repo.GetRun(ctx, f.bot.ID, admitted.Run.ID)
	if e != nil || run.Status != store.RunSucceeded || !m.inspected || m.waitFailures != 4 || !m.workerOnly {
		t.Fatalf("legacy recovery failed: err=%v run=%+v parent=%d worker=%d waits=%d WorkerOnly=%v inspected=%v", e, run, m.parent, m.worker, m.waitFailures, m.workerOnly, m.inspected)
	}
	finalStore := f.repo.(interface {
		ReadBotFinalOutcome(context.Context, store.BotID, store.RunID, int64) (*store.BotFinalOutcome, error)
	})
	outcome, e := finalStore.ReadBotFinalOutcome(ctx, f.bot.ID, run.ID, run.StateSequence)
	if e != nil || outcome == nil || outcome.RunState.Status != store.RunSucceeded || outcome.FinalText != "The inspected violet screenshot is ready." || outcome.FilePublication == nil || len(outcome.FilePublication.Artifacts) != 1 || outcome.FilePublication.Artifacts[0].ID.String() != capture.captures[0].id {
		t.Fatalf("canonical final missing original screenshot: outcome=%+v err=%v", outcome, e)
	}
	callsAtFinal := m.parent + m.worker
	if e = f.worker.Poll(ctx); e != nil {
		t.Fatal(e)
	}
	if calls := m.parent + m.worker; calls != callsAtFinal {
		t.Fatalf("post-final model dispatches=%d", calls-callsAtFinal)
	}
	m.timingMu.Lock()
	defer m.timingMu.Unlock()
	if len(m.timings) == 0 || outcome.RunState.CommittedAt.IsZero() {
		t.Fatal("missing timestamped assignment/commit evidence")
	}
	for _, event := range m.timings {
		if event.at.After(outcome.RunState.CommittedAt) {
			t.Fatalf("assignment %s after commit: %s > %s", event.purpose, event.at, outcome.RunState.CommittedAt)
		}
	}
	t.Logf("ATOMIC_COMMIT %s assignment_events=%d after_commit_assignment_provider_tool_review=0 (independent JSON learning excluded)", outcome.RunState.CommittedAt, len(m.timings))
	t.Logf("LEGACY_SEND_SCREENSHOT_SUCCESS worker=%d waits=%d parent=%d original_bytes=%d artifact=%s canonical_final=true after_final_dispatches=0", m.worker, m.waitFailures, m.parent, len(capture.captures[0].data), capture.captures[0].id)
}

// legacyAssignmentDispatch observes all assignment tools, retaining real dispatch.
// This is distinct from independent JSON learning, which does not dispatch tools.
type legacyAssignmentDispatch struct {
	launcher.ChatToolDispatch
	model *legacyScreenshotModel
}

func (d *legacyAssignmentDispatch) Dispatch(c tool.Context, target tool.Tool, args any, next func(tool.Context, any) (map[string]any, error)) (map[string]any, error) {
	d.model.recordAssignment("tool-start:"+target.Name(), time.Now())
	result, err := d.ChatToolDispatch.Dispatch(c, target, args, next)
	d.model.recordAssignment("tool-return:"+target.Name(), time.Now())
	return result, err
}

func instrumentLegacyAssignment(t *testing.T, r *api.BotChatResources, m *legacyScreenshotModel) {
	t.Helper()
	if r == nil {
		return
	}
	if r.Agent != nil && r.Agent.ToolIndex != nil {
		for _, match := range r.Agent.ToolIndex.ListAll() {
			for _, entry := range match {
				candidate := r.Agent.ToolIndex.GetToolEntry(entry.ToolName).Tool
				v := reflect.ValueOf(candidate)
				if v.Kind() != reflect.Pointer || v.Elem().Type().PkgPath() != "github.com/SAP/astonish/pkg/launcher" || v.Elem().Type().Name() != "chatRuntimeTool" {
					continue
				}
				f := v.Elem().FieldByName("binding").Elem().FieldByName("hooks")
				if !f.IsValid() || !f.CanAddr() {
					t.Fatal("scoped dispatch hooks unavailable")
				}
				w := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem() // #nosec G103 -- test-only checked composition-owned hook observation; real dispatch retained.
				hooks, ok := w.Interface().(launcher.ChatRuntimeHooks)
				if !ok || hooks.Dispatch == nil {
					t.Fatal("real assignment dispatch missing")
				}
				if _, installed := hooks.Dispatch.(*legacyAssignmentDispatch); !installed {
					hooks.Dispatch = &legacyAssignmentDispatch{hooks.Dispatch, m}
					w.Set(reflect.ValueOf(hooks))
				}
			}
		}
	}
	if factory := r.WorkerFactory; factory != nil {
		r.WorkerFactory = func(c context.Context, q api.BotEmployeeWorkerRequest) (*api.BotChatResources, error) {
			child, err := factory(c, q)
			instrumentLegacyAssignment(t, child, m)
			return child, err
		}
	}
}

func (m *legacyScreenshotModel) recordAssignment(purpose string, at time.Time) {
	m.timingMu.Lock()
	defer m.timingMu.Unlock()
	m.timings = append(m.timings, struct {
		purpose string
		at      time.Time
	}{purpose, at})
}
