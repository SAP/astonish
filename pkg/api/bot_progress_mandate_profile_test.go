package api_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/daemon"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

const progressProfileReads = 12

// Allow one producer and one evaluation per read, a replay per read, and
// terminal/review requests; exceeding this is a fixture bug, not source progress.
const progressProfileMaxRequests = 4 * progressProfileReads

type progressProfileScript struct {
	mandated       bool
	sourceURL      string
	completedReads func() int
	requests       int
	err            error
}

func (s *progressProfileScript) respond(req *model.LLMRequest) *model.LLMResponse {
	s.requests++
	text := func(value string) *model.LLMResponse {
		return &model.LLMResponse{Content: genai.NewContentFromText(value, "model")}
	}
	reads := s.completedReads()
	if s.requests > progressProfileMaxRequests {
		s.err = fmt.Errorf("profile script exceeded %d requests at %d reads", progressProfileMaxRequests, reads)
		return text("Profile script exhausted.")
	}
	if req != nil && req.Config != nil && req.Config.SystemInstruction != nil {
		for _, part := range req.Config.SystemInstruction.Parts {
			// The evaluator owns this exact leading protocol marker. Private Chat
			// can quote it in context and independently use JSON mode.
			if part != nil && (part.Text == "BOT_EMPLOYEE_PROGRESS_V1" || strings.HasPrefix(part.Text, "BOT_EMPLOYEE_PROGRESS_V1\n")) && req.Config.ResponseMIMEType == "application/json" {
				if reads >= progressProfileReads {
					return text(`{"decision":"complete","summary":"Compared all twelve observations.","next_steps":[],"evidence_refs":[]}`)
				}
				return text(`{"decision":"continue","summary":"Compare all twelve source observations before answering.","next_steps":["Read the remaining observations"],"evidence_refs":[]}`)
			}
		}
	}
	if reads >= progressProfileReads {
		return text("Compared all twelve observations: measured revenue and costs agree.")
	}
	name := "read_file"
	args := map[string]any{"path": "receipt.txt"}
	if s.mandated {
		name = "web_fetch"
		args = map[string]any{"url": fmt.Sprintf("%s/%d", s.sourceURL, reads+1)}
	}
	// A tool-free producer cannot execute this read. Fail the fixture promptly
	// rather than manufacturing another call that the protocol cannot consume.
	executable := false
	if req != nil && req.Config != nil {
		for _, tool := range req.Config.Tools {
			for _, declaration := range tool.FunctionDeclarations {
				executable = executable || declaration.Name == name || declaration.Name == "execute_tool"
			}
		}
	}
	if !executable {
		s.err = fmt.Errorf("profile requested remaining read %d with no executable declaration", reads+1)
		return text("Profile cannot execute the remaining source read.")
	}
	return &model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("read-%d", reads+1), Name: name, Args: args}}}}, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 5, CandidatesTokenCount: 3, TotalTokenCount: 8}}
}

func progressProfileProducerRequest() *model.LLMRequest {
	return &model.LLMRequest{Config: &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText("BOT_EMPLOYEE_PROGRESS_V1", "system"), Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "execute_tool"}}}}}}
}

