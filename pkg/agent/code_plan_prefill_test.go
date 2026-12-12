package agent

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

func TestCodePlanContinuationRequestOnly(t *testing.T) {
	r := NewPlanRuntimeFromSnapshot(codeExecutionFixture(CodePlanRunToCompletion), PlanRuntimeOptions{CodeExecution: true})
	l := newCodePlanLoop(WithPlanRuntime(context.Background(), r))
	history := []*genai.Content{genai.NewContentFromText("work", "user"), genai.NewContentFromText("Shall I continue?", "model")}
	if resume, err := l.resume(context.Background()); !resume || err != nil {
		t.Fatal(resume, err)
	}
	// Transient dispatch retries must reconstruct the same valid request tail.
	for i := 0; i < 2; i++ {
		req := &model.LLMRequest{Contents: history}
		if _, err := l.beforeModel(nil, req); err != nil {
			t.Fatal(err)
		}
		if len(req.Contents) != 3 || req.Contents[2].Role != "user" || !strings.Contains(req.Contents[2].Parts[0].Text, "not user-authored") {
			t.Fatal("missing request-only continuation", req.Contents)
		}
		if len(history) != 2 || history[1].Role != "model" {
			t.Fatal("history changed")
		}
	}
	l.observe(&session.Event{LLMResponse: model.LLMResponse{Content: genai.NewContentFromText("continuing", "model"), Partial: true}})
	if !l.continuationPending {
		t.Fatal("partial response consumed retry control")
	}
	l.observe(&session.Event{LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call", Name: "tool"}}}}}})
	req := &model.LLMRequest{Contents: history}
	l.beforeModel(nil, req)
	if len(req.Contents) != 2 {
		t.Fatal("ordinary tool dispatch received continuation")
	}
}

func TestCodePlanContinuationInputBoundary(t *testing.T) {
	r := NewPlanRuntimeFromSnapshot(codeExecutionFixture(CodePlanRunToCompletion), PlanRuntimeOptions{CodeExecution: true})
	l := newCodePlanLoop(WithPlanRuntime(context.Background(), r))
	l.observe(&session.Event{LLMResponse: model.LLMResponse{Content: &genai.Content{
		Role: "user",
		Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			Name: "tool", Response: map[string]any{"requires_user_input": true},
		}}},
	}}})
	if resume, err := l.resume(context.Background()); resume || err != nil {
		t.Fatal("resumed across input boundary", resume, err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("Waiting for you.", "model")}}
	l.beforeModel(nil, req)
	if len(req.Contents) != 1 {
		t.Fatal("input boundary fabricated continuation")
	}
}
