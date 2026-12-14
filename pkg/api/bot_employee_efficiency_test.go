package api_test

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/daemon"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// A deterministic Employee owns two turns on one real private worker. The model
// is resolved through the production daemon factory; no worker/evidence is seeded.
type efficiencyEmployeeModel struct {
	t                                                       *testing.T
	assessment                                              func(*model.LLMRequest) (*model.LLMResponse, bool)
	employeeCalls, workerCalls, reviewCalls, auxiliaryCalls int
	workerID                                                string
	payload                                                 string
	beforeReview                                            func()
}

func (*efficiencyEmployeeModel) Name() string { return "interactive-http" }
func (m *efficiencyEmployeeModel) GenerateContent(_ context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		prompt := ""
		if q.Config != nil && q.Config.SystemInstruction != nil {
			for _, p := range q.Config.SystemInstruction.Parts {
				prompt += p.Text
			}
		}
		var content *genai.Content
		if strings.HasPrefix(prompt, "BOT_WORK_REVIEW_V1") {
			m.reviewCalls++
			var in struct {
				store.BotWorkState
				Items []struct {
					ID   string `json:"id"`
					Text string `json:"text"`
				} `json:"content_items"`
			}
			if err := json.Unmarshal([]byte(q.Contents[0].Parts[0].Text), &in); err != nil {
				m.t.Fatal(err)
			}
			if in.Candidate == nil || in.Candidate.Digest != in.Candidate.ContentDigest() {
				m.t.Fatal("candidate digest changed")
			}
			bodies := 0
			for key, body := range in.Candidate.Bodies {
				if strings.HasPrefix(key, "tool-response:receipt-call-") {
					if !strings.Contains(body, m.payload) || strings.Contains(body, "forged") {
						m.t.Fatalf("exact persisted long response missing: key=%s body=%s payload_bytes=%d", key, body, len(m.payload))
					}
					bodies++
				}
			}
			if bodies != 2 || len(in.AgentWork.Evidence) != 4 {
				m.t.Fatalf("unique evidence=%+v bodies=%d", in.AgentWork.Evidence, bodies)
			}
			criteria := []store.BotCriterionAssessment{}
			for _, c := range in.Criteria {
				if !c.Excluded {
					criteria = append(criteria, store.BotCriterionAssessment{CriterionID: c.ID, Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + in.Candidate.Digest}, Explanation: "Inspected exact immutable scoped bytes."})
				}
			}
			items := []any{}
			for _, item := range in.Items {
				items = append(items, map[string]any{"item_id": item.ID, "claim_type": "nonfactual", "execution_sources": []string{}, "relevance": "satisfied", "support": "satisfied", "explanation": "Describes the scoped result without asserting external effects.", "sources": []any{}})
			}
			raw, _ := json.Marshal(map[string]any{"candidate_digest": in.Candidate.Digest, "criteria": criteria, "content_assessments": items})
			content = genai.NewContentFromText(string(raw), "model")
		} else if response, ok := m.assessment(q); ok {
			m.auxiliaryCalls++
			yield(response, nil)
			return
		} else if _, ok := q.Tools["employee_chat"]; ok {
			m.employeeCalls++
			if m.employeeCalls <= 2 {
				args := map[string]any{"message": "Read receipt.txt and report the exact scoped result."}
				if m.employeeCalls == 2 {
					for _, c := range q.Contents {
						for _, p := range c.Parts {
							if p.FunctionResponse != nil && p.FunctionResponse.Name == "employee_chat" {
								if id, ok := p.FunctionResponse.Response["worker_id"].(string); ok {
									m.workerID = id
								}
							}
						}
					}
					if m.workerID == "" {
						m.t.Fatal("private worker handle missing")
					}
					args["worker_id"] = m.workerID
					args["message"] = "Check the same receipt again using your retained conversation before I deliver."
				}
				content = &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "employee-call-" + string(rune('0'+m.employeeCalls)), Name: "employee_chat", Args: args}}}}
			} else {
				m.beforeReview()
				content = genai.NewContentFromText("Observed scoped result.", "model")
			}
		} else if len(q.Tools) == 0 && (q.Config == nil || len(q.Config.Tools) == 0) {
			m.auxiliaryCalls++
			content = genai.NewContentFromText("Scoped receipt conversation retained.", "model")
		} else {
			m.workerCalls++
			if m.workerCalls == 3 {
				retained := false
				for _, c := range q.Contents {
					for _, p := range c.Parts {
						if p.FunctionResponse != nil && p.FunctionResponse.ID == "receipt-call-1" {
							retained = true
						}
					}
				}
				if !retained {
					m.t.Fatal("same private worker lost the prior turn's tool response")
				}
			}
			if m.workerCalls%2 == 1 {
				content = &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "receipt-call-" + string(rune('0'+m.workerCalls)), Name: "execute_tool", Args: map[string]any{"name": "read_file", "arguments": map[string]any{"path": "receipt.txt"}}}}}}
			} else {
				content = genai.NewContentFromText("Observed scoped result.", "model")
			}
		}
		yield(&model.LLMResponse{Content: content, TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 5, CandidatesTokenCount: 3, TotalTokenCount: 8}}, nil)
	}
}

