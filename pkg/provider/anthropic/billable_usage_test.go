package anthropic

import (
	"context"
	"strings"
	"testing"

	billable "github.com/SAP/astonish/pkg/provider/usage"
	"google.golang.org/adk/model"
)

func TestNativeBillableUsageAttestation(t *testing.T) {
	for _, tc := range []struct {
		name, wire    string
		stream, known bool
	}{
		{"pause_response", `{"stop_reason":"pause_turn","usage":{"input_tokens":7,"output_tokens":3}}`, false, true},
		{"zero_response", `{"stop_reason":"end_turn","usage":{"input_tokens":0,"output_tokens":0}}`, false, true},
		{"missing_output_response", `{"stop_reason":"end_turn","usage":{"input_tokens":7}}`, false, false},
		{"null_output_response", `{"stop_reason":"end_turn","usage":{"input_tokens":7,"output_tokens":null}}`, false, false},
		{"missing_reason_response", `{"usage":{"input_tokens":7,"output_tokens":3}}`, false, false},
		{"malformed_response", `{`, false, false},
		{"missing_start_stream", "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\ndata: {\"type\":\"message_stop\"}\n\n", true, false},
		{"null_input_stream", "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":null}}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\ndata: {\"type\":\"message_stop\"}\n\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, a := billable.WithAttestation(context.Background())
			p := &Provider{}
			yield := func(*model.LLMResponse, error) bool { return true }
			if tc.stream {
				p.handleStreamWithContext(ctx, strings.NewReader(tc.wire), yield)
			} else {
				p.handleResponseWithContext(ctx, strings.NewReader(tc.wire), yield)
			}
			// Compatibility must never override native incomplete evidence.
			if (a.Final(true) == billable.ProviderAttested) != tc.known {
				t.Fatalf("attestation=%v known=%t", a.Final(true), tc.known)
			}
		})
	}
}
