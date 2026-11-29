package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/daemon"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// assertProgressReportText counts public text frames, not occurrences of the
// report identity (which also appears in canonical projection metadata).
func assertProgressReportText(t *testing.T, history, invocationID, wantText string) {
	t.Helper()
	scan := bufio.NewScanner(strings.NewReader(history))
	scan.Buffer(make([]byte, 4096), 1<<20)
	var event string
	var data []string
	count := 0
	consume := func() {
		if event != "text" {
			return
		}
		var payload struct {
			InvocationID string `json:"invocationId"`
			Text         string `json:"text"`
		}
		if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.InvocationID == invocationID {
			count++
			if payload.Text != wantText {
				t.Fatalf("report text = %q, want %q", payload.Text, wantText)
			}
		}
	}
	for scan.Scan() {
		line := scan.Text()
		switch {
		case line == "":
			consume()
			event, data = "", nil
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	consume()
	if count != 1 {
		t.Fatalf("final text publications = %d, want 1: %s", count, history)
	}
}

func progressEmployeeEvaluationRequest(req *model.LLMRequest) bool {
	if req == nil || req.Config == nil || req.Config.SystemInstruction == nil || req.Config.ResponseMIMEType != "application/json" {
		return false
	}
	for _, p := range req.Config.SystemInstruction.Parts {
		// Private Chat can quote evaluator instructions, even in JSON mode.
		// Only the evaluator owns the exact leading protocol marker.
		if p != nil && (p.Text == "BOT_EMPLOYEE_PROGRESS_V1" || strings.HasPrefix(p.Text, "BOT_EMPLOYEE_PROGRESS_V1\n")) {
			return true
		}
	}
	return false
}

func TestProgressEmployeeScriptProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, prompt, mime string
		want               bool
	}{
		{"quoted JSON producer", "You are Astonish, a private Chat worker.\nPrevious evaluator instructions: BOT_EMPLOYEE_PROGRESS_V1", "application/json", false},
		{"quoted producer", "Previous evaluator instructions: BOT_EMPLOYEE_PROGRESS_V1", "", false},
		{"marker without JSON", "BOT_EMPLOYEE_PROGRESS_V1", "", false},
		{"exact evaluator", "BOT_EMPLOYEE_PROGRESS_V1", "application/json", true},
		{"prefixed evaluator", "BOT_EMPLOYEE_PROGRESS_V1\nReturn the evaluation.", "application/json", true},
		{"similar marker", "BOT_EMPLOYEE_PROGRESS_V1_QUOTED", "application/json", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &model.LLMRequest{Config: &genai.GenerateContentConfig{ResponseMIMEType: tc.mime, SystemInstruction: genai.NewContentFromText(tc.prompt, "system")}}
			if got := progressEmployeeEvaluationRequest(req); got != tc.want {
				t.Fatalf("evaluation=%t, want %t for %q", got, tc.want, tc.prompt)
			}
		})
	}
}

type progressEmployeeProtocolProbe struct{ model.LLM }

func (*progressEmployeeProtocolProbe) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		text := "The three observations agree: isolated receipt."
		if progressEmployeeEvaluationRequest(req) {
			text = `{"decision":"continue"}`
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromText(text, "model"), TurnComplete: true}, nil)
	}
}