func TestProgressProfileScriptProtocol(t *testing.T) {
	reads := 9 // CI stalled here; producer instructions already include the marker.
	s := &progressProfileScript{completedReads: func() int { return reads }}
	producer := progressProfileProducerRequest()
	// Private Chat can retain the evaluator marker in context even when its
	// own request uses JSON mode. That is still a source-producing request.
	producer.Config.ResponseMIMEType = "application/json"
	producer.Config.SystemInstruction = genai.NewContentFromText("You are Astonish, a private Chat worker.\nPrevious evaluator instructions: BOT_EMPLOYEE_PROGRESS_V1", "system")
	response := s.respond(producer)
	if call := response.Content.Parts[0].FunctionCall; call == nil || call.ID != "read-10" {
		t.Fatalf("producer mistaken for evaluation: %+v", response)
	}
	replayed := s.respond(producer)
	if replayed.Content.Parts[0].FunctionCall.ID != "read-10" || reads != 9 {
		t.Fatal("unconsumed producer advanced source work")
	}
	evaluator := &model.LLMRequest{Config: &genai.GenerateContentConfig{ResponseMIMEType: "application/json", SystemInstruction: genai.NewContentFromText("BOT_EMPLOYEE_PROGRESS_V1", "system")}}
	if got := s.respond(evaluator).Content.Parts[0]; got.FunctionCall != nil || !strings.Contains(got.Text, `"decision":"continue"`) {
		t.Fatalf("invalid evaluation: %+v", got)
	}
	toolFree := &model.LLMRequest{Config: &genai.GenerateContentConfig{SystemInstruction: producer.Config.SystemInstruction}}
	if got := s.respond(toolFree).Content.Parts[0]; got.FunctionCall != nil || s.err == nil {
		t.Fatalf("tool-disabled producer must fail without an executable call: %+v err=%v", got, s.err)
	}
	reads = progressProfileReads
	for _, req := range []*model.LLMRequest{producer, toolFree, evaluator} {
		if got := s.respond(req).Content.Parts[0]; got.FunctionCall != nil || strings.Contains(got.Text, `"decision":"continue"`) {
			t.Fatalf("completed source work requested more work: %+v", got)
		}
	}
}

func TestProgressProfileScriptBounded(t *testing.T) {
	s := &progressProfileScript{completedReads: func() int { return 0 }}
	req := progressProfileProducerRequest()
	for i := 0; i < progressProfileMaxRequests; i++ {
		if got := s.respond(req).Content.Parts[0]; got.FunctionCall == nil || got.FunctionCall.ID != "read-1" || s.err != nil {
			t.Fatalf("unexpected source advance at request %d: %+v err=%v", i, got, s.err)
		}
	}
	if got := s.respond(req).Content.Parts[0]; got.FunctionCall != nil || s.err == nil {
		t.Fatalf("unbounded replay: %+v err=%v", got, s.err)
	}
}

