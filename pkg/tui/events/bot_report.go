package events

import (
	"fmt"
	"github.com/SAP/astonish/pkg/store"
	"regexp"
)

// Match the canonical publication identity emitted by the store and recognized
// by Studio. Neither headings nor arbitrary bot-report prefixes imply a boundary.
var botReportInvocation = regexp.MustCompile(`^bot-report:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func IsBotReportInvocation(id string) bool { return botReportInvocation.MatchString(id) }

// NewBotReport represents one complete, durable publication, not a streaming
// tool-turn chunk or an artifact report marker. EventID is the persisted row ID.
func NewBotReport(invocationID, eventID, text string) Event {
	return Event{Kind: KindBotReport, InvocationID: invocationID, EventID: eventID, Text: text}
}

func (t *Transcript) applyBotFinalOutcome(ev Event) {
	o := ev.BotFinalOutcome
	if o == nil || o.Validate() != nil || o.BotID.String() != t.BotID || o.HomeSessionID.String() != t.SessionID || ev.EventID != o.EventID || ev.InvocationID != "bot-report:"+o.RunID.String() {
		return
	}
	// Advance only this run via the same ordered reducer as snapshots. A
	// duplicate publication may still supply a not-yet-observed terminal state.
	t.applyBotRunState(&o.RunState)
	report := NewBotReport(ev.InvocationID, o.EventID, o.FinalText)
	report.BotFilePublication = o.FilePublication
	t.appendBotReport(report)
}

func (t *Transcript) appendBotReport(ev Event) {
	if !IsBotReportInvocation(ev.InvocationID) || ev.Text == "" {
		return
	}
	for _, item := range t.Items {
		if IsBotReportInvocation(item.InvocationID) && ((ev.EventID != "" && item.EventID == ev.EventID) || (ev.EventID == "" && item.InvocationID == ev.InvocationID)) {
			return
		}
	}
	// Do not apply Done: an autonomous publication must not finalize another
	// running tool turn, clear its status, or adopt its model routing badge.
	text := ev.Text
	var publication *store.BotFilePublication
	if p := ev.BotFilePublication; p != nil {
		if p.Validate() != nil || p.EventID != ev.EventID || p.Summary != ev.Text {
			return
		}
		cp := *p
		cp.Artifacts = append([]store.BotPublishedArtifact(nil), p.Artifacts...)
		publication = &cp
		for _, a := range p.Artifacts {
			alreadyReady := false
			for _, item := range t.Items {
				if item.BotArtifactReady != nil && item.BotArtifactReady.ArtifactID == a.ID {
					alreadyReady = true
					break
				}
			}
			if alreadyReady {
				continue
			}
			text += fmt.Sprintf("\n\nFile: %s (%d bytes) — %s", a.RelativePath, a.SizeBytes, a.Preview)
		}
		text += "\n\n/bots files → p: published files (preview or save)"
	}
	t.Items = append(t.Items, Item{Kind: ItemAgent, InvocationID: ev.InvocationID, EventID: ev.EventID, Content: text, BotFilePublication: publication})
	t.nextTextReplaces = false
}

// Neutral availability never completes a turn or adopts Employee authorship.
func (t *Transcript) appendBotArtifactReady(ev Event) {
	r := ev.BotArtifactReady
	if r == nil || r.SchemaVersion != store.BotArtifactRegistryVersion || r.EventID != ev.EventID || r.EventID != store.BotArtifactReadyEventID(r.ArtifactID) || r.ArtifactID != r.Artifact.ID || r.Sequence < 1 || r.HomeID != r.Artifact.HomeID {
		return
	}
	for _, item := range t.Items {
		if item.BotArtifactReady != nil && item.BotArtifactReady.ArtifactID == r.ArtifactID {
			return
		}
	}
	cp := *r
	text := fmt.Sprintf("File ready: %s (%d bytes) — available; review %s\n/bots files → p: generated files (preview or save)", r.Artifact.RelativePath, r.Artifact.SizeBytes, r.ReviewState)
	t.Items = append(t.Items, Item{Kind: ItemSystem, EventID: r.EventID, InvocationID: r.EventID, Content: text, BotArtifactReady: &cp})
}
