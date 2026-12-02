package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

type knowledgeSelectionReader struct {
	store.SessionStore
	current, home *store.TranscriptPage
	requests      []store.TranscriptPageRequest
}

func (r *knowledgeSelectionReader) ReadTranscriptPage(_ context.Context, _, _, _ string, q store.TranscriptPageRequest) (*store.TranscriptPage, error) {
	r.requests = append(r.requests, q)
	if q.Direction == store.TranscriptAscending {
		return r.current, nil
	}
	return r.home, nil
}
func knowledgeSelectionEvent(cursor int64, id, inv, branch string, parts ...*genai.Part) store.BotTranscriptEvent {
	return store.BotTranscriptEvent{Cursor: cursor, Event: &session.Event{ID: id, InvocationID: inv, Branch: branch, LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: parts}}}}
}
func TestBotKnowledgeAffectedFileRanking(t *testing.T) {
	files := make([]store.BotKnowledgeFileSummary, 64)
	for n := range files {
		files[n] = store.BotKnowledgeFileSummary{Path: fmt.Sprintf("knowledge/%02d.md", n), Digest: strings.Repeat("a", 64), Summary: strings.Repeat("x", 1000)}
	}
	files[63].Path, files[63].Summary = "knowledge/zz-target.md", strings.Repeat("target content\n", 3000)
	selected, partition := selectKnowledgePriorFilesForSource(files, true, "Correct knowledge/zz-target.md")
	if selected[0].Path != files[63].Path || selected[0].Summary != files[63].Summary || !partition.Complete || partition.FullContentPaths[0] != files[63].Path {
		t.Fatal("explicit affected file did not receive whole content")
	}
	raw := 0
	for _, f := range selected {
		raw += len(f.Summary)
	}
	if raw > knowledgePriorBytes || len(selected) != 64 {
		t.Fatalf("budget/index: bytes=%d files=%d", raw, len(selected))
	}

	// 60,000-byte explicitly named target among 64 files (where the other 63 files are 2,000 bytes each).
	wantDigests := map[string]string{}
	for n := range files {
		body := strings.Repeat("界", 666) + "ab" // 2,000 bytes
		path := fmt.Sprintf("knowledge/%02d.md", n)
		digest := store.BotKnowledgeDigest(fmt.Sprintf("%s:%d", path, n))
		files[n] = store.BotKnowledgeFileSummary{Path: path, Digest: digest, Summary: body}
		wantDigests[path] = digest
	}
	files[63].Path = "knowledge/zz-target.md"
	files[63].Summary = strings.Repeat("target content!\n", 3750) // 60,000 bytes
	files[63].Digest = store.BotKnowledgeDigest(files[63].Summary)
	delete(wantDigests, "knowledge/63.md")
	wantDigests[files[63].Path] = files[63].Digest

	selected, partition = selectKnowledgePriorFilesForSource(files, true, "Correct knowledge/zz-target.md")
	if len(selected) != 64 || !partition.Complete || len(partition.FullContentPaths) == 0 || partition.FullContentPaths[0] != files[63].Path || selected[0].Path != files[63].Path || selected[0].Summary != files[63].Summary {
		t.Fatalf("60KiB explicit target did not receive whole content: len=%d complete=%v full=%v first=%s", len(selected), partition.Complete, partition.FullContentPaths, selected[0].Path)
	}
	raw = 0
	for _, f := range selected {
		raw += len(f.Summary)
		if !utf8.ValidString(f.Summary) {
			t.Fatalf("invalid utf8 summary for %s", f.Path)
		}
		if wantDigests[f.Path] != f.Digest {
			t.Fatalf("digest mismatch for %s: got %s want %s", f.Path, f.Digest, wantDigests[f.Path])
		}
		delete(wantDigests, f.Path)
	}
	if len(wantDigests) != 0 || raw > knowledgePriorBytes {
		t.Fatalf("60KiB target budget/index: missing=%d bytes=%d", len(wantDigests), raw)
	}
}

