package api_test

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// The progress fixture follows the actual Employee/private Chat split. Only
// private Chat consumes the source script; tool-free progress and presentation
// requests retain their own protocols. No source response is manufactured.
type progressEmployeeModel struct {
	model.LLM
	started         bool
	restoreDispatch bool
	final           string
}

// progressEmployeeReviewObserver is an optional fixture capability. Observing a
// tool-free review must not advance the executable source script or its ledger.
type progressEmployeeReviewObserver interface {
	ObserveProgressEmployeeReview(context.Context, *model.LLMRequest) error
}

func progressEmployeeFixture(llm model.LLM) model.LLM { return &progressEmployeeModel{LLM: llm} }

// progressEmployeeRestoringFixture treats a restored employee_chat response as
// the completed private dispatch, so a fresh worker resumes instead of
// re-dispatching. Since #684 the private worker completes before the Employee
// yields at its own progress boundary.
func progressEmployeeRestoringFixture(llm model.LLM) model.LLM {
	return &progressEmployeeModel{LLM: llm, restoreDispatch: true}
}

func (m *progressEmployeeModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		prompt := ""
		if req.Config != nil && req.Config.SystemInstruction != nil {
			for _, p := range req.Config.SystemInstruction.Parts {
				prompt += p.Text
			}
		}
		employee := strings.Contains(prompt, "You are the Employee and the only author")
		if req.Config != nil {
			for _, ts := range req.Config.Tools {
				for _, d := range ts.FunctionDeclarations {
					if d.Name == "employee_chat" {
						employee = true
					}
				}
			}
		}
		if strings.Contains(prompt, "BOT_EMPLOYEE_PRESENTATION_V1") {
			var facts struct {
				Digest string `json:"source_digest"`
			}
			for _, c := range req.Contents {
				for _, p := range c.Parts {
					_ = json.Unmarshal([]byte(p.Text), &facts)
				}
			}
			raw, _ := json.Marshal(map[string]string{"source_digest": facts.Digest, "text": m.final})
			yield(&model.LLMResponse{Content: genai.NewContentFromText(string(raw), "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 5, CandidatesTokenCount: 3, TotalTokenCount: 8}}, nil)
			return
		}
		if response, ok := progressEmployeeReceiptReview(req); ok {
			if observer, ok := m.LLM.(progressEmployeeReviewObserver); ok {
				if err := observer.ObserveProgressEmployeeReview(ctx, req); err != nil {
					yield(nil, err)
					return
				}
			}
			yield(response, nil)
			return
		}
		if employee {
			// A fresh worker restores the Employee transcript; an employee_chat
			// response already in history means the private dispatch completed.
			// Opt-in: process-restart journeys deliberately dispatch again.
			if !m.started && m.restoreDispatch {
				for _, c := range req.Contents {
					for _, p := range c.Parts {
						if p.FunctionResponse != nil && p.FunctionResponse.Name == "employee_chat" {
							m.started = true
							if text, ok := p.FunctionResponse.Response["private_text"].(string); ok && text != "" {
								m.final = text
							}
						}
					}
				}
			}
			if !m.started {
				m.started = true
				// A fresh worker may re-dispatch after a restored dispatch; reusing
				// the transcript's call ID would be a duplicate model call identity.
				callID := "progress-private"
				for _, c := range req.Contents {
					for _, p := range c.Parts {
						if p.FunctionCall != nil && p.FunctionCall.Name == "employee_chat" && p.FunctionCall.ID == callID {
							callID = "progress-private-" + uuid.NewString()
						}
					}
				}
				yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: callID, Name: "employee_chat", Args: map[string]any{"message": "Carry out the original assignment using the scoped source tools and saved evidence."}}}}}, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 5, CandidatesTokenCount: 3, TotalTokenCount: 8}}, nil)
			} else {
				yield(&model.LLMResponse{Content: genai.NewContentFromText(m.final, "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 5, CandidatesTokenCount: 3, TotalTokenCount: 8}}, nil)
			}
			return
		}
		rawRequest, _ := json.Marshal(req.Contents)
		for response, err := range m.LLM.GenerateContent(ctx, req, stream) {
			if !progressEmployeeEvaluationRequest(req) && response != nil && response.Content != nil {
				for _, p := range response.Content.Parts {
					if p.Text != "" && !p.Thought && response.FinishReason != genai.FinishReasonMaxTokens && (!strings.Contains(string(rawRequest), "Synthesis reserve has begun") || response.TurnComplete || response.FinishReason == genai.FinishReasonStop) {
						m.final = p.Text
					}
				}
			}
			if !yield(response, err) {
				return
			}
		}
	}
}

