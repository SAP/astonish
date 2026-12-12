package agent

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/provider/llmerror"
	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

type headerTimeoutError struct{}

func (headerTimeoutError) Error() string   { return "http2: timeout awaiting response headers" }
func (headerTimeoutError) Timeout() bool   { return true }
func (headerTimeoutError) Temporary() bool { return true }

// The exact failure shape from SAP AI Core: net/http wraps the HTTP/2
// response-header timeout in a *url.Error and no LLMError classifies it.
func sapHeaderTimeout() error {
	return &url.Error{Op: "Post", URL: "https://api.ai.example/v2/inference/deployments/d/invoke-with-response-stream", Err: headerTimeoutError{}}
}

func fastRetryPolicy(t *testing.T, attempts int, elapsed time.Duration) {
	t.Helper()
	old := defaultProviderRetryPolicy
	defaultProviderRetryPolicy = providerRetryPolicy{BaseDelay: time.Millisecond, MaxDelay: 4 * time.Millisecond, MaxElapsed: elapsed, MaxAttempts: attempts}
	t.Cleanup(func() { defaultProviderRetryPolicy = old })
}

func runRetryTurn(t *testing.T, failures int, failure func() error) (*memoryCaptureModel, []string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	service := session.InMemoryService()
	llm := &memoryCaptureModel{respond: func(_ context.Context, i int, _ *model.LLMRequest) (*model.LLMResponse, error) {
		if i < failures {
			return nil, failure()
		}
		return &model.LLMResponse{Content: genai.NewContentFromText("recovered", genai.RoleModel), TurnComplete: true}, nil
	}}
	chat := NewChatAgent(llm, nil, nil, service, &SystemPromptBuilder{CustomPrompt: "CORE"}, false, false)
	if _, err := service.Create(ctx, &session.CreateRequest{AppName: "memory", UserID: "u", SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	var spinners []string
	var runErr error
	for e, err := range memoryTestRunner(t, chat, service).Run(ctx, "u", "s", genai.NewContentFromText("work", genai.RoleUser), adkagent.RunConfig{}) {
		if err != nil {
			runErr = err
			break
		}
		if text, ok := e.Actions.StateDelta["_spinner_text"].(string); ok {
			spinners = append(spinners, text)
		}
	}
	return llm, spinners, runErr
}

func TestChatAgentRetriesTransportTimeoutWithBackoff(t *testing.T) {
	fastRetryPolicy(t, 10, time.Minute)
	// Five consecutive failures exceeded the former fixed three-attempt loop
	// and, for this unclassified error, there was no retry at all.
	llm, spinners, err := runRetryTurn(t, 5, sapHeaderTimeout)
	if err != nil {
		t.Fatalf("turn failed despite retry budget: %v", err)
	}
	if len(llm.requests) != 6 || len(spinners) != 5 {
		t.Fatalf("dispatches=%d notices=%d", len(llm.requests), len(spinners))
	}
	if !strings.Contains(spinners[0], "timeout awaiting response headers") || !strings.Contains(spinners[4], "attempt 5") {
		t.Fatalf("retry notices are not actionable: %q", spinners)
	}
}

func TestChatAgentRetryBudgetExhaustsWithClearError(t *testing.T) {
	fastRetryPolicy(t, 3, time.Minute)
	llm, _, err := runRetryTurn(t, 100, sapHeaderTimeout)
	if err == nil || !strings.Contains(err.Error(), "after 3 retries") || !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Fatalf("err=%v", err)
	}
	if len(llm.requests) != 4 {
		t.Fatalf("dispatches=%d want initial+3", len(llm.requests))
	}
}

func TestChatAgentDoesNotRetryPermanentErrors(t *testing.T) {
	fastRetryPolicy(t, 10, time.Minute)
	for name, failure := range map[string]func() error{
		"bad request": func() error { return llmerror.NewLLMError("fixture", 400, "bad tool schema", "") },
		"auth":        func() error { return llmerror.NewLLMError("fixture", 401, "unauthorized", "") },
		"interrupted": func() error { return llmerror.NewInterruptedStream(sapHeaderTimeout()) },
		"generic":     func() error { return errors.New("provider failed") },
	} {
		t.Run(name, func(t *testing.T) {
			llm, spinners, err := runRetryTurn(t, 100, failure)
			if err == nil || len(llm.requests) != 1 || len(spinners) != 0 {
				t.Fatalf("err=%v dispatches=%d notices=%d", err, len(llm.requests), len(spinners))
			}
		})
	}
}

func TestProviderRetrierBackoffAndElapsedBudget(t *testing.T) {
	now := time.Unix(0, 0)
	r := newProviderRetrier(providerRetryPolicy{BaseDelay: 2 * time.Second, MaxDelay: 60 * time.Second, MaxElapsed: 2 * time.Minute, MaxAttempts: 10})
	r.now = func() time.Time { return now }
	var got []time.Duration
	for {
		wait, ok := r.next(sapHeaderTimeout())
		if !ok {
			break
		}
		got = append(got, wait)
		now = now.Add(wait)
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 50 * time.Second}
	if fmt.Sprint(got[:5]) != fmt.Sprint(want[:5]) || len(got) != 5 {
		t.Fatalf("delays=%v (elapsed budget must stop before exceeding 2m)", got)
	}
	r.reset()
	if wait, ok := r.next(sapHeaderTimeout()); !ok || wait != 2*time.Second {
		t.Fatalf("reset did not restore the budget: %v %v", wait, ok)
	}
	if wait := r.policy.delay(0, &llmerror.LLMError{StatusCode: 429, Retryable: true, RetryAfter: 5 * time.Minute}); wait != 60*time.Second {
		t.Fatalf("Retry-After cap: %v", wait)
	}
}

func TestIsTransientProviderError(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"header timeout", live, sapHeaderTimeout(), true},
		{"header timeout string", live, errors.New(`Post "x": http2: timeout awaiting response headers`), true},
		{"connection reset", live, errors.New("read tcp: connection reset by peer"), true},
		{"request deadline", live, fmt.Errorf("post: %w", context.DeadlineExceeded), true},
		{"503", live, llmerror.NewLLMError("p", 503, "busy", ""), true},
		{"400", live, llmerror.NewLLMError("p", 400, "bad", ""), false},
		{"caller cancelled", cancelled, sapHeaderTimeout(), false},
		{"canceled error", live, context.Canceled, false},
		{"interrupted", live, llmerror.NewInterruptedStream(sapHeaderTimeout()), false},
		{"other", live, errors.New("schema invalid"), false},
	} {
		if got := isTransientProviderError(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
