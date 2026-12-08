package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
	"image"
	"image/color"
	_ "image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Controlled model decisions inspect actual PNG pixels, not paid-model quality.
// The modal is real DOM, and correction uses an ordinary snapshot-ref click.
type dialogCorrectionModel struct {
	legacy                         bool
	noChange                       bool
	acceptedOriginal               bool
	inspections                    int
	workerID                       string
	sequence                       int64
	lifecycle                      store.BotWorkerLifecycle
	awaits                         int
	t                              *testing.T
	capture                        *ownershipModel
	timing                         *legacyScreenshotModel
	parent, worker                 int
	inspected, corrected, retained bool
}

func (*dialogCorrectionModel) Name() string { return "controlled-dialog-inspection-no-budget" }
func (m *dialogCorrectionModel) GenerateContent(ctx context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if q.Config != nil && q.Config.ResponseMIMEType == "application/json" {
			yield(configuredFixtureText(`{"schema_version":1,"kind":"no_change","reason":"no durable preference","proposals":[]}`), nil)
			return
		}
		m.timing.recordAssignment("provider-start", time.Now())
		defer m.timing.recordAssignment("provider-return", time.Now())
		call := func(name string, args map[string]any) {
			if _, ok := q.Tools[name]; !ok {
				yield(configuredFixtureCall("execute_tool", map[string]any{"name": name, "arguments": args}), nil)
			} else {
				yield(configuredFixtureCall(name, args), nil)
			}
		}
		if _, private := agent.BotPrivateWorkerExecution(ctx); private {
			m.worker++
			switch m.worker {
			case 1:
				call("browser_navigate", map[string]any{"url": "https://example.com"})
			case 2:
				call("browser_resize", map[string]any{"width": 1440, "height": 900})
			case 3:
				call("browser_run_code", map[string]any{"code": `document.documentElement.style.background='#a020f0'; document.body.style.margin='0'; document.body.innerHTML='<main style="background:#a020f0;width:100vw;height:100vh"><h1>Visible final content</h1></main><div role="dialog" aria-label="Terms" style="position:fixed;inset:0;background:#ff8000;display:flex;align-items:center;justify-content:center;flex-direction:column"><h1>Terms — content blocked</h1><button onclick="this.parentElement.remove()">Accept terms</button></div>'; return document.querySelector('[role="dialog"]').textContent;`})
			case 4, 8:
				call("browser_take_screenshot", map[string]any{"format": "png", "fullPage": false})
			case 5:
				for _, content := range q.Contents {
					for _, part := range content.Parts {
						if part.FunctionResponse != nil && part.FunctionResponse.Name == "browser_take_screenshot" {
							m.t.Logf("DIALOG_SCREENSHOT_RESPONSE %v", part.FunctionResponse.Response)
						}
					}
				}
				yield(configuredFixtureText("Screenshot saved. The page may need inspection; no UI action taken."), nil)
			case 6:
				raw, _ := json.Marshal(q.Contents)
				m.retained = strings.Contains(string(raw), "Screenshot saved.") && strings.Contains(string(raw), "Accept terms")
				if !m.retained {
					yield(nil, fmt.Errorf("same Chat lost original history/correction"))
					return
				}
				if m.noChange {
					yield(configuredFixtureText("No change made: the requested original screenshot accurately records the Terms dialog. No UI action or replacement capture was performed."), nil)
					return
				}
				call("browser_snapshot", map[string]any{})
			case 7:
				ref := ""
				for _, c := range q.Contents {
					for _, p := range c.Parts {
						if p.FunctionResponse != nil {
							raw, _ := json.Marshal(p.FunctionResponse.Response)
							text := string(raw)
							if strings.Contains(text, "Accept terms") {
								var find func(any)
								find = func(v any) {
									switch x := v.(type) {
									case map[string]any:
										for _, v := range x {
											find(v)
										}
									case string:
										for _, line := range strings.Split(x, "\n") {
											if strings.Contains(line, "Accept terms") {
												r := regexp.MustCompile(`ref[0-9]+`).FindString(line)
												if r != "" {
													ref = r
												}
											}
										}
									}
								}
								find(p.FunctionResponse.Response)
							}
						}
					}
				}
				if ref == "" {
					yield(nil, fmt.Errorf("actual snapshot missing Accept terms ref"))
					return
				}
				call("browser_click", map[string]any{"ref": ref})
			case 9:
				yield(configuredFixtureText("Accepted terms through browser_click and saved a new screenshot."), nil)
			default:
				yield(nil, fmt.Errorf("unexpected worker turn %d", m.worker))
			}
			return
		}
		for _, c := range q.Contents {
			for _, p := range c.Parts {
				if p.FunctionResponse != nil && p.FunctionResponse.Name == "employee_chat" {
					// functiontool wraps EmployeeChatResult because it contains artifact
					// slices. Read the returned handle, never silently start another Chat.
					raw, _ := json.Marshal(p.FunctionResponse.Response)
					if nested, ok := p.FunctionResponse.Response["result"]; ok {
						raw, _ = json.Marshal(nested)
					}
					var result bot.EmployeeChatResult
					_ = json.Unmarshal(raw, &result)
					if m.workerID != "" && result.WorkerID != "" && m.workerID != result.WorkerID {
						yield(nil, fmt.Errorf("legacy worker identity replaced"))
						return
					}
					m.workerID = result.WorkerID
				}
				if p.FunctionResponse != nil && strings.HasPrefix(p.FunctionResponse.Name, "employee_worker_") {
					raw, _ := json.Marshal(p.FunctionResponse.Response)
					if nested, ok := p.FunctionResponse.Response["result"]; ok {
						raw, _ = json.Marshal(nested)
					}
					var receipt bot.EmployeeWorkerControlReceipt
					_ = json.Unmarshal(raw, &receipt)
					snap := receipt.Snapshot
					if snap.WorkerID == "" {
						_ = json.Unmarshal(raw, &snap)
					}
					if snap.WorkerID != "" && snap.Sequence >= m.sequence {
						if m.workerID != "" && m.workerID != snap.WorkerID {
							yield(nil, fmt.Errorf("worker identity replaced"))
							return
						}
						m.workerID = snap.WorkerID
						m.sequence = snap.Sequence
						m.lifecycle = snap.Lifecycle
					}
				}
			}
		}
		m.parent++
		if m.legacy {
			// Send joins synchronously; its two dispatches replace Start/Await
			// and Continue/Await while sharing the visual inspection assertions.
			if m.parent == 2 || m.parent == 5 {
				m.parent++
			}
		}
		if !m.legacy && (m.parent == 3 || m.parent == 6) && m.lifecycle != store.BotWorkerCompleted {
			m.parent--
			m.awaits++
			if m.awaits > 6 {
				yield(nil, fmt.Errorf("worker never completed: %s", m.lifecycle))
				return
			}
			call("employee_worker_await", map[string]any{"worker_id": m.workerID, "expected_sequence": m.sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 30000})
			return
		}

		switch m.parent {
		case 1:
			name := "employee_worker_start"
			if m.legacy {
				name = "employee_chat"
			}
			call(name, map[string]any{"message": "Capture the page with its terms dialog still visible. Do not accept or dismiss anything; return its original screenshot receipt."})
		case 2, 5:
			call("employee_worker_await", map[string]any{"worker_id": m.workerID, "expected_sequence": m.sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 30000})
		case 3, 6:
			if m.noChange && m.parent == 6 {
				raw, _ := json.Marshal(q.Contents)
				if !strings.Contains(string(raw), "No change made:") {
					yield(nil, fmt.Errorf("honest no-change followup missing from Employee history"))
					return
				}
				m.acceptedOriginal = true
				yield(configuredFixtureText("The original screenshot is accepted: it accurately shows the requested Terms dialog. No change was made."), nil)
				return
			}
			m.capture.mu.Lock()
			n := len(m.capture.captures)
			m.capture.mu.Unlock()
			want := 1
			if m.parent == 6 {
				want = 2
			}
			if n != want {
				yield(nil, fmt.Errorf("capture count %d want %d", n, want))
				return
			}
			m.inspections++
			call("employee_artifact_inspect", map[string]any{"artifact_id": m.capture.captures[n-1].id})
		case 4, 7:
			a := m.capture.captures[len(m.capture.captures)-1]
			exact := false
			for _, c := range q.Contents {
				for _, p := range c.Parts {
					if p.InlineData != nil && bytes.Equal(p.InlineData.Data, a.data) {
						exact = true
					}
				}
			}
			if !exact {
				yield(nil, fmt.Errorf("actual immutable PNG absent from Employee model request"))
				return
			}
			raster, _, err := image.Decode(bytes.NewReader(a.data))
			if err != nil {
				yield(nil, err)
				return
			}
			pixel := color.NRGBAModel.Convert(raster.At(100, 800)).(color.NRGBA)
			want := color.NRGBA{R: 255, G: 128, A: 255}
			if m.parent == 7 {
				want = color.NRGBA{R: 160, G: 32, B: 240, A: 255}
			}
			if pixel != want {
				yield(nil, fmt.Errorf("dialog raster=%v want=%v", pixel, want))
				return
			}
			m.t.Logf("EMPLOYEE_ACTUAL_PNG_INSPECTION turn=%d bytes=%d pixel=%v", m.parent, len(a.data), pixel)
			if m.parent == 4 {
				m.inspected = true
				args := map[string]any{"worker_id": m.workerID, "message": "The inspected original PNG shows the orange Terms dialog blocking the content. Continue the same Chat: snapshot, click the actual Accept terms button using browser_click and its snapshot ref, then capture one new screenshot. Do not recapture to save or deliver."}
				if m.noChange {
					args["message"] = "The inspected original PNG shows the requested orange Terms dialog. Continue the same Chat: explain whether any change is needed to fulfill the requested original screenshot. Do not accept terms or recapture to save or deliver."
				}
				name := "employee_worker_continue"
				if m.legacy {
					name = "employee_chat"
				} else {
					args["expected_sequence"] = m.sequence
				}
				call(name, args)
			} else {
				m.corrected = true
				yield(configuredFixtureText("The reinspected screenshot shows the terms dialog is gone and the final content is visible."), nil)
			}
		default:
			yield(nil, fmt.Errorf("unexpected Employee turn %d", m.parent))
		}
	}
}

