package launcher

import (
	"context"
	"fmt"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

// Mirrors capability-masking model wrappers in the production composition:
// context forwarding carries settlement even when Price is not exposed.
type billingHTTPWrapper struct {
	model.LLM
	metadataError bool
}

func (m billingHTTPWrapper) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		for r, e := range m.LLM.GenerateContent(ctx, req, stream) {
			if m.metadataError && r != nil {
				r.ErrorCode = "fixture_failure"
			}
			if !yield(r, e) {
				return
			}
		}
	}
}

// Isolate shared transport configuration in an owned subprocess. This exercises
// the native TLS/SSE adapter, inner ledger and persisted progress boundary.
func TestBotProgressAnthropicSharedSettlementHTTP(t *testing.T) {
	if os.Getenv("ASTONISH_PROGRESS_BILLING_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestBotProgressAnthropicSharedSettlementHTTP$", "-test.v")
		cmd.Env = append(os.Environ(), "ASTONISH_PROGRESS_BILLING_CHILD=1")
		output, err := cmd.CombinedOutput()
		t.Log(string(output))
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	start := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":0}}}\n\n"
	stop := "data: {\"type\":\"message_stop\"}\n\n"
	delta := func(reason string) string {
		return fmt.Sprintf("data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":%q},\"usage\":{\"output_tokens\":3}}\n\n", reason)
	}
	fixtures := map[string]string{
		"missing_output_field": start + "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{}}\n\n" + stop,
		"zero_output":          start + "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"pause_turn\"},\"usage\":{\"output_tokens\":0}}\n\n" + stop,
		"metadata_error":       start + delta("end_turn") + stop,
		"tariff_error":         start + delta("end_turn") + stop,
		"pause":                start + delta("pause_turn") + stop,
		"end":                  start + delta("end_turn") + stop,
		"start_only":           start,
		"stop_without_delta":   start + stop,
		"reason_without_usage": start + "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" + stop,
		"delta_without_stop":   start + delta("pause_turn"),
		"error":                start + delta("end_turn") + "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n",
		"early":                start + delta("end_turn") + stop,
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, fixtures[r.Header.Get("X-Api-Key")])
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
	for _, name := range []string{"pause", "end", "start_only", "stop_without_delta", "reason_without_usage", "delta_without_stop", "error", "early", "missing_output_field", "zero_output", "metadata_error", "tariff_error"} {
		t.Run(name, func(t *testing.T) {
			ledger, err := bot.NewRunAccounting(store.BudgetSpec{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			prices := 0
			inner, err := provider.NewAccountingLLM(billingHTTPWrapper{LLM: anthropic.NewProvider(name, "claude-test"), metadataError: name == "metadata_error"}, ledger, provider.BudgetLLMOptions{Price: func(in, out int64) (*int64, error) {
				prices++
				if name == "tariff_error" {
					return nil, fmt.Errorf("tariff unavailable")
				}
				cost := in + 2*out
				return &cost, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			p := &progressDispatchProbe{}
			b := progressBindingForTest(p)
			outer := &botProgressLLM{LLM: billingHTTPWrapper{LLM: inner}, binding: b}
			var last *model.LLMResponse
			for r, _ := range outer.GenerateContent(b.owner, &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("hello", "user")}}, true) {
				last = r
				if name == "early" {
					break
				}
			}
			if err := b.progress.boundary(b.owner); err != nil {
				t.Fatal(err)
			}
			known := name == "pause" || name == "end" || name == "zero_output"
			in := ledger.Usage()
			out := p.actualUsage
			wantOutput := int64(3)
			if name == "start_only" || name == "stop_without_delta" || name == "reason_without_usage" || name == "missing_output_field" || name == "zero_output" {
				wantOutput = 0
			}
			if in.InputTokens != 7 || in.OutputTokens != wantOutput || out.InputTokens != in.InputTokens || out.OutputTokens != in.OutputTokens || (in.CostMicros != nil) != known || (out.CostMicros != nil) != known {
				t.Fatalf("known=%t inner=%+v outer=%+v prices=%d", known, in, out, prices)
			}
			wantPrices := 0
			if known {
				wantPrices = 1
				wantCost := int64(13)
				if name == "zero_output" {
					wantCost = 7
				}
				if *in.CostMicros != wantCost || *out.CostMicros != wantCost {
					t.Fatal("wrong tariff", in, out)
				}
			}
			if name == "tariff_error" {
				wantPrices = 1
			}
			if prices != wantPrices || p.began != 1 || p.settled != 1 {
				t.Fatalf("prices=%d want=%d dispatch=%+v", prices, wantPrices, p)
			}
			if name == "pause" && (last == nil || last.TurnComplete || last.FinishReason != genai.FinishReasonOther) {
				t.Fatal("billable pause became final answer", last)
			}
		})
	}
}
