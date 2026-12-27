package session

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// toolStep appends one model tool call and its ~size-char result.
func toolStep(h []*genai.Content, i, size int) []*genai.Content {
	id := fmt.Sprintf("call-%d", i)
	return append(h,
		&genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: id, Name: "read_file", Args: map[string]any{"path": fmt.Sprintf("f%d", i)}}}}},
		&genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: id, Name: "read_file", Response: map[string]any{"content": fmt.Sprintf("step-%d ", i) + strings.Repeat("x", size)}}}}},
	)
}

// A long tool loop past the threshold, where the session store keeps the
// full history (no persistence hook, as in Studio/Bot turns), must summarize
// once per threshold crossing and keep every step after the compaction.
func TestStickyCompactionSummarizesOncePerCrossing(t *testing.T) {
	c := NewCompactor(10_000) // threshold 7000 estimated tokens
	calls := 0
	c.LLM = func(context.Context, string) (string, error) { calls++; return fmt.Sprintf("summary-%d", calls), nil }

	history := []*genai.Content{makeContent("user", "do the long task")}
	firstCompactionAt := -1
	for i := 0; i < 60; i++ {
		history = toolStep(history, i, 1500) // ~500 tokens per step
		req := &model.LLMRequest{Contents: append([]*genai.Content(nil), history...)}
		if _, err := c.BeforeModelCallback()(nil, req); err != nil {
			t.Fatal(err)
		}
		if calls > 0 && firstCompactionAt < 0 {
			firstCompactionAt = i
		}
		if est := EstimateTokens(req.Contents); est > 7000+600 {
			t.Fatalf("step %d: request still over threshold after compaction: %d", i, est)
		}
		// The newest step always reaches the model in full.
		if !strings.Contains(fmt.Sprint(req.Contents[len(req.Contents)-1].Parts[0].FunctionResponse.Response), fmt.Sprintf("step-%d ", i)) {
			t.Fatalf("step %d: newest tool result missing", i)
		}
		// Every step since the first compaction (beyond the preserve window)
		// stays in full until the next threshold crossing.
		if i == firstCompactionAt+3 && firstCompactionAt >= 0 && calls == 1 {
			joined := contentsText(req.Contents)
			for j := firstCompactionAt + 1; j <= i; j++ {
				if !strings.Contains(joined, fmt.Sprintf("step-%d ", j)) {
					t.Fatalf("step %d lost after compaction at %d", j, firstCompactionAt)
				}
			}
		}
	}
	if firstCompactionAt < 0 {
		t.Fatal("never compacted")
	}
	// 60 steps * ~500 tokens = ~30k tokens; with ~7k per window and the
	// preserved tail, a handful of crossings — never one per step.
	if calls > 12 {
		t.Fatalf("summarizer ran %d times for 60 steps; expected once per threshold crossing", calls)
	}
}

// A history that no longer starts with the compacted prefix (e.g. a
// different session or an edited history) is never spliced.
func TestStickyCompactionIgnoresChangedPrefix(t *testing.T) {
	c := NewCompactor(10_000)
	c.LLM = func(context.Context, string) (string, error) { return "summary", nil }
	history := []*genai.Content{makeContent("user", "task A")}
	for i := 0; i < 20; i++ {
		history = toolStep(history, i, 1500)
	}
	req := &model.LLMRequest{Contents: append([]*genai.Content(nil), history...)}
	_, _ = c.BeforeModelCallback()(nil, req)
	other := []*genai.Content{makeContent("user", "task B"), makeContent("model", "short answer")}
	req2 := &model.LLMRequest{Contents: append([]*genai.Content(nil), other...)}
	_, _ = c.BeforeModelCallback()(nil, req2)
	if len(req2.Contents) != 2 || req2.Contents[0].Parts[0].Text != "task B" {
		t.Fatalf("unrelated history was spliced: %v", req2.Contents)
	}
}

func contentsText(contents []*genai.Content) string {
	var b strings.Builder
	for _, c := range contents {
		for _, p := range c.Parts {
			b.WriteString(p.Text)
			if p.FunctionResponse != nil {
				b.WriteString(fmt.Sprint(p.FunctionResponse.Response["content"]))
			}
		}
	}
	return b.String()
}