func TestDialogCorrectionLegacyWrappedHandle(t *testing.T) {
	capture := &ownershipModel{t: t}
	m := &dialogCorrectionModel{t: t, capture: capture, timing: &legacyScreenshotModel{t: t}, legacy: true, parent: 7}
	// Parsing happens before the unsupported-decision diagnostic, so this
	// regression needs no synthetic pixel evidence.
	want := "5686d18c-d3db-46ed-9a2d-cd51aef3c460"
	q := &model.LLMRequest{Contents: []*genai.Content{{Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{Name: "employee_chat", Response: map[string]any{"result": &bot.EmployeeChatResult{WorkerID: want, Status: bot.EmployeeChatCompleted}}}}}}}}
	for range m.GenerateContent(context.Background(), q, false) {
	}
	if m.workerID != want {
		t.Fatalf("legacy receipt handle=%q want=%q; an empty handle would rebuild the Chat", m.workerID, want)
	}
}

func TestEmployeeDialogCorrectionNoBudgetDocker(t *testing.T) {
	for _, mode := range []struct {
		name   string
		legacy bool
	}{{"legacy", true}, {"control", false}} {
		t.Run(mode.name, func(t *testing.T) { employeeDialogCorrectionNoBudgetDocker(t, mode.legacy, false) })
	}
}