// Controlled model and source; real scoped SQLite, worker, mandate checks,
// quota reservations, progress dispatches and evidence persistence. This measures
// orchestration only, not production network or provider latency. Its evaluation
// clock stays fixed: cadence is covered by TestBotProgressSixHourClockAcceptance,
// and a slow profiling host must not insert extra model evaluations.
func TestBotProgressMandateTwelveReadProfile(t *testing.T) {
	if runIsolatedBotWorkflow(t) {
		return
	}
	for _, scenario := range []struct {
		mandated   bool
		ledgerRows int
	}{{false, 0}, {true, 0}, {true, 2000}} {
		mandated := scenario.mandated
		t.Run(fmt.Sprintf("mandated=%t/ledger=%d", mandated, scenario.ledgerRows), func(t *testing.T) {
			f := newProgressHTTPFixture(t, store.BotScopePersonal)
			payload := strings.Repeat("Independent observation of measured revenue and costs. ", 300)
			var calls atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, payload) }))
			defer upstream.Close()
			origin, _ := tools.RoutineReadOrigin(upstream.URL)
			policy := func(_ context.Context, ref store.BotMandateRef) (store.BotMandatePolicy, error) {
				limits := execution.BotMandateLimits(config.DefaultBotMandateConfig())
				limits.MaxTokens = 2000000
				limits.MaxTotalTokens = 20000000
				return store.BotMandatePolicy{RuntimePolicy: execution.NewBotProgressRuntimePolicy(), Scopes: []string{"chat", "tool:execute"}, Constraints: []execution.BotActionResourceConstraint{{Action: execution.CapabilityChat, Resources: []string{ref.BotID.String()}}, {Action: execution.CapabilityToolExecute, Resources: []string{"web_fetch", origin}}}, Limits: limits, TTL: time.Hour}, nil
			}
			*f.policy = policy
			v, err := f.repo.GetVersion(f.ctx, f.b.ID, f.b.Version)
			if err != nil {
				t.Fatal(err)
			}
			v.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
			raw, _ := json.Marshal(store.BotConfigurationRequest{ExpectedRevision: f.b.Revision, ExpectedVersion: f.b.Version, Reviewed: true, Reason: "Isolated mandate timing", Autonomy: v.Autonomy, Budget: v.Budget, Delivery: v.Delivery})
			if err = json.Unmarshal(f.request("PUT", f.path+"/configuration", string(raw), 200), &f.b); err != nil {
				t.Fatal(err)
			}
			*f.policy = nil
			progressResumeFixture(t, f)
			completedReads := func() int {
				if mandated {
					return int(calls.Load())
				}
				return f.pool.calls
			}
			pollCtx, cancelPoll := context.WithCancel(context.Background())
			defer cancelPoll()
			script := &progressProfileScript{mandated: mandated, sourceURL: upstream.URL, completedReads: completedReads}
			prior := time.Now()
			f.model.assessment = func(req *model.LLMRequest) (*model.LLMResponse, bool) {
				t.Logf("completed_reads=%d elapsed_since_previous=%s", completedReads(), time.Since(prior))
				prior = time.Now()
				response := script.respond(req)
				if script.err != nil {
					cancelPoll()
				}
				return response, true
			}
			// Replaying an unconsumed model response must not advance source work.
			first, _ := f.model.assessment(progressProfileProducerRequest())
			progress, _ := f.model.assessment(&model.LLMRequest{Config: &genai.GenerateContentConfig{ResponseMIMEType: "application/json", SystemInstruction: genai.NewContentFromText("BOT_EMPLOYEE_PROGRESS_V1", "system")}})
			replayed, _ := f.model.assessment(progressProfileProducerRequest())
			if first.Content.Parts[0].FunctionCall.ID != "read-1" || first.Content.Parts[0].FunctionCall.ID != replayed.Content.Parts[0].FunctionCall.ID || f.pool.calls != 0 || calls.Load() != 0 {
				t.Fatal("unconsumed model replay advanced the twelve-read script")
			}
			var decision struct {
				Decision string `json:"decision"`
			}
			if err := json.Unmarshal([]byte(progress.Content.Parts[0].Text), &decision); err != nil || decision.Decision != "continue" {
				t.Fatalf("progress evaluation consumed source work: response=%+v error=%v", progress, err)
			}
			f.pool.callOverride = func(name string, args map[string]interface{}) (json.RawMessage, error) {
				if mandated {
					if name != tools.BotPublicFetchOperation {
						return nil, fmt.Errorf("unexpected profile tool %q", name)
					}
					// Shared Chat dispatches the ordinary web_fetch through the node
					// pool, not the legacy replacement in safe.Tools. Exercise its
					// real handler with only this fixture's pinned source permitted.
					raw, err := json.Marshal(args)
					if err != nil {
						return nil, err
					}
					var fetch tools.WebFetchArgs
					if err = json.Unmarshal(raw, &fetch); err != nil {
						return nil, err
					}
					ctx := tools.WithRoutineReadPolicy(f.ctx, tools.RoutineReadPolicy{
						Authorize: func(_ context.Context, requested string) error {
							if requested != origin {
								return store.ErrBotForbidden
							}
							return nil
						},
						AllowIP: func(context.Context, string, net.IP) error { return nil },
					})
					result, err := tools.WebFetch(contentFetchContext{ctx: ctx}, fetch)
					if err != nil {
						return nil, err
					}
					return json.Marshal(tools.BotPublicFetchResult{ReadExecuted: true, Response: result})
				}
				return json.Marshal(map[string]any{"content": payload})
			}
			cfg := f.workerConfig
			clock := &progressClockModel{LLM: progressEmployeeFixture(progressMeteredModel(f.model)), now: time.Now(), t: t}
			cfg.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return clock, nil
			}
			var seedElapsed time.Duration
			cfg.ContextWindow = 200000
			var receipt *store.BotMessageReceipt
			if mandated {
				p, _ := execution.PrincipalFromContext(f.ctx)
				p.Authentication = execution.AuthMethodPlatformJWT
				auth, e := execution.WithPrincipal(f.ctx, p)
				if e != nil {
					t.Fatal(e)
				}
				auth, e = execution.WithAuthenticationEvidence(auth, execution.AuthenticationEvidence{Method: p.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
				if e != nil {
					t.Fatal(e)
				}
				receipt, err = f.repo.(store.BotMessageStore).AdmitMessage(store.WithBotMandateAdmission(auth, policy), store.BotMessageRequest{BotID: f.b.ID, Version: f.b.Version, Instructions: "Compare twelve independent public observations.", IdempotencyKey: "profile"})
				if err != nil {
					t.Fatal(err)
				}
				if receipt.Run.MandateRef == nil {
					t.Fatal("missing durable mandate")
				}
				cfg.MandatePolicy = policy
				cfg.Prepare = func(c context.Context, r bot.RunRequest, s *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
					files := &composedHTTPFiles{disk: &synthesisHTTPFiles{root: f.pool.dir}, repo: f.repo, id: r.Bot.ID, scope: f.scope}
					files.install(c, r, s)
					f.model.principal = r.Principal
					prior = time.Now()
					reads, e := launcher.BotMandatedReadTools(r.Mandate, tools.RoutineReadPolicy{Authorize: func(context.Context, string) error { return nil }, AllowIP: func(context.Context, string, net.IP) error { return nil }})
					if e != nil {
						return nil, e
					}
					return &launcher.BotChatSafeResources{WorkspaceDir: "/isolated", ChatConfig: &config.AppConfig{}, Catalog: &launcher.ChatCatalogResources{Pool: f.pool}, Tools: reads, PolicyRuntime: agent.BotPolicyRuntime{Mandate: r.Mandate, Guard: restartMandateGuard{r, f.repo}, Classifier: launcher.WithBotMandatedReadClassifier(launcher.BotCatalogueClassifier{}, reads)}, VerifyIsolation: func(c context.Context) error { return c.Err() }, Cleanup: func() {}}, nil
				}
			} else {
				raw, _ = json.Marshal(store.BotMessageRequest{Version: f.b.Version, Instructions: "Compare twelve independent public observations.", IdempotencyKey: "profile"})
				receipt = &store.BotMessageReceipt{}
				err = json.Unmarshal(f.request("POST", f.path+"/messages", string(raw), 202), receipt)
				if err != nil {
					t.Fatal(err)
				}
			}
			seedStart := time.Now()
			seedProgressProfileHistory(t, f, receipt.Run, scenario.ledgerRows)
			seedElapsed = time.Since(seedStart)
			worker, err := daemon.NewBotWorker(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Stop()
			started := time.Now()
			prior = started
			stageCtx, cancelStage := context.WithTimeout(pollCtx, 30*time.Second)
			defer cancelStage()
			if err = worker.Poll(stageCtx); err != nil {
				t.Fatalf("profile poll: %v (script=%v requests=%d reads=%d)", err, script.err, script.requests, completedReads())
			}
			if script.err != nil || script.requests > progressProfileMaxRequests {
				t.Fatalf("profile script: %v requests=%d", script.err, script.requests)
			}
			elapsed := time.Since(started)
			run, err := f.repo.GetRun(f.ctx, f.b.ID, receipt.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Status != store.RunSucceeded || run.Usage.ToolCalls != 12 || completedReads() != 12 || f.pool.calls != 12 {
				sourceResponses, _ := json.Marshal(progressPrivateResponses(t, f))
				t.Logf("private source responses: %s", sourceResponses)
				t.Fatalf("status=%s usage=%+v reads=%d transport_calls=%d report=%+v", run.Status, run.Usage, completedReads(), f.pool.calls, run.Report)
			}
			if mandated && calls.Load() != 12 {
				t.Fatalf("source calls=%d", calls.Load())
			}
			t.Logf("mandated=%t ledger_rows=%d reads=%d payload_bytes=%d worker_elapsed=%s history_seed_elapsed=%s", mandated, scenario.ledgerRows, completedReads(), len(payload), elapsed, seedElapsed)
		})
	}
}

