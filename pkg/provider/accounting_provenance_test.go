package provider_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/provider/anthropic"
	"github.com/SAP/astonish/pkg/provider/httpool"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type accountingSequence struct {
	responses []*model.LLMResponse
	errs      []error
}

func (*accountingSequence) Name() string { return "accounting-sequence" }
func (p *accountingSequence) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		for i, r := range p.responses {
			var err error
			if i < len(p.errs) {
				err = p.errs[i]
			}
			if !yield(r, err) {
				return
			}
		}
	}
}

func TestAccountingLLMUsageProvenance(t *testing.T) {
	for _, tc := range []struct {
		name                                                                       string
		partial, interrupted, early, stream, terminal, failed, tool, trailingError bool
		known                                                                      bool
	}{
		{name: "early_consumer", early: true, stream: true},
		{name: "stream_error", failed: true, stream: true},
		{name: "interrupted", interrupted: true, stream: true},
		{name: "partial_clean_eof", partial: true, stream: true},
		{name: "metadata_without_terminal", stream: true},
		{name: "complete_stream", stream: true, terminal: true, known: true},
		{name: "complete_nonstream", known: true},
		{name: "tool_handoff", stream: true, tool: true, known: true},
		{name: "final_then_error", stream: true, terminal: true, trailingError: true},
		{name: "early_final_consumer", early: true, stream: true, terminal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, err := bot.NewRunAccounting(store.BudgetSpec{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			response := &model.LLMResponse{Partial: tc.partial, Interrupted: tc.interrupted, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7}}
			if tc.terminal {
				response.TurnComplete = true
				response.FinishReason = genai.FinishReasonStop
			}
			if tc.tool {
				response.Content = &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "lookup"}}}}
				response.FinishReason = genai.FinishReasonOther
			}
			probe := &accountingSequence{responses: []*model.LLMResponse{response}}
			if tc.trailingError {
				probe.responses = append(probe.responses, nil)
				probe.errs = []error{nil, errors.New("trailing error")}
			}
			if tc.failed {
				probe.errs = []error{errors.New("stream interrupted")}
			}
			prices := 0
			llm, err := provider.NewAccountingLLM(probe, ledger, provider.BudgetLLMOptions{Price: func(in, out int64) (*int64, error) { prices++; cost := in + out; return &cost, nil }})
			if err != nil {
				t.Fatal(err)
			}
			for range llm.GenerateContent(context.Background(), &model.LLMRequest{}, tc.stream) {
				if tc.early {
					break
				}
			}
			usage := ledger.Usage()
			if usage.InputTokens != 7 || usage.OutputTokens != 0 || (usage.CostMicros != nil) != tc.known {
				t.Fatalf("usage=%+v known=%t", usage, tc.known)
			}
			if tc.known {
				if prices != 1 || *usage.CostMicros != 7 {
					t.Fatalf("cost=%v prices=%d", usage.CostMicros, prices)
				}
			} else if prices != 0 {
				t.Fatalf("partial usage priced %d times", prices)
			}
		})
	}
}

// Run in a subprocess: the native adapter uses shared HTTP pools. Configure
// their dial policy before use, with no mutation of another test's transports.
func TestAccountingLLMAnthropicHTTPUsage(t *testing.T) {
	if os.Getenv("ASTONISH_ACCOUNTING_HTTP_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAccountingLLMAnthropicHTTPUsage$", "-test.v")
		cmd.Env = append(os.Environ(), "ASTONISH_ACCOUNTING_HTTP_CHILD=1")
		output, err := cmd.CombinedOutput()
		t.Log(string(output))
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	start := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":0}}}\n\n"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, start)
		if strings.Contains(r.Header.Get("X-Api-Key"), "completed") {
			fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
		}
	}))
	defer server.Close()
	ordinary, generation := httpool.BaseTransports()
	for _, transport := range []*http.Transport{ordinary, generation} {
		transport.Proxy = nil
		transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		transport.TLSClientConfig.ServerName = "example.com"
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}
	}
	for _, completed := range []bool{false, true} {
		t.Run(fmt.Sprint(completed), func(t *testing.T) {
			ledger, err := bot.NewRunAccounting(store.BudgetSpec{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			key := "input-only"
			if completed {
				key = "completed"
			}
			llm, err := provider.NewAccountingLLM(anthropic.NewProvider(key, "claude-test"), ledger, provider.BudgetLLMOptions{Price: func(in, out int64) (*int64, error) { cost := in + out; return &cost, nil }})
			if err != nil {
				t.Fatal(err)
			}
			sawErr := false
			for _, err := range llm.GenerateContent(context.Background(), &model.LLMRequest{Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "hello"}}}}}, true) {
				sawErr = sawErr || err != nil
			}
			u := ledger.Usage()
			if sawErr == completed || u.InputTokens != 7 || (u.CostMicros != nil) != completed {
				t.Fatalf("completed=%t err=%t usage=%+v", completed, sawErr, u)
			}
			if completed && (u.OutputTokens != 3 || *u.CostMicros != 10) {
				t.Fatalf("completed usage=%+v", u)
			}
		})
	}
}