func TestKnowledgeInputLargeHistorySmallTurn(t *testing.T) {
	b := store.Bot{OwnerID: uuid.New(), HomeSessionID: uuid.New()}
	run := store.BotRun{SessionID: uuid.New()}
	r := &knowledgeSelectionReader{current: &store.TranscriptPage{Through: 1, Events: []store.BotTranscriptEvent{knowledgeSelectionEvent(1, "now", "turn", "", genai.NewPartFromText("short correction"))}}, home: &store.TranscriptPage{Through: 10000, HasMore: true}}
	i := selectedKnowledgeInput(t.Context(), r, b, run, "Use compact bullets", nil, nil)
	if !i.Complete || !i.Selection.RecentHome.OmittedBefore || r.requests[0].Limit != 128 || r.requests[1].Limit != 24 || r.requests[1].MaxBytes != 32*1024 {
		t.Fatalf("selection %+v requests %+v", i, r.requests)
	}
}
func TestKnowledgeInputHomeSharingAdmissionBoundary(t *testing.T) {
	b := store.Bot{OwnerID: uuid.New(), HomeSessionID: uuid.New()}
	run := store.BotRun{SessionID: b.HomeSessionID, HistoryCursor: 99, UserEventID: "owner"}
	r := &knowledgeSelectionReader{current: &store.TranscriptPage{Through: 100, Events: []store.BotTranscriptEvent{knowledgeSelectionEvent(99, "owner", "", "", genai.NewPartFromText("correction"))}}, home: &store.TranscriptPage{Through: 98, HasMore: true}}
	i := selectedKnowledgeInput(t.Context(), r, b, run, "correction", nil, nil)
	if !i.Complete || r.requests[0].After != 98 || r.requests[1].Through == nil || *r.requests[1].Through != 98 {
		t.Fatalf("unbound %+v %+v", i, r.requests)
	}
	r.current.Events[0].Event.ID = "other"
	if selectedKnowledgeInput(t.Context(), r, b, run, "correction", nil, nil).Complete {
		t.Fatal("unproven owner boundary accepted")
	}
	// First owner event freezes historical context at zero, not an unbounded
	// nil Through request that would include the current turn again.
	run.HistoryCursor = 1
	r.current = &store.TranscriptPage{Through: 1, Events: []store.BotTranscriptEvent{knowledgeSelectionEvent(1, "owner", "", "", genai.NewPartFromText("correction"))}}
	r.home = &store.TranscriptPage{}
	if i := selectedKnowledgeInput(t.Context(), r, b, run, "correction", nil, nil); !i.Complete || r.requests[len(r.requests)-1].Through == nil || *r.requests[len(r.requests)-1].Through != 0 {
		t.Fatal("empty historical prefix was not frozen at zero")
	}
}
func TestKnowledgeInputMissingBoundedCapabilityHeld(t *testing.T) {
	if selectedKnowledgeInput(t.Context(), struct{ store.SessionStore }{}, store.Bot{}, store.BotRun{}, "short", nil, nil).Complete {
		t.Fatal("legacy fallback")
	}
}
func TestKnowledgeInputHugeCurrentToolHeld(t *testing.T) {
	rows := []store.BotTranscriptEvent{knowledgeSelectionEvent(1, "call", "a", "", &genai.Part{FunctionCall: &genai.FunctionCall{ID: "x", Name: "read", Args: map[string]any{}}}), knowledgeSelectionEvent(2, "result", "a", "", &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: "x", Name: "read", Response: map[string]any{"text": strings.Repeat("x", knowledgeCurrentBytes+1)}}})}
	_, _, complete := projectKnowledgeCurrent(rows)
	if complete {
		t.Fatal("oversized mandatory tool accepted")
	}
}
func TestKnowledgeInputUnsupportedEssentialHeld(t *testing.T) {
	rows := []store.BotTranscriptEvent{knowledgeSelectionEvent(1, "binary", "current", "", genai.NewPartFromBytes([]byte("binary"), "image/png"))}
	if _, _, complete := projectKnowledgeCurrent(rows); complete {
		t.Fatal("unsupported essential part accepted")
	}
}

