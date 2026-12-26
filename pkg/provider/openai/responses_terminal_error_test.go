package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/provider/llmerror"
	"github.com/sashabaranov/go-openai"
)

func terminalEvent(t *testing.T, raw string) openai.ResponseStreamEvent {
	t.Helper()
	var event openai.ResponseStreamEvent
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatal(err)
	}
	return event
}

// TestResponsesTerminalErrorReadsResponseError covers the Bot failure that
// showed only "response.failed": the reason sits in response.error.
func TestResponsesTerminalErrorReadsResponseError(t *testing.T) {
	err := responsesTerminalError(terminalEvent(t, `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"The model had an error"}}}`))
	if !strings.Contains(err.Error(), "server_error") || !strings.Contains(err.Error(), "The model had an error") {
		t.Fatalf("reason lost: %v", err)
	}
	if !llmerror.IsRetryable(err) {
		t.Fatalf("server_error must be retryable: %v", err)
	}
}

func TestResponsesTerminalErrorNonRetryable(t *testing.T) {
	for _, raw := range []string{
		`{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_prompt","message":"bad"}}}`,
		`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"content_filter"}}}`,
		`{"type":"response.failed"}`,
	} {
		err := responsesTerminalError(terminalEvent(t, raw))
		if llmerror.IsRetryable(err) {
			t.Fatalf("%s must not be retryable: %v", raw, err)
		}
		if !strings.Contains(err.Error(), "response.") {
			t.Fatalf("event type missing: %v", err)
		}
	}
	err := responsesTerminalError(terminalEvent(t, `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"content_filter"}}}`))
	if !strings.Contains(err.Error(), "content_filter") {
		t.Fatalf("incomplete reason lost: %v", err)
	}
}

func TestResponsesTerminalErrorRateLimit(t *testing.T) {
	err := responsesTerminalError(terminalEvent(t, `{"type":"error","code":"rate_limit_exceeded","message":"slow down"}`))
	if !llmerror.IsRetryable(err) || !llmerror.IsRateLimited(err) {
		t.Fatalf("rate limit classification: %v", err)
	}
}
