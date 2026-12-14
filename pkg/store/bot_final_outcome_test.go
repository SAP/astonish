package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func finalOutcomeFixture() BotFinalOutcome {
	bot, run, home, sessionID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	return BotFinalOutcome{SchemaVersion: 1, PublicationID: uuid.New(), EventID: BotPublicationEventID(run, 1), BotID: bot, RunID: run, HomeID: home, HomeSessionID: sessionID, FinalText: "Useful final answer", RunState: BotRunState{SchemaVersion: 1, BotID: bot, RunID: run, HomeSessionID: sessionID, SessionID: uuid.New(), Status: RunSucceeded, StateSequence: 4, CommittedAt: time.Now().UTC()}}
}
func TestBotFinalOutcomeCodec(t *testing.T) {
	if BotFinalOutcomeKey != "bot_final_outcome_v1" {
		t.Fatal("final outcome transcript key must match the public client protocol")
	}
	o := finalOutcomeFixture()
	raw, err := EncodeBotFinalOutcome(o)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeBotFinalOutcomeJSON(raw)
	if err != nil || decoded.FinalText != o.FinalText || decoded.RunState.Status != RunSucceeded {
		t.Fatal(err)
	}
	for _, name := range []string{"version", "nonterminal", "wrong-run", "wrong-home", "uncommitted", "blank", "oversized", "unknown", "trailing", "nested-unknown"} {
		t.Run(name, func(t *testing.T) {
			value := o
			switch name {
			case "version":
				value.SchemaVersion = 2
			case "nonterminal":
				value.RunState.Status = RunRunning
			case "wrong-run":
				value.RunState.RunID = uuid.New()
			case "wrong-home":
				value.RunState.HomeSessionID = uuid.New()
			case "uncommitted":
				value.RunState.CommittedAt = time.Time{}
			case "blank":
				value.FinalText = " "
			case "oversized":
				value.FinalText = strings.Repeat("x", BotFinalOutcomeMaxTextBytes+1)
			}
			bytes, _ := json.Marshal(value)
			if name == "unknown" {
				bytes = append(bytes[:len(bytes)-1], []byte(",\"authority\":true}")...)
			}
			if name == "nested-unknown" {
				bytes = []byte(strings.Replace(string(bytes), "\"run_state\":{", "\"run_state\":{\"authority\":true,", 1))
			}
			if name == "trailing" {
				bytes = append(bytes, []byte(" {}")...)
			}
			if _, err := DecodeBotFinalOutcomeJSON(bytes); err == nil {
				t.Fatal("accepted malformed final")
			}
		})
	}
}
func TestBotFinalOutcomeFileBinding(t *testing.T) {
	o := finalOutcomeFixture()
	o.FilePublication = &BotFilePublication{SchemaVersion: 1, BotID: o.BotID, RunID: o.RunID, HomeID: o.HomeID, HomeSessionID: o.HomeSessionID, EventID: o.EventID, ReportSequence: 1, Summary: o.FinalText, Artifacts: []BotPublishedArtifact{{ID: uuid.New(), HomeID: o.HomeID, RelativePath: "outputs/result.txt", SHA256: strings.Repeat("a", 64), SizeBytes: 4, Preview: BotFilePreviewText}}}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bot", "run", "home", "session", "event", "text", "artifact"} {
		t.Run(name, func(t *testing.T) {
			bad := o
			p := *o.FilePublication
			bad.FilePublication = &p
			switch name {
			case "bot":
				p.BotID = uuid.New()
			case "run":
				p.RunID = uuid.New()
			case "home":
				p.HomeID = uuid.New()
			case "session":
				p.HomeSessionID = uuid.New()
			case "event":
				p.EventID = "another"
			case "text":
				p.Summary = "another"
			case "artifact":
				p.Artifacts = nil
			}
			if err := bad.Validate(); err == nil {
				t.Fatal("unbound file")
			}
		})
	}
}
