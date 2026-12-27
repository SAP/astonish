package api

import (
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

func runnerEvent(role string, parts ...*genai.Part) *session.Event {
	return &session.Event{LLMResponse: model.LLMResponse{Content: &genai.Content{Role: role, Parts: parts}}}
}

func toolErrorEvent(name, msg string) *session.Event {
	return runnerEvent("user", &genai.Part{FunctionResponse: &genai.FunctionResponse{Name: name, Response: map[string]any{"error": msg}}})
}

func TestCompletionErrClearedByLaterModelStep(t *testing.T) {
	cr := newChatRunner("s1", "u1", "app", false)
	cr.observeCompletion(runnerEvent("model", &genai.Part{FunctionCall: &genai.FunctionCall{Name: "grep_search"}}))
	cr.observeCompletion(toolErrorEvent("grep_search", "regex parse error"))
	if err := cr.Completion().Err; err == nil || !strings.Contains(err.Error(), "regex parse error") {
		t.Fatalf("a tool error that ends the turn must be reported, got %v", err)
	}
	// The model recovers with another call, then answers.
	cr.observeCompletion(runnerEvent("model", &genai.Part{FunctionCall: &genai.FunctionCall{Name: "read_file"}}))
	cr.observeCompletion(runnerEvent("user", &genai.Part{FunctionResponse: &genai.FunctionResponse{Name: "read_file", Response: map[string]any{"content": "ok"}}}))
	cr.observeCompletion(runnerEvent("model", &genai.Part{Text: "done"}))
	c := cr.Completion()
	if c.Err != nil {
		t.Fatalf("recovered tool error must not be in the failure reason: %v", c.Err)
	}
	if !c.Final || c.FinalText != "done" {
		t.Fatalf("final answer lost: %+v", c)
	}

	// A later terminal tool error names only that error.
	cr.observeCompletion(runnerEvent("model", &genai.Part{FunctionCall: &genai.FunctionCall{Name: "browser_navigate"}}))
	cr.observeCompletion(toolErrorEvent("browser_navigate", "net::ERR_CONNECTION_REFUSED"))
	err := cr.Completion().Err
	if err == nil || !strings.Contains(err.Error(), "ERR_CONNECTION_REFUSED") || strings.Contains(err.Error(), "regex") {
		t.Fatalf("failure reason must be only the terminal error, got %v", err)
	}
}

func TestCompletionModelErrorStillReported(t *testing.T) {
	cr := newChatRunner("s1", "u1", "app", false)
	cr.observeCompletion(&session.Event{LLMResponse: model.LLMResponse{ErrorCode: "500", ErrorMessage: "boom"}})
	cr.observeCompletion(runnerEvent("model", &genai.Part{Text: "later"}))
	if err := cr.Completion().Err; err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("model errors are not cleared, got %v", err)
	}
}

func TestPromptNetworkDenialUnattendedAndLoopback(t *testing.T) {
	external := []map[string]any{{"host": "example.com", "port": 443}}
	loopback := []map[string]any{{"host": "localhost", "port": 8123}, {"host": "127.0.0.1", "port": 9000}}

	attended := newChatRunner("s1", "u1", "app", false)
	if !attended.promptNetworkDenial("web_fetch", external) {
		t.Fatal("attended turn must still prompt for a real egress denial")
	}
	if attended.promptNetworkDenial("browser_navigate", loopback) {
		t.Fatal("loopback-only failures must never prompt")
	}
	if got := dropLoopbackDenials(append(loopback, external...)); len(got) != 1 || got[0]["host"] != "example.com" {
		t.Fatalf("dropLoopbackDenials = %v", got)
	}

	unattended := newChatRunner("s2", "u1", "app", false)
	unattended.MarkUnattended()
	if unattended.promptNetworkDenial("web_fetch", external) {
		t.Fatal("unattended (server-started) turns must never stop for a prompt")
	}
}
