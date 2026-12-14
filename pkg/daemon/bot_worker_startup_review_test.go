package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestStartupTitleReviewContract(t *testing.T) {
	m := &startupConflictModel{t: t}
	m.navigated.Store(true)
	for _, repair := range []bool{false, true} {
		for _, receipt := range []bool{false, true} {
			input := struct {
				store.BotWorkState
				workerContentInput
			}{
				store.BotWorkState{Candidate: &store.BotWorkCandidate{Digest: "digest", Text: "Example Domain"}, Criteria: []store.BotWorkCriterion{{ID: "title"}}},
				workerContentInput{Items: []workerContentItem{{ID: "body:0:line:0", Text: "Example Domain"}}, Sources: map[string]string{"source_1": "Example Domain"}},
			}
			if receipt {
				input.Sources = nil
				input.ExecutionEvidence = map[string]string{"tool-response:navigate": `{"title":"Example Domain","url":"https://example.com/"}`}
			}
			raw, _ := json.Marshal(input)
			properties := map[string]any{}
			if repair {
				properties["repair_kind"] = map[string]any{"type": "string"}
			}
			req := &model.LLMRequest{Config: &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText("BOT_WORK_REVIEW_V1", "system"), ResponseJsonSchema: map[string]any{"properties": properties}}, Contents: []*genai.Content{genai.NewContentFromText(string(raw), "user")}}
			for response, err := range m.GenerateContent(context.Background(), req, true) {
				if err != nil {
					t.Fatal(err)
				}
				text := response.Content.Parts[0].Text
				if !repair {
					var review struct {
						store.BotWorkReview
						Assessments []workerContentAssessment `json:"content_assessments"`
					}
					decoder := json.NewDecoder(strings.NewReader(text))
					decoder.DisallowUnknownFields()
					if err := decoder.Decode(&review); err != nil {
						t.Fatalf("ordinary review violates strict contract: %v", err)
					}
					if len(review.Assessments) != 1 || review.Assessments[0].Support != store.BotCriterionSatisfied {
						t.Fatalf("missing exact support: %+v", review)
					}
					if receipt {
						if review.Assessments[0].ClaimType != workerClaimExecution || len(review.Assessments[0].ExecutionSources) != 1 || review.Assessments[0].ExecutionSources[0].Quote != input.ExecutionEvidence["tool-response:navigate"] {
							t.Fatalf("navigation receipt not bound: %+v", review)
						}
					} else if len(review.Assessments[0].Sources) != 1 || review.Assessments[0].Sources[0].Quote != "Example Domain" {
						t.Fatalf("missing exact factual source: %+v", review)
					}
				} else {
					var review map[string]any
					_ = json.Unmarshal([]byte(text), &review)
					if review["repair_kind"] != "none" {
						t.Fatalf("missing repair protocol: %s", text)
					}
				}
			}
		}
	}

}