// Seed owned historical activity before claiming the measured run. Clone the
// production scope envelope, retain real inline payload bytes/digests and advance
// the Bot sequence atomically; no authority, dispatch or result is manufactured.
func seedProgressProfileHistory(t *testing.T, f *interactiveHTTPFixture, run store.BotRun, rows int) {
	t.Helper()
	if rows == 0 {
		return
	}
	path := filepath.Join(f.dataDir, "orgs", "interactive", "personal", f.b.OwnerID.String()+".db")
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var sequence int64
	if err = tx.QueryRowContext(f.ctx, "SELECT last_seq FROM bots WHERE id = ? AND active_run_id IS NULL", f.b.ID.String()).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err = tx.QueryRowContext(f.ctx, "SELECT payload FROM bot_outbox WHERE bot_id = ? ORDER BY sequence DESC LIMIT 1", f.b.ID.String()).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var envelope map[string]string
	if err = json.Unmarshal(payload, &envelope); err != nil {
		t.Fatal(err)
	}
	var template map[string]json.RawMessage
	if err = json.Unmarshal([]byte(envelope["bot_record_v2"]), &template); err != nil {
		t.Fatal(err)
	}
	statement, err := tx.PrepareContext(f.ctx, "INSERT INTO bot_outbox (id, bot_id, sequence, kind, deduplication_key, payload, available_at, created_at, worker_id, fence, attempts, last_error) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', 0, 0, '')")
	if err != nil {
		t.Fatal(err)
	}
	defer statement.Close()
	for i := 0; i < rows; i++ {
		seq := sequence + int64(i) + 1
		at := run.CreatedAt.Add(-time.Duration(rows-i) * time.Second).UTC()
		activity := store.BotActivity{BotID: f.b.ID, RunID: &run.ID, Sequence: seq, Kind: store.BotActivityRun, Payload: json.RawMessage(`{"note":"old scoped activity"}`), CreatedAt: at}
		body, err := json.Marshal(map[string]any{"schema_version": store.BotSchemaVersion, "activity": activity})
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(body)
		record, err := json.Marshal(map[string]any{"schema_version": store.BotSchemaVersion, "bot_id": f.b.ID, "run_id": run.ID, "sequence": seq, "kind": activity.Kind, "created_at": at, "runtime_scope": template["runtime_scope"], "inline": body, "size_bytes": len(body), "sha256": fmt.Sprintf("%x", digest)})
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(map[string]string{"bot_record_v2": string(record)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = statement.ExecContext(f.ctx, uuid.NewString(), f.b.ID.String(), seq, string(activity.Kind), fmt.Sprintf("progress:%s:%d", run.ID, seq), payload, at, at); err != nil {
			t.Fatal(err)
		}
	}
	result, err := tx.ExecContext(f.ctx, "UPDATE bots SET last_seq = ? WHERE id = ? AND last_seq = ? AND active_run_id IS NULL", sequence+int64(rows), f.b.ID.String(), sequence)
	if err != nil {
		t.Fatal(err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		t.Fatalf("historical sequence update affected=%d: %v", affected, err)
	}
	var count int
	if err = tx.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM bot_outbox WHERE bot_id = ? AND sequence > ?", f.b.ID.String(), sequence).Scan(&count); err != nil || count != rows {
		t.Fatalf("historical rows=%d want=%d: %v", count, rows, err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Exercise the production decoder, not only the physical row count.
	decoded := 0
	for after := sequence; decoded < rows; {
		activities, err := f.repo.ListActivity(f.ctx, f.b.ID, after, 100)
		if err != nil || len(activities) == 0 {
			t.Fatalf("decode historical activities after %d: %v", after, err)
		}
		for _, activity := range activities {
			if activity.Sequence != after+1 || activity.Kind != store.BotActivityRun || activity.RunID == nil || *activity.RunID != run.ID || string(activity.Payload) != `{"note":"old scoped activity"}` {
				t.Fatalf("invalid historical activity: %+v", activity)
			}
			after = activity.Sequence
			decoded++
		}
	}
	if decoded != rows {
		t.Fatalf("decoded historical rows=%d want=%d", decoded, rows)
	}
}