func TestKnowledgeInputStablePairing(t *testing.T) {
	rows := []store.BotTranscriptEvent{}
	for n, inv := range []string{"one", "two"} {
		rows = append(rows, knowledgeSelectionEvent(int64(n*2+1), "call", inv, "", &genai.Part{FunctionCall: &genai.FunctionCall{ID: "same", Name: "read", Args: map[string]any{"payload": "unique"}}}), knowledgeSelectionEvent(int64(n*2+2), "result", inv, "", &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: "same", Name: "read", Response: map[string]any{"ok": inv}}}))
	}
	projection, tools, complete := projectKnowledgeCurrent(rows)
	raw, _ := json.Marshal(projection)
	if !complete || len(tools) != 2 || tools[0].ID == tools[1].ID || strings.Contains(string(raw), "payload") {
		t.Fatalf("pairing %+v complete %v", tools, complete)
	}
	rows[1].Event.InvocationID = "wrong"
	if _, _, ok := projectKnowledgeCurrent(rows); ok {
		t.Fatal("orphan accepted")
	}
	rows[1].Event.InvocationID = "one"
	rows = append(rows, rows[0])
	if _, tools, ok := projectKnowledgeCurrent(rows); !ok || len(tools) != 2 {
		t.Fatal("exact evidence duplicate was not deduplicated")
	}
}
func TestKnowledgeInputPriorIndexBounded(t *testing.T) {
	files := []store.BotKnowledgeFileSummary{}
	for n := range 64 {
		body := strings.Repeat("界", 20000)
		files = append(files, store.BotKnowledgeFileSummary{Path: fmt.Sprintf("knowledge/%02d.md", n), Summary: body, Digest: store.BotKnowledgeDigest(body)})
	}
	out, s := selectKnowledgePriorFiles(files, true)
	total := 0
	if len(out) != 64 || !s.Complete || len(s.ExcerptPaths) != 64 {
		t.Fatalf("index %+v", s)
	}
	for n, f := range out {
		total += len(f.Summary)
		if !utf8.ValidString(f.Summary) || len(f.Summary) > 256 || f.Digest != files[n].Digest {
			t.Fatal("excerpt changed CAS/UTF8")
		}
	}
	if total > 32*1024+64*256 {
		t.Fatal("prior budget")
	}
	files = append(files, files[0])
	_, s = selectKnowledgePriorFiles(files, true)
	if s.Complete {
		t.Fatal("partial index claimed complete")
	}
}

func TestKnowledgeInputPrivateWorkerEvidence(t *testing.T) {
	rows := []store.BotTranscriptEvent{}
	wrap := func(worker, dispatch string, e *session.Event) store.BotTranscriptEvent {
		trace := store.BotPrivateWorkerTrace{WorkerID: worker, DispatchID: dispatch, Phase: store.BotPrivateWorkerEvent, Event: e}
		return store.BotTranscriptEvent{Event: &session.Event{Author: "bot_runtime", Actions: session.EventActions{StateDelta: map[string]any{store.BotPrivateWorkerTraceKey: trace}}}}
	}
	for n, ns := range [][2]string{{"a", "d"}, {"b", "d"}, {"a", "e"}} {
		call := knowledgeSelectionEvent(1, "call", "same", "branch", &genai.Part{FunctionCall: &genai.FunctionCall{ID: "x", Name: "read", Args: map[string]any{"path": "private"}}})
		result := knowledgeSelectionEvent(2, "result", "same", "branch", &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: "x", Name: "read", Response: map[string]any{"ok": n == 0, "error": n != 0}}})
		rows = append(rows, wrap(ns[0], ns[1], call.Event), wrap(ns[0], ns[1], result.Event))
	}
	rows = append(rows, rows[0], rows[1])
	projection, tools, complete := projectKnowledgeCurrent(rows)
	raw, _ := json.Marshal(projection)
	if !complete || len(tools) != 3 || tools[0].ID == tools[1].ID || tools[0].ID == tools[2].ID || !strings.Contains(tools[1].Result, `"error":true`) || strings.Contains(string(raw), `"path"`) {
		t.Fatalf("private evidence %+v complete=%v projection=%s", tools, complete, raw)
	}
	rows[0].Event.Author = "model"
	if _, _, ok := projectKnowledgeCurrent(rows); ok {
		t.Fatal("untrusted wrapper accepted")
	}
}

func TestKnowledgeInputPrivateWorkerMalformedHeld(t *testing.T) {
	for _, value := range []any{nil, map[string]any{"worker_id": "w", "phase": "event"}, map[string]any{"worker_id": "w", "dispatch_id": "d", "phase": "future"}, store.BotPrivateWorkerTrace{WorkerID: "w", DispatchID: "d", Phase: store.BotPrivateWorkerStarted, Event: &session.Event{}}} {
		e := &session.Event{Author: "bot_runtime", Actions: session.EventActions{StateDelta: map[string]any{store.BotPrivateWorkerTraceKey: value}}}
		if _, _, ok := projectKnowledgeCurrent([]store.BotTranscriptEvent{{Event: e}}); ok {
			t.Fatalf("malformed accepted: %+v", value)
		}
	}
	rows := make([]store.BotTranscriptEvent, knowledgeCurrentEvents+1)
	for n := range rows {
		rows[n] = knowledgeSelectionEvent(int64(n), "x", "", "", genai.NewPartFromText("text"))
	}
	if _, _, ok := projectKnowledgeCurrent(rows); ok {
		t.Fatal("expanded input accepted")
	}
}
