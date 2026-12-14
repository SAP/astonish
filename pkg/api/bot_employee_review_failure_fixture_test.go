package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/provider/llmerror"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// Exercise physical review attempts with injected failures, never certify success
// or mutate the already-saved candidate/artifact receipts on failure.
func TestEmployeeReviewFailureFixture(t *testing.T) {
	for _, tc := range []struct {
		name, response, reason string
		provider               error
		validate               func(any) error
		calls                  int
	}{
		{name: "json", response: "{", reason: "invalid_json", calls: 2},
		{name: "coverage", response: `{"value":"complete"}`, reason: "coverage", validate: func(any) error {
			return botContentProtocolFailure(botContentCoverage, "private-item", "private-ref", 0, 0)
		}, calls: 2},
		{name: "quote", response: `{"value":"complete"}`, reason: "quote_not_captured", validate: func(any) error {
			return botContentProtocolFailure(botContentQuoteMismatch, "private-item", "private-ref", 0, 0)
		}, calls: 2},
		{name: "digest", response: `{"value":"complete"}`, reason: "invalid_schema", validate: func(any) error {
			w := store.NewBotAgentWorkState(store.BotWorkContract{})
			w.Candidate = &store.BotWorkCandidate{Text: "saved draft"}
			w.Candidate.Digest = w.Candidate.ContentDigest()
			_, err := validateBotCandidateReview(w, &botWorkContentReview{BotWorkReview: store.BotWorkReview{CandidateDigest: "wrong-digest"}})
			return err
		}, calls: 2},
		{name: "provider", provider: llmerror.NewLLMError("private-provider", 400, "private-message", "private-body"), reason: "provider_rejected", calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			counts := int64(0)
			ctx = entstore.WithBotExecutionCounterObserver(ctx, func(v entstore.BotExecutionCount) {
				if v.Counter == entstore.BotCounterModelAttempt {
					counts += v.Count
				}
			})
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(old)
			candidate := &store.BotWorkCandidate{Text: "Already saved useful draft", Artifacts: []store.BotArtifact{{Title: "saved.txt"}}, Bodies: map[string]string{"saved": "immutable bytes"}}
			before, _ := json.Marshal(candidate)
			frame := workStreamText(tc.response, false, 3, 2)
			frame.err = tc.provider
			llm := &workStreamModel{t: t, attempts: [][]workStreamEvent{{frame}, {frame}}}
			out := struct {
				Value string `json:"value"`
			}{Value: "unchanged"}
			var usage store.BotUsage
			validators := []func(any) error{}
			if tc.validate != nil {
				validators = append(validators, tc.validate)
			}
			err := botWorkJSON(ctx, req, llm, botWorkPreparePrompt, candidate, &out, &usage, validators...)
			after, _ := json.Marshal(candidate)
			if err == nil || out.Value != "unchanged" || llm.calls != tc.calls || counts != int64(tc.calls) || string(before) != string(after) {
				t.Fatalf("failed review altered saved draft or exceeded bounds: err=%v calls=%d counts=%d", err, llm.calls, counts)
			}
			if !strings.Contains(logs.String(), `"reason":"`+tc.reason+`"`) || strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), "immutable bytes") {
				t.Fatalf("unsafe/inexact reason: %s", logs.String())
			}
			if tc.name == "digest" && !strings.Contains(err.Error(), "invalid assessment candidate digest") {
				t.Fatal("digest rejection lost its fixed payload-free detail")
			}
			if tc.provider != nil && !errors.Is(err, tc.provider) {
				t.Fatal("provider error identity lost")
			}
		})
	}
}