// Review is a separate protocol: exact receipt claims require captured bytes.
func progressEmployeeReceiptReview(req *model.LLMRequest) (*model.LLMResponse, bool) {
	if req == nil || req.Config == nil || req.Config.SystemInstruction == nil || len(req.Config.SystemInstruction.Parts) == 0 || !strings.HasPrefix(req.Config.SystemInstruction.Parts[0].Text, "BOT_WORK_REVIEW_V1") {
		return nil, false
	}
	var in struct {
		store.BotWorkState
		Items []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"content_items"`
		Sources map[string]string `json:"content_sources"`
	}
	if len(req.Contents) == 0 || len(req.Contents[0].Parts) == 0 || json.Unmarshal([]byte(req.Contents[0].Parts[0].Text), &in) != nil || in.Candidate == nil || in.EmployeeReviewPolicy != store.BotEmployeeReviewEvidenceBoundV1 {
		return nil, false
	}
	items := []any{}
	accepted := len(in.Items) > 0
	for _, item := range in.Items {
		support := "unverified"
		sources := []any{}
		switch item.Text {
		case "The source says isolated receipt.", "The saved evidence confirms isolated receipt.", "The three observations agree: isolated receipt.", "All three saved observations agree: isolated receipt.":
			for ref, text := range in.Sources {
				if strings.Contains(text, "isolated receipt") {
					sources = append(sources, map[string]any{"ref": ref, "quote": "isolated receipt"})
					support = "satisfied"
					break
				}
			}
		}
		accepted = accepted && support == "satisfied"
		items = append(items, map[string]any{"item_id": item.ID, "claim_type": "factual", "execution_sources": []any{}, "relevance": "satisfied", "support": support, "explanation": "Checked the scripted receipt claim against captured source bytes", "sources": sources})
	}
	criteria := []store.BotCriterionAssessment{}
	for _, criterion := range in.Criteria {
		verdict := store.BotCriterionUnverified
		if accepted {
			verdict = store.BotCriterionSatisfied
		}
		criteria = append(criteria, store.BotCriterionAssessment{CriterionID: criterion.ID, Verdict: verdict, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + in.Candidate.Digest}, Explanation: "Checked captured receipt bytes"})
	}
	raw, _ := json.Marshal(map[string]any{"candidate_digest": in.Candidate.Digest, "criteria": criteria, "content_assessments": items})
	return &model.LLMResponse{Content: genai.NewContentFromText(string(raw), "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 5, CandidatesTokenCount: 3, TotalTokenCount: 8}}, true
}

func TestProgressEmployeeReceiptReviewEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, claim, source string
		accepted            bool
	}{
		{"saved-read", "The source says isolated receipt.", "isolated receipt", true},
		{"missing-read", "The source says isolated receipt.", "", false},
		{"unknown-claim", "The write completed successfully.", "isolated receipt", false},
		{"missing-claims", "", "isolated receipt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []map[string]string{}
			if tc.claim != "" {
				items = append(items, map[string]string{"id": "body:0:line:0", "text": tc.claim})
			}
			raw, _ := json.Marshal(map[string]any{
				"employee_review_policy": store.BotEmployeeReviewEvidenceBoundV1,
				"candidate":              map[string]string{"digest": "bound-candidate"},
				"criteria":               []map[string]string{{"id": "bound-criterion"}},
				"content_items":          items,
				"content_sources":        map[string]string{"source_7": tc.source},
			})
			req := &model.LLMRequest{Config: &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText("BOT_WORK_REVIEW_V1", "system")}, Contents: []*genai.Content{genai.NewContentFromText(string(raw), "user")}}
			response, ok := progressEmployeeReceiptReview(req)
			if !ok {
				t.Fatal("missing independent review")
			}
			var out struct {
				store.BotWorkReview
				Items []struct {
					ItemID  string                        `json:"item_id"`
					Support store.BotCriterionVerdict     `json:"support"`
					Sources []struct{ Ref, Quote string } `json:"sources"`
				} `json:"content_assessments"`
			}
			if err := json.Unmarshal([]byte(response.Content.Parts[0].Text), &out); err != nil {
				t.Fatal(err)
			}
			if out.CandidateDigest != "bound-candidate" || len(out.Criteria) != 1 || out.Criteria[0].CriterionID != "bound-criterion" || len(out.Items) != len(items) {
				t.Fatalf("lost review binding: %+v", out)
			}
			want := store.BotCriterionUnverified
			if tc.accepted {
				want = store.BotCriterionSatisfied
			}
			if out.Criteria[0].Verdict != want {
				t.Fatalf("verdict=%s want %s", out.Criteria[0].Verdict, want)
			}
			if len(out.Items) > 0 && (out.Items[0].Support != want || out.Items[0].ItemID != "body:0:line:0") {
				t.Fatalf("unbound content review: %+v", out.Items)
			}
			if tc.accepted && (len(out.Items[0].Sources) != 1 || out.Items[0].Sources[0].Ref != "source_7" || out.Items[0].Sources[0].Quote != "isolated receipt") {
				t.Fatalf("unbound source: %+v", out.Items)
			}
		})
	}
}
