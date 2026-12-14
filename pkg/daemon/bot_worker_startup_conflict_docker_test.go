package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type startupConflictModel struct {
	t                *testing.T
	question         atomic.Bool
	parent, worker   atomic.Int64
	entered, release chan struct{}
	workerStarted    chan struct{}
	once             sync.Once
	workerID         string
	sequence         int64
	lifecycle        store.BotWorkerLifecycle
	captureLive      func() error
	navigated        atomic.Bool
}

func (*startupConflictModel) Name() string { return "startup-conflict-script" }
func (m *startupConflictModel) GenerateContent(c context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if assessment, ok := workerWorkAssessment(q, func(*store.BotWorkState) bool { return m.navigated.Load() }); ok {
			for response, err := range assessment {
				if err != nil {
					yield(nil, err)
					return
				}
				if q.Config != nil && q.Config.SystemInstruction != nil && len(q.Config.SystemInstruction.Parts) > 0 && strings.HasPrefix(q.Config.SystemInstruction.Parts[0].Text, "BOT_WORK_REVIEW_V1") {
					var input struct {
						store.BotWorkState
						workerContentInput
					}
					if err := json.Unmarshal([]byte(q.Contents[0].Parts[0].Text), &input); err != nil {
						yield(nil, err)
						return
					}
					criteria := []store.BotCriterionAssessment{}
					for _, criterion := range input.Criteria {
						if !criterion.Excluded {
							criteria = append(criteria, store.BotCriterionAssessment{CriterionID: criterion.ID, Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + input.Candidate.Digest}, Explanation: "Actual private navigation and returned title observed."})
						}
					}
					content := []workerContentAssessment{}
					for _, item := range input.Items {
						a := workerContentAssessment{ItemID: item.ID, ClaimType: workerClaimFactual, Relevance: store.BotCriterionSatisfied, Support: store.BotCriterionUnverified, Explanation: "Requires captured browser title", Sources: []workerContentSource{}, ExecutionSources: []workerContentSource{}}
						for ref, source := range input.Sources {
							if strings.Contains(source, "Example Domain") {
								a.Support = store.BotCriterionSatisfied
								a.Sources = append(a.Sources, workerContentSource{Ref: ref, Quote: "Example Domain"})
							}
						}
						for ref, source := range input.ExecutionEvidence {
							var navigation struct {
								Title string `json:"title"`
								URL   string `json:"url"`
							}
							if json.Unmarshal([]byte(source), &navigation) == nil && navigation.Title == "Example Domain" && navigation.URL == "https://example.com/" {
								a.ClaimType, a.Support = workerClaimExecution, store.BotCriterionSatisfied
								a.ExecutionSources = append(a.ExecutionSources, workerContentSource{Ref: ref, Quote: source})
								a.Explanation = "Exact captured navigation receipt establishes returned title and URL, not page-content correctness."
							}
						}
						content = append(content, a)
					}
					if !m.navigated.Load() {
						yield(nil, fmt.Errorf("review preceded actual browser navigation"))
						return
					}
					output := map[string]any{"candidate_digest": input.Candidate.Digest, "criteria": criteria, "content_assessments": content}
					// Ordinary review and Employee repair share a prompt prefix but
					// not an output contract. Never emit repair fields into plain review.
					if schema, ok := q.Config.ResponseJsonSchema.(map[string]any); ok {
						if properties, ok := schema["properties"].(map[string]any); ok && properties["repair_kind"] != nil {
							output["repair_kind"] = "none"
							output["missing_dimensions"], output["source_needs"], output["public_queries"] = []string{}, []string{}, []string{}
							output["formatted_text"], output["revised_text"] = "", ""
							output["formatted_review"], output["revised_review"] = nil, nil
						}
					}
					raw, _ := json.Marshal(output)
					yield(configuredFixtureText(string(raw)), nil)
					return
				}
				yield(response, err)
			}
			return
		}
		if q.Config != nil && q.Config.ResponseMIMEType == "application/json" {
			yield(configuredFixtureText(`{"schema_version":1,"kind":"no_change","reason":"no durable preference","proposals":[]}`), nil)
			return
		}
		if !m.question.Swap(true) {
			yield(configuredFixtureCall("ask_user", map[string]any{"prompt": "Which private inspection assignment should I carry out?", "kind": "select", "allow_custom_answer": true, "options": []any{map[string]any{"id": "inspect", "label": "Inspect example.com in browser"}, map[string]any{"id": "title", "label": "Report example.com title"}, map[string]any{"id": "page", "label": "Inspect the public example page"}}}), nil)
			return
		}
		if _, private := agent.BotPrivateWorkerExecution(c); private {
			n := m.worker.Add(1)
			hook := agent.BotWorkerBoundaryFromContext(c)
			if hook == nil || !hook.WorkerOnly {
				yield(nil, fmt.Errorf("private provider lost WorkerOnly"))
				return
			}
			m.t.Logf("startup private provider decision=%d", n)
			if n == 1 {
				close(m.workerStarted)
				yield(configuredFixtureCall("execute_tool", map[string]any{"name": "browser_navigate", "arguments": map[string]any{"url": "https://example.com"}}), nil)
			} else {
				raw, _ := json.Marshal(q.Contents)
				if !strings.Contains(string(raw), "Example Domain") {
					yield(nil, fmt.Errorf("browser response missing example.com title"))
					return
				}
				if err := m.captureLive(); err != nil {
					yield(nil, err)
					return
				}
				m.navigated.Store(true)
				yield(configuredFixtureText("The private browser inspection returned Example Domain."), nil)
			}
			return
		}
		n := m.parent.Add(1)
		for _, content := range q.Contents {
			for _, part := range content.Parts {
				if part.FunctionResponse != nil && strings.HasPrefix(part.FunctionResponse.Name, "employee_worker_") {
					raw, _ := json.Marshal(part.FunctionResponse.Response)
					var r bot.EmployeeWorkerControlReceipt
					_ = json.Unmarshal(raw, &r)
					s := r.Snapshot
					if s.WorkerID == "" {
						_ = json.Unmarshal(raw, &s)
					}
					if s.WorkerID != "" && s.Sequence >= m.sequence {
						m.workerID, m.sequence, m.lifecycle = s.WorkerID, s.Sequence, s.Lifecycle
					}
				}
			}
		}
		switch n {
		case 1:
			yield(configuredFixtureCall("employee_worker_start", map[string]any{"message": "Use browser_navigate to inspect https://example.com once."}), nil)
		case 2:
			select {
			case <-m.entered:
			case <-c.Done():
				yield(nil, c.Err())
				return
			}
			// Local parent work bookkeeping changes during asynchronous construction.
			service := bot.BotWorkServicesFromContext(c)
			read, e := service.Read(c, bot.BotWorkReadRequest{})
			if e != nil {
				yield(nil, e)
				return
			}
			_, e = service.Update(c, bot.BotWorkChangeRequest{ExpectedRevision: read.Work.WorkRevision, CallID: "startup-parent-note", Kind: bot.BotWorkReplaceNotes, Notes: "Private inspection started; awaiting its result."})
			if e != nil {
				yield(nil, e)
				return
			}
			m.t.Logf("startup parent work revision=%d while worker construction gated", read.Work.WorkRevision+1)
			m.once.Do(func() { close(m.release) })
			select {
			case <-m.workerStarted:
			case <-c.Done():
				yield(nil, c.Err())
				return
			}
			yield(configuredFixtureCall("employee_worker_await", map[string]any{"worker_id": m.workerID, "expected_sequence": m.sequence, "condition": "terminal", "wait_millis": 100}), nil)
		default:
			// A failed or fenced dispatch is not a timeout and must never produce
			// an apparent success or an inactivity loop of Await calls.
			if m.lifecycle == store.BotWorkerFailed || m.lifecycle == store.BotWorkerFenced {
				yield(nil, fmt.Errorf("private inspection settled %s at sequence %d", m.lifecycle, m.sequence))
				return
			}
			// Await is bounded: a slow real browser may still be running after 30s.
			// Continue event-driven waiting; never claim a result from a timeout.
			if m.lifecycle != store.BotWorkerCompleted {
				yield(configuredFixtureCall("employee_worker_await", map[string]any{"worker_id": m.workerID, "expected_sequence": m.sequence, "condition": "terminal", "wait_millis": 30000}), nil)
				return
			}
			yield(configuredFixtureText("The inspection was delegated and its result received: Example Domain."), nil)
		}
	}
}

