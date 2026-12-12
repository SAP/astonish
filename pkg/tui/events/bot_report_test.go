package events

import (
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBotFinalOutcomeAtomicReplayAndOrdering(t *testing.T) {
	bot, home, run, other := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	state := store.BotRunState{SchemaVersion: 1, BotID: bot, RunID: run, SessionID: home, HomeSessionID: home, Presentation: store.BotRunPresentationHomeInteractive, Status: store.RunRunning, StateSequence: 1, CommittedAt: time.Now()}
	o := store.BotFinalOutcome{SchemaVersion: 1, PublicationID: uuid.New(), EventID: "final-row", BotID: bot, HomeID: uuid.New(), HomeSessionID: home, RunID: run, RunState: state, FinalText: "Useful final answer"}
	o.RunState.Status, o.RunState.StateSequence = store.RunSucceeded, 2
	ev := Event{Kind: KindBotFinalOutcome, BotFinalOutcome: &o, EventID: o.EventID, InvocationID: "bot-report:" + run.String()}
	for _, restore := range []bool{false, true} {
		tr := NewTranscript()
		tr.BotID, tr.SessionID = bot.String(), home.String()
		tr.Apply(Event{Kind: KindBotRunState, BotRunState: &state})
		if restore {
			tr.Apply(Event{Kind: KindBotRunState, BotRunState: &o.RunState})
		}
		tr.Apply(ev)
		if tr.Streaming || len(tr.Items) != 1 || tr.Items[0].Content != o.FinalText || tr.BotRunStates[run.String()].Status != store.RunSucceeded {
			t.Fatalf("not atomic: %+v", tr)
		}
		tr.Apply(ev)
		if len(tr.Items) != 1 {
			t.Fatal("replayed final duplicated")
		}
		b := state
		b.RunID = other
		tr.Apply(Event{Kind: KindBotRunState, BotRunState: &b})
		tr.Apply(ev)
		if !tr.Streaming || tr.BotRunStates[other.String()].Status != store.RunRunning {
			t.Fatal("A cleared B")
		}
		newer := state
		newer.StateSequence = 3
		tr.Apply(Event{Kind: KindBotRunState, BotRunState: &newer})
		tr.Apply(ev)
		if tr.BotRunStates[run.String()].StateSequence != 3 || tr.BotRunStates[run.String()].Status != store.RunRunning {
			t.Fatal("stale A regressed")
		}
		wrong := o
		wrong.BotID = uuid.New()
		tr.Apply(Event{Kind: KindBotFinalOutcome, BotFinalOutcome: &wrong, EventID: o.EventID, InvocationID: ev.InvocationID})
		if len(tr.Items) != 1 {
			t.Fatal("accepted cross-scope outcome")
		}
		fileOutcome := o
		fileOutcome.EventID = store.BotPublicationEventID(run, 1)
		fileOutcome.FilePublication = &store.BotFilePublication{SchemaVersion: 1, BotID: bot, RunID: run, HomeID: o.HomeID, HomeSessionID: home, ReportSequence: 1, EventID: fileOutcome.EventID, Summary: o.FinalText, Artifacts: []store.BotPublishedArtifact{{ID: uuid.New(), HomeID: o.HomeID, RelativePath: "report.md", SHA256: strings.Repeat("a", 64), SizeBytes: 10, Preview: store.BotFilePreviewText}}}
		fileEv := ev
		fileEv.EventID = fileOutcome.EventID
		fileEv.BotFinalOutcome = &fileOutcome
		tr.Apply(fileEv)
		tr.Apply(fileEv)
		if len(tr.Items) != 2 || tr.Items[1].BotFilePublication == nil || !tr.Streaming {
			t.Fatal("file final duplicated or cleared B")
		}
	}
}

func TestBotReportIdentityDedupAndReset(t *testing.T) {
	const id = "bot-report:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	for _, linear := range []bool{false, true} {
		tr := NewTranscript()
		tr.LinearThread = linear
		report := NewBotReport(id, "row-a", "same")
		tr.Apply(report)
		tr.Apply(NewBotReport("bot-report:bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee", "row-b", "same"))
		before := append([]Item(nil), tr.Items...)
		tr.Apply(report)
		if !reflect.DeepEqual(before, tr.Items) {
			t.Fatal("duplicate moved/modified publication")
		}
		tr.Apply(NewText("later"))
		tr.Apply(NewDone())
		if len(tr.Items) != 3 || tr.Items[0].Content != "same" || tr.Items[2].Content != "later" {
			t.Fatalf("report merged: %+v", tr.Items)
		}
		tr.Reset()
		tr.Apply(report)
		if len(tr.Items) != 1 {
			t.Fatal("reset retained report dedup")
		}
	}
}