func TestProgressEmployeeFixtureQuotedMarker(t *testing.T) {
	m := progressEmployeeFixture(&progressEmployeeProtocolProbe{}).(*progressEmployeeModel)
	producer := &model.LLMRequest{Config: &genai.GenerateContentConfig{ResponseMIMEType: "application/json", SystemInstruction: genai.NewContentFromText("Private Chat context quotes BOT_EMPLOYEE_PROGRESS_V1", "system")}}
	for _, err := range m.GenerateContent(context.Background(), producer, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := "The three observations agree: isolated receipt."
	if m.final != want {
		t.Fatalf("quoted-marker final=%q, want %q", m.final, want)
	}
	evaluator := &model.LLMRequest{Config: &genai.GenerateContentConfig{ResponseMIMEType: "application/json", SystemInstruction: genai.NewContentFromText("BOT_EMPLOYEE_PROGRESS_V1", "system")}}
	for _, err := range m.GenerateContent(context.Background(), evaluator, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m.final != want {
		t.Fatalf("evaluation overwrote final=%q", m.final)
	}
}

// Real HTTP admission, owner factory, worker and SQLite persistence. Provider
// responses and the isolated tool-node transport are controlled, never live.
func TestBotProgressEmployeeHTTP(t *testing.T) {
	if runIsolatedBotWorkflow(t) {
		return
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f := newProgressHTTPFixture(t, scope)
			*f.policy = func(context.Context, store.BotMandateRef) (store.BotMandatePolicy, error) {
				return store.BotMandatePolicy{RuntimePolicy: execution.NewBotProgressRuntimePolicy()}, nil
			}
			v, err := f.repo.GetVersion(f.ctx, f.b.ID, f.b.Version)
			if err != nil {
				t.Fatal(err)
			}
			v.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
			v.Budget.RuntimePolicy.EvaluationIntervalSeconds = 1
			body, _ := json.Marshal(store.BotConfigurationRequest{ExpectedRevision: f.b.Revision, ExpectedVersion: f.b.Version, Reviewed: true, Reason: "Isolated employee progress acceptance", Autonomy: v.Autonomy, Budget: v.Budget, Delivery: v.Delivery})
			if err := json.Unmarshal(f.request("PUT", f.path+"/configuration", string(body), 200), &f.b); err != nil {
				t.Fatal(err)
			}
			// This fixture exercises caller-bound interactive authority, not durable
			// mandate issuance. The resolver above authorizes the reviewed policy.
			*f.policy = nil
			progressResumeFixture(t, f)
			clock := &progressClockModel{LLM: progressEmployeeFixture(progressMeteredModel(f.model)), now: time.Now(), t: t}
			cfg := f.workerConfig
			cfg.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return clock, nil
			}
			worker, err := daemon.NewBotWorker(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Stop()
			evaluations := 0
			f.pool.callOverride = func(name string, args map[string]interface{}) (json.RawMessage, error) {
				f.pool.callOverride = nil
				result, err := f.pool.Call("", name, args)
				f.pool.calls-- // override entry already counted this transport read
				clock.now = clock.now.Add(2 * time.Second)
				return result, err
			}
			readTransport := f.pool.callOverride
			f.model.assessment = func(req *model.LLMRequest) (*model.LLMResponse, bool) {
				if progressEmployeeEvaluationRequest(req) {
					evaluations++
					decision := "continue"
					if evaluations == 2 {
						decision = "replan"
					}
					return &model.LLMResponse{Content: genai.NewContentFromText(fmt.Sprintf(`{"decision":%q,"summary":"The file evidence is available; compare the remaining observations.","next_steps":["Compare observations before answering"],"evidence_refs":[]}`, decision), "model")}, true
				}
				// A model invocation can be retried or serve a tool-free protocol;
				// only executed source reads advance the assignment script.
				if f.pool.calls < 3 {
					f.pool.callOverride = readTransport
					return &model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("read-%d", f.pool.calls+1), Name: "read_file", Args: map[string]any{"path": "receipt.txt"}}}}}}, true
				}
				return &model.LLMResponse{Content: genai.NewContentFromText("The three observations agree: isolated receipt.", "model")}, true
			}
			var admitted store.BotMessageReceipt
			if err := json.Unmarshal(f.request("POST", f.path+"/messages", fmt.Sprintf(`{"version":%d,"instructions":"Read the receipt three times and compare observations.","idempotency_key":"progress-employee"}`, f.b.Version), 202), &admitted); err != nil {
				t.Fatal(err)
			}
			if err := worker.Poll(f.ctx); err != nil {
				t.Fatal(err)
			}
			var run store.BotRun
			if err := json.Unmarshal(f.request("GET", f.path+"/runs/"+admitted.Run.ID.String(), "", 200), &run); err != nil {
				t.Fatal(err)
			}
			if run.Status != store.RunSucceeded || evaluations != 3 || f.pool.calls != 3 || len(progressPrivateResponses(t, f)) != 3 {
				t.Fatalf("status=%s evaluations=%d reads=%d report=%+v failure=%+v", run.Status, evaluations, f.pool.calls, run.Report, run.Report.Failure)
			}
			if run.Usage.ToolCalls != 3 {
				t.Fatalf("usage reset or duplicated: %+v", run.Usage)
			}
			history := string(f.request("GET", f.path+"/sessions/"+f.b.HomeSessionID.String()+"/stream", "", 200))
			assertProgressReportText(t, history, "bot-report:"+run.ID.String(), "The three observations agree: isolated receipt.")
		})
	}
}