func configuredFixtureText(text string) *model.LLMResponse {
	return &model.LLMResponse{Content: genai.NewContentFromText(text, "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}
}

func TestEmployeeTitleResumeWorkerStartupDocker(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Fatal("ASTONISH_TEST_DOCKER=1 required")
	}
	f := newExecutorDockerAcceptance(t)
	m := &startupConflictModel{t: t, entered: make(chan struct{}), release: make(chan struct{}), workerStarted: make(chan struct{})}
	defer m.once.Do(func() { close(m.release) })
	f.worker.config.ModelOptions.EstimateInput = browserAcceptanceEstimateInput
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return m, nil
	}
	factory, e := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{LoadScope: f.worker.loadScope, Prepare: f.worker.prepareAuthorizedSchedules, ContextWindow: 32768, WrapModel: func(c context.Context, l model.LLM, b execution.RunBudget) (model.LLM, error) {
		return provider.NewBudgetLLM(l, b, botModelBudgetOptions(l, f.worker.config.ModelOptions))
	}})
	if e != nil {
		t.Fatal(e)
	}
	adapter, e := api.NewBotChatRuntimeAdapter(func(c context.Context, q bot.RunRequest) (*api.BotChatResources, error) {
		r, e := factory(c, q)
		if e == nil && r.WorkerFactory != nil {
			base := r.WorkerFactory
			r.WorkerFactory = func(c context.Context, q api.BotEmployeeWorkerRequest) (*api.BotChatResources, error) {
				close(m.entered)
				select {
				case <-m.release:
				case <-c.Done():
					return nil, c.Err()
				}
				return base(c, q)
			}
		}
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
	principal := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: f.owner, OrgSlug: f.org, TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
	c, e := execution.WithPrincipal(f.ctx, principal)
	if e != nil {
		t.Fatal(e)
	}
	c, e = execution.WithAuthenticationEvidence(c, execution.AuthenticationEvidence{Method: principal.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	c = store.WithTenantContext(c, &store.TenantContext{UserID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	c = store.WithServices(c, &store.Services{Mode: store.ModePlatform, Platform: f.db, TenantRouter: f.db, PersonalBots: f.repo, Bots: org.ForTeam("team").Bots(), PersonalSessions: org.ForUser(f.owner).Sessions(), Sessions: org.ForTeam("team").Sessions(), BotInteractiveReady: true, BotTurnRegistry: f.worker.config.TurnRegistry, BotMandatePolicy: f.worker.config.MandatePolicy})
	router := mux.NewRouter()
	router.HandleFunc("/bots", api.BotCreateHandler).Methods("POST")
	router.HandleFunc("/bots/{botID}/approvals/{approvalID}/approve-and-continue", api.BotApproveContinueHandler).Methods("POST")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(c)) }))
	defer server.Close()
	post := func(path string, value any, status int) []byte {
		t.Helper()
		raw, _ := json.Marshal(value)
		r, e := server.Client().Post(server.URL+path, "application/json", strings.NewReader(string(raw)))
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		out, _ := io.ReadAll(r.Body)
		if r.StatusCode != status {
			t.Fatalf("%s status=%d %s", path, r.StatusCode, out)
		}
		return out
	}
	var created struct {
		store.Bot
		InitialTurn *store.BotMessageReceipt `json:"initial_turn"`
	}
	if e = json.Unmarshal(post("/bots?scope=personal", map[string]any{"name": "Inspect a public page", "start_from_title": true, "idempotency_key": "startup-title"}, 201), &created); e != nil || created.InitialTurn == nil {
		t.Fatalf("create %v %+v", e, created)
	}
	m.captureLive = func() error {
		current, err := f.repo.Get(c, created.ID)
		if err != nil {
			return err
		}
		probe := *f
		probe.bot = current
		return captureBotBrowserDockerEvidence(t, &probe)
	}
	if e = org.ForUser(f.owner).SetSessionPin(c, created.HomeSessionID.String(), "controlled", "model"); e != nil {
		t.Fatal(e)
	}
	if e = f.worker.Poll(f.ctx); e != nil {
		t.Fatal(e)
	}
	approvals, e := f.repo.ListApprovals(c, created.ID, store.BotPage{})
	if e != nil || len(approvals) != 1 {
		t.Fatalf("title approvals=%v %v", approvals, e)
	}
	a := approvals[0]
	post(fmt.Sprintf("/bots/%s/approvals/%s/approve-and-continue?scope=personal", created.ID, a.ID), map[string]any{"action_digest": a.ActionDigest, "response": store.BotInteractionResponse{QuestionID: a.Interaction.QuestionID, Answer: "Inspect https://example.com using the browser and report its title."}}, 202)
	pollErr := f.worker.Poll(f.ctx)
	saved, e := f.repo.GetRun(c, created.ID, created.InitialTurn.Run.ID)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("startup title resumed status=%s parent=%d worker=%d report=%s", saved.Status, m.parent.Load(), m.worker.Load(), saved.Report.Summary)
	if pollErr != nil || saved.Status != store.RunSucceeded || m.worker.Load() != 2 || !m.navigated.Load() {
		t.Fatalf("title-resume startup failed: poll=%v status=%s worker=%d navigated=%t report=%+v", pollErr, saved.Status, m.worker.Load(), m.navigated.Load(), saved.Report)
	}
	current, e := f.repo.Get(c, created.ID)
	if e != nil {
		t.Fatal(e)
	}
	publication, e := f.repo.(store.BotPublicationReader).ReadBotPublication(c, created.ID, saved.ID, saved.StateSequence)
	if e != nil {
		t.Fatal(e)
	}
	outcome, e := f.repo.(interface {
		ReadBotFinalOutcome(context.Context, store.BotID, store.RunID, int64) (*store.BotFinalOutcome, error)
	}).ReadBotFinalOutcome(c, created.ID, saved.ID, publication.ReportSequence)
	if e != nil || outcome == nil || outcome.RunState.Status != store.RunSucceeded || !strings.Contains(outcome.FinalText, "Example Domain") {
		t.Fatalf("missing atomic succeeded final outcome: %+v %v publication=%+v message=%+v work=%+v", outcome, e, publication, saved.Report.EmployeeMessage, saved.Work)
	}
	parentCalls, workerCalls := m.parent.Load(), m.worker.Load()
	if err := f.worker.Poll(f.ctx); err != nil {
		t.Fatal(err)
	}
	if m.parent.Load() != parentCalls || m.worker.Load() != workerCalls {
		t.Fatal("provider called after atomic final publication")
	}
	t.Logf("startup atomic final publication=%s status=%s text=%q", outcome.PublicationID, outcome.RunState.Status, outcome.FinalText)
	if e == nil && current.Home.ID != uuid.Nil {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			home := &sandbox.BotHomeBinding{Backend: sandbox.BackendKind(current.Home.Backend), Ref: current.Home.StorageKey, Scope: sandbox.BotHomeScope{OrgID: f.org, TeamID: "team", UserID: f.owner, BotID: created.ID.String()}}
			_ = f.backend.(sandbox.BotHomeSessionCleanupBackend).ReconcileBotHomeSessions(ctx, home, func(context.Context) error { return nil })
			_ = f.backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(ctx, home)
		}()
	}
}