func TestEmployeeInspectedNoChangeFollowupDocker(t *testing.T) {
	for _, mode := range []struct {
		name   string
		legacy bool
	}{{"legacy", true}, {"control", false}} {
		t.Run(mode.name, func(t *testing.T) { employeeDialogCorrectionNoBudgetDocker(t, mode.legacy, true) })
	}
}

func employeeDialogCorrectionNoBudgetDocker(t *testing.T, legacy, noChange bool) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Fatal("explicit Docker opt-in required; missing infrastructure is blocked")
	}
	f := newExecutorDockerAcceptance(t)
	f.worker.config.ModelOptions.Price = func(int64, int64) (*int64, error) { return nil, fmt.Errorf("pricing unavailable") }
	f.worker.config.ModelOptions.EstimateInput = func(context.Context, *model.LLMRequest) (int64, error) {
		panic("estimator must never be called")
	}
	seedSubmissionCatalog(t, f.ctx, f.db, f.org)
	capture := &ownershipModel{t: t, liveProbe: func() error { return captureBotBrowserDockerEvidence(t, f) }}
	timing := &legacyScreenshotModel{t: t, capture: capture}
	m := &dialogCorrectionModel{t: t, capture: capture, timing: timing, legacy: legacy, noChange: noChange}
	capture.submissionToolReturn = func(_ context.Context, name string, at time.Time) { timing.recordAssignment("tool:"+name, at) }
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return m, nil
	}
	factory, e := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{LoadScope: f.worker.loadScope, Prepare: f.worker.prepareAuthorizedSchedules, ResolveContextWindow: func(c context.Context, l model.LLM) int { return botModelContextWindow(c, l) }, WrapModel: func(c context.Context, l model.LLM, b execution.RunBudget) (model.LLM, error) {
		return provider.NewAccountingLLM(l, b, f.worker.config.ModelOptions)
	}})
	if e != nil {
		t.Fatal(e)
	}
	adapter, e := api.NewBotChatRuntimeAdapter(func(c context.Context, q bot.RunRequest) (*api.BotChatResources, error) {
		r, e := factory(c, q)
		ownershipInstrument(t, r, capture)
		instrumentLegacyAssignment(t, r, timing)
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
	svc.BotFilesFactory = func(c context.Context, s *store.Services, scope store.BotScope) (store.BotFiles, error) {
		return productionBotFiles(c, f.backend, s, scope)
	}
	router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
	router.HandleFunc("/bots/{botID}/artifacts/{artifactID}/download", api.BotFileDownloadHandler).Methods("GET")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(ctx)) }))
	defer server.Close()
	instructions := "Inspect the screenshot, correct the blocking terms dialog using the same Chat, reinspect the new screenshot and return the final."
	if noChange {
		instructions = "Capture the original page with the Terms dialog visible, inspect it, then ask the same Chat whether any change is needed. If no change is needed, accept and deliver the inspected original screenshot without recapturing."
	}
	response, e := server.Client().Post(server.URL+"/bots/"+f.bot.ID.String()+"/messages?scope=personal", "application/json", strings.NewReader(fmt.Sprintf(`{"version":%d,"instructions":%q,"idempotency_key":"legacy-send"}`, f.bot.Version, instructions)))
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
	if e != nil || run.Status != store.RunSucceeded || !m.inspected || (!noChange && !m.corrected) || (noChange && !m.acceptedOriginal) || !m.retained || capture.constructions.Load() != 1 {
		t.Fatalf("dialog followup failed: legacy=%v no_change=%v err=%v run=%+v parent=%d worker=%d awaits=%d retained=%v inspected=%v corrected=%v accepted_original=%v constructions=%d handle=%q", legacy, noChange, e, run, m.parent, m.worker, m.awaits, m.retained, m.inspected, m.corrected, m.acceptedOriginal, capture.constructions.Load(), m.workerID)
	}
	finalStore := f.repo.(interface {
		ReadBotFinalOutcome(context.Context, store.BotID, store.RunID, int64) (*store.BotFinalOutcome, error)
	})
	wantFinal := "The reinspected screenshot shows the terms dialog is gone and the final content is visible."
	wantCaptures := 2
	if noChange {
		wantFinal = "The original screenshot is accepted: it accurately shows the requested Terms dialog. No change was made."
		wantCaptures = 1
	}
	if len(capture.captures) != wantCaptures || m.inspections != wantCaptures || (noChange && (m.worker != 6 || m.corrected)) {
		t.Fatalf("unexpected replacement capture/inspection: captures=%d inspections=%d worker=%d corrected=%v no_change=%v", len(capture.captures), m.inspections, m.worker, m.corrected, noChange)
	}
	outcome, e := finalStore.ReadBotFinalOutcome(ctx, f.bot.ID, run.ID, run.StateSequence)
	if e != nil || outcome == nil || outcome.RunState.Status != store.RunSucceeded || outcome.FinalText != wantFinal || outcome.FilePublication == nil || len(outcome.FilePublication.Artifacts) != 1 || outcome.FilePublication.Artifacts[0].ID.String() != capture.captures[wantCaptures-1].id {
		t.Fatalf("canonical final missing original screenshot: outcome=%+v err=%v", outcome, e)
	}
	for _, a := range capture.captures {
		res, err := server.Client().Get(server.URL + "/bots/" + f.bot.ID.String() + "/artifacts/" + a.id + "/download?scope=personal")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || !bytes.Equal(got, a.data) {
			t.Fatalf("immutable retained download failed: status=%d err=%v", res.StatusCode, err)
		}
	}
	callsAtFinal := m.parent + m.worker
	if e = f.worker.Poll(ctx); e != nil {
		t.Fatal(e)
	}
	if calls := m.parent + m.worker; calls != callsAtFinal {
		t.Fatalf("post-final model dispatches=%d", calls-callsAtFinal)
	}
	timing.timingMu.Lock()
	defer timing.timingMu.Unlock()
	if len(timing.timings) == 0 || outcome.RunState.CommittedAt.IsZero() {
		t.Fatal("missing timestamped assignment/commit evidence")
	}
	for _, event := range timing.timings {
		if event.at.After(outcome.RunState.CommittedAt) {
			t.Fatalf("assignment %s after commit: %s > %s", event.purpose, event.at, outcome.RunState.CommittedAt)
		}
	}
	t.Logf("ATOMIC_COMMIT %s assignment_events=%d after_commit_assignment_provider_tool_review=0 (independent JSON learning excluded)", outcome.RunState.CommittedAt, len(timing.timings))
	if noChange {
		t.Logf("INSPECTED_NO_CHANGE_FOLLOWUP_SUCCESS worker=%d waits=%d parent=%d original_bytes=%d artifact=%s canonical_final=true immutable_downloads=1 captures=1 inspections=1 worker_constructions=1 after_final_dispatches=0", m.worker, m.awaits, m.parent, len(capture.captures[0].data), capture.captures[0].id)
	} else {
		t.Logf("DIALOG_CORRECTION_NO_BUDGET_SUCCESS worker=%d waits=%d parent=%d original_bytes=%d artifact=%s canonical_final=true immutable_downloads=2 captures=2 worker_constructions=1 after_final_dispatches=0", m.worker, m.awaits, m.parent, len(capture.captures[0].data), capture.captures[0].id)
	}
}