func TestBotReportDoesNotFinalizeRunningToolsOrInheritRouting(t *testing.T) {
	tr := NewTranscript()
	tr.Apply(Event{Kind: KindRoutingInfo, RoutingModel: "old"})
	tr.Apply(NewToolCall("read_file", "one", nil))
	status := tr.Status
	tr.Apply(NewBotReport("bot-report:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "row", "report"))
	if !tr.Streaming || tr.Status != status || tr.Items[0].Steps[0].Status != "running" {
		t.Fatalf("publication finalized other work: %+v", tr)
	}
	tr.Apply(Event{Kind: KindRoutingInfo, RoutingModel: "new"})
	if tr.Items[1].RoutingModel != "" {
		t.Fatal("publication inherited later routing")
	}
	tr.Apply(NewToolCall("read_file", "two", nil))
	tr.Apply(Event{Kind: KindRoutingInfo, RoutingModel: "newer"})
	if tr.Items[1].RoutingModel != "" {
		t.Fatal("backward routing scan stamped publication")
	}
}

func TestBotReportIdentityValidation(t *testing.T) {
	for _, id := range []string{"", "bot-report:run", "bot-report:AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", "bot-report:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee\n"} {
		if IsBotReportInvocation(id) {
			t.Fatalf("invalid canonical ID: %q", id)
		}
		tr := NewTranscript()
		tr.Apply(NewBotReport(id, "row", "# Scheduled report"))
		if len(tr.Items) != 0 {
			t.Fatal("invalid typed publication accepted")
		}
	}
	tr := NewTranscript()
	tr.Apply(NewBotReport("bot-report:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "row", ""))
	if len(tr.Items) != 0 {
		t.Fatal("empty report added")
	}
	// Ordinary text/Done pairs remain soft, not newly minted report boundaries.
	tr.Apply(NewText("one"))
	tr.Apply(NewDone())
	tr.Apply(NewText("two"))
	tr.Apply(NewDone())
	if len(tr.Items) != 1 || tr.Items[0].Content != "onetwo" {
		t.Fatalf("ordinary Done contract changed: %+v", tr.Items)
	}
}

func TestBotArtifactReadyFinalPublicationDedup(t *testing.T) {
	tr := NewTranscript()
	id, home, run := uuid.New(), uuid.New(), uuid.New()
	ready := &store.BotArtifactReady{SchemaVersion: 1, BotID: uuid.New(), RunID: run, HomeID: home, HomeSessionID: uuid.New(), ArtifactID: id, EventID: store.BotArtifactReadyEventID(id), Sequence: 1, Artifact: store.BotArtifact{ID: id, HomeID: home, RelativePath: "capture.png"}, ReviewState: store.BotArtifactReviewPending}
	tr.Apply(Event{Kind: KindBotArtifactReady, EventID: ready.EventID, BotArtifactReady: ready})
	p := &store.BotFilePublication{SchemaVersion: 1, BotID: ready.BotID, RunID: run, HomeID: home, HomeSessionID: ready.HomeSessionID, ReportSequence: 1, EventID: store.BotPublicationEventID(run, 1), Summary: "Finished", Artifacts: []store.BotPublishedArtifact{{ID: id, HomeID: home, RelativePath: "capture.png", SHA256: strings.Repeat("a", 64), Preview: store.BotFilePreviewDownload}}}
	ev := NewBotReport("bot-report:"+run.String(), p.EventID, p.Summary)
	ev.BotFilePublication = p
	tr.Apply(ev)
	if len(tr.Items) != 2 || strings.Contains(tr.Items[1].Content, "File: capture.png") {
		t.Fatal(tr.Items)
	}
	tr.Reset()
	tr.Apply(ev)
	if len(tr.Items) != 1 || !strings.Contains(tr.Items[0].Content, "File: capture.png") {
		t.Fatal("legacy publication lost", tr.Items)
	}
}