// This composed HTTP/SQLite fixture measures work bounds, not paid-provider speed.
func TestEmployeeEfficiencyHTTPAcceptance(t *testing.T) { runEmployeeEfficiencyHTTP(t, false) }

// Exercises actual HTTP admission and production daemon factories, not a helper-only index.
func TestEmployeeConstructionHTTPAcceptance(t *testing.T) { runEmployeeEfficiencyHTTP(t, true) }

func runEmployeeEfficiencyHTTP(t *testing.T, construction bool) {
	backing := newInteractiveHTTPDatabase(t)
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f := newInteractiveHTTPFixtureWithDatabase(t, backing, "read_file", map[string]any{"path": "receipt.txt"}, []string{"chat", "tool:execute"}, scope)
			f.worker.Stop()
			payload := strings.Repeat("isolated receipt ", 2000)
			f.pool.callOverride = func(name string, _ map[string]interface{}) (json.RawMessage, error) {
				if name != "read_file" {
					t.Fatalf("unexpected effect %s", name)
				}
				return json.Marshal(map[string]any{"content": payload})
			}
			mdl := &efficiencyEmployeeModel{t: t, assessment: f.model.assessment, payload: payload}
			cfg := f.workerConfig
			cfg.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return mdl, nil
			}
			worker, err := daemon.NewBotWorker(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Stop()
			var mu sync.Mutex
			counts := map[entstore.BotExecutionCounter]int64{}
			purposes := map[entstore.BotExecutionPurpose]int64{}
			var timings []entstore.BotExecutionTiming
			beforeReview := map[entstore.BotExecutionCounter]int64{}
			mdl.beforeReview = func() {
				mu.Lock()
				defer mu.Unlock()
				for k, v := range counts {
					beforeReview[k] = v
				}
			}
			ctx := entstore.WithBotExecutionCounterObserver(f.ctx, func(v entstore.BotExecutionCount) {
				mu.Lock()
				defer mu.Unlock()
				counts[v.Counter] += v.Count
				if v.Counter == entstore.BotCounterModelAttempt {
					purposes[v.Purpose] += v.Count
				}
			})
			ctx = entstore.WithBotExecutionObserver(ctx, func(v entstore.BotExecutionTiming) { mu.Lock(); defer mu.Unlock(); timings = append(timings, v) })
			raw, _ := json.Marshal(map[string]any{"version": f.b.Version, "instructions": "Read receipt.txt, verify the result again with the same private worker, and report the scoped result.", "idempotency_key": "efficiency"})
			var receipt store.BotMessageReceipt
			if err := json.Unmarshal(f.request("POST", f.path+"/messages", string(raw), 202), &receipt); err != nil {
				t.Fatal(err)
			}
			// Historical explicit evidence review remains enforced without downgrading to legacy.
			pinReviewedHTTPAttempt(t, f, receipt.Run)
			if err := worker.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			var run store.BotRun
			if err := json.Unmarshal(f.request("GET", f.path+"/runs/"+receipt.Run.ID.String(), "", 200), &run); err != nil {
				t.Fatal(err)
			}
			if run.Status != store.RunSucceeded || run.Report.Summary != "Observed scoped result." || f.pool.calls != 2 || mdl.employeeCalls != 3 || mdl.workerCalls != 4 || mdl.reviewCalls != 1 {
				t.Fatalf("outcome=%+v employee=%d worker=%d review=%d auxiliary=%d tools=%d", run, mdl.employeeCalls, mdl.workerCalls, mdl.reviewCalls, mdl.auxiliaryCalls, f.pool.calls)
			}
			mu.Lock()
			defer mu.Unlock()
			if counts[entstore.BotCounterWorkerConstruction] != 1 || counts[entstore.BotCounterEvidenceHydration]-beforeReview[entstore.BotCounterEvidenceHydration] != 4 || counts[entstore.BotCounterResponseSerialization]-beforeReview[entstore.BotCounterResponseSerialization] != 4 || purposes[entstore.BotPurposeFormatCorrection] != 0 || purposes[entstore.BotPurposeRepair] != 0 {
				t.Fatalf("unexpected duplicate work counts=%v purposes=%v", counts, purposes)
			}
			if counts[entstore.BotCounterModelAttempt] != int64(mdl.reviewCalls) || mdl.auxiliaryCalls != 2 {
				t.Fatalf("physical assessment calls changed counts=%v auxiliary=%d", counts, mdl.auxiliaryCalls)
			}
			indexBuilds := counts[launcher.ChatCounterIndexBuild]
			if construction && indexBuilds != 3 {
				t.Fatalf("Employee and private worker final indexes=%d, want 3 (legacy rebuild path: 6)", indexBuilds)
			}
			t.Logf("physical final indexes=%d; same-handle worker constructions=%d", indexBuilds, counts[entstore.BotCounterWorkerConstruction])
			if entstore.BotExecutionIntervalUnion(timings) <= 0 {
				t.Fatal("execution timing missing")
			}
			t.Logf("Employee=%d private producer=%d review=%d auxiliary=%d counts=%v purposes=%v execution_union=%s", mdl.employeeCalls, mdl.workerCalls, mdl.reviewCalls, mdl.auxiliaryCalls, counts, purposes, entstore.BotExecutionIntervalUnion(timings))
		})
	}
}
