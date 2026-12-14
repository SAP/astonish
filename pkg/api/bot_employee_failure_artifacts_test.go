package api

import (
	"errors"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Registry availability is not accepted delivery. An operational failure must
// still be committable without withdrawing immutable files from the registry.
func TestBotEmployeeFailureArtifactsNotDelivered(t *testing.T) {
	for _, mode := range []string{"producer-error", "capture-error", "terminal-result"} {
		t.Run(mode, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: req.Run.Version, Instructions: req.Instructions})
			w.EmployeeReviewPolicy = store.BotEmployeeReviewEvidenceBoundV1
			saved := &agentExecutionWorkStore{state: w}
			cause := errors.New("execution unavailable")
			if mode == "capture-error" {
				saved.err = cause
			}
			registry := []store.BotArtifact{{ID: uuid.New(), HomeID: uuid.New(), RelativePath: "outputs/draft.md", Title: "Draft"}}
			before := append([]store.BotArtifact(nil), registry...)
			usage := store.BotUsage{ToolCalls: 1, InputTokens: 7, OutputTokens: 3}
			changed := []store.BotEvidence{{Summary: "Observed file write"}}
			unchanged := []store.BotEvidence{{Summary: "Observed source"}}
			resources := &BotChatResources{Work: saved, PublishedFiles: func() []store.BotArtifact { return registry }}
			result, runErr := runBotWork(ctx, req, resources, nil, false, func(_ bot.RunRequest, c *ChatCompletion) (bot.RunResult, error) {
				c.FinalEventID, c.FinalText = "final", "Unaccepted draft"
				c.Report.Artifacts = registry
				r := bot.RunResult{Status: store.RunSucceeded, Usage: usage, Report: store.BotReport{Summary: c.FinalText, Changed: changed, Unchanged: unchanged, EffectState: store.BotReportEffectsUncertain, Unverified: []string{"Action outcome remains uncertain."}}}
				switch mode {
				case "producer-error":
					return r, cause
				case "terminal-result":
					r, _ = botChatFailure(bot.ErrorPermanent, cause)
					r.Usage = usage
					r.Report.Changed, r.Report.Unchanged = changed, unchanged
					r.Report.EffectState = store.BotReportEffectsUncertain
					return r, nil
				default:
					return r, nil
				}
			})
			if mode != "terminal-result" && !errors.Is(runErr, cause) {
				t.Fatalf("lost failure identity: %v", runErr)
			}
			commit := store.BotRunCommit{Lease: req.Run.Lease, Status: result.Status, Report: result.Report, Usage: result.Usage}
			if err := store.ValidateBotWorkCompletion(saved.state, commit); err != nil {
				t.Fatalf("operational failure cannot commit: %v; artifacts=%+v", err, result.Report.Artifacts)
			}
			unaccepted := commit
			unaccepted.Report.Artifacts = registry
			if err := store.ValidateBotWorkCompletion(saved.state, unaccepted); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatalf("unaccepted delivery gate weakened: %v", err)
			}
			if len(result.Report.Artifacts) != 0 || !reflect.DeepEqual(registry, before) {
				t.Fatal("unaccepted draft delivered or immutable registry modified")
			}
			if result.Status != store.RunFailed || result.Report.Summary == "Unaccepted draft" || result.Report.EmployeeMessage == nil || result.Report.EmployeeMessage.Origin != store.BotEmployeeMessageFallback {
				t.Fatalf("failure fallback not normalized: %+v", result)
			}
			if err := result.Report.ValidateEmployeeMessage(result.Status, saved.state); err != nil {
				t.Fatalf("fallback not bound to final facts: %v", err)
			}
			if !reflect.DeepEqual(result.Usage, usage) || !reflect.DeepEqual(result.Report.Changed, changed) || !reflect.DeepEqual(result.Report.Unchanged, unchanged) || result.Report.EffectState != store.BotReportEffectsUncertain {
				t.Fatalf("lost usage/effect observations: %+v", result)
			}
			if mode != "terminal-result" && len(result.Report.Unverified) == 0 {
				t.Fatal("lost uncertainty observation")
			}
		})
	}
}
