package api

import (
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
	"testing"
)

// Historical Home context is not resumable private execution authority. In
// particular an old incomplete/malformed dispatch must not block a fresh turn.
func TestEmployeeWorkerRestoreExcludesPriorHomeRuns(t *testing.T) {
	old := privateEvidenceTrace(t, "old-settled", botEmployeeWorkerTrace{WorkerID: "old-worker", DispatchID: "old-dispatch", Phase: botEmployeeWorkerSettled})
	current := privateEvidenceEvents(t)
	view := &botConversationSession{prior: []*session.Event{old}, appended: current}
	service := &botEmployeeChatService{workers: make(map[string]*botEmployeeWorker)}
	if err := service.restore(view.Events()); err != nil {
		t.Fatalf("fresh run was blocked by prior Home dispatch: %v", err)
	}
	if len(service.workers) != 1 || service.workers["worker"] == nil {
		t.Fatalf("restored foreign workers: %#v", service.workers)
	}
	// The same invalid transition in the current run still fails closed.
	invalidCurrent := &botConversationSession{appended: []*session.Event{old}}
	if err := (&botEmployeeChatService{workers: make(map[string]*botEmployeeWorker)}).restore(invalidCurrent.Events()); err == nil {
		t.Fatal("current-run invalid dispatch was silently ignored")
	}
}

func TestPrivateWorkerTraceDecoderAndRestore(t *testing.T) {
	if _, present, err := store.DecodeBotPrivateWorkerTrace(&session.Event{}); present || err != nil {
		t.Fatal("absent trace recognized")
	}
	for _, phase := range []botEmployeeWorkerPhase{botEmployeeWorkerStarted, botEmployeeWorkerEvent, botEmployeeWorkerApproval, botEmployeeWorkerResuming, botEmployeeWorkerSettled} {
		trace := botEmployeeWorkerTrace{WorkerID: "worker", DispatchID: "dispatch", Phase: phase}
		if phase == botEmployeeWorkerEvent {
			trace.Event = &session.Event{ID: "private"}
		}
		if phase == botEmployeeWorkerApproval || phase == botEmployeeWorkerResuming {
			trace.ApprovalID, trace.ActionDigest = uuid.New(), "digest"
		}
		e := privateEvidenceTrace(t, "outer", trace)
		got, present, err := store.DecodeBotPrivateWorkerTrace(e)
		if err != nil || !present || got.Phase != phase || got.WorkerID != trace.WorkerID {
			t.Fatalf("v1 roundtrip %+v %v", got, err)
		}
	}
	for _, mutate := range []func(*session.Event){
		func(e *session.Event) { e.Author = "model" },
		func(e *session.Event) { e.Partial = true },
		func(e *session.Event) { e.Content = &genai.Content{} },
		func(e *session.Event) { e.Actions.StateDelta[botEmployeeWorkerTraceKey] = nil },
		func(e *session.Event) {
			e.Actions.StateDelta[botEmployeeWorkerTraceKey] = map[string]any{"worker_id": "w", "dispatch_id": "d", "phase": "approval"}
		},
		func(e *session.Event) {
			e.Actions.StateDelta[botEmployeeWorkerTraceKey] = map[string]any{"worker_id": "w", "dispatch_id": "d", "phase": "started", "expanded": true}
		},
	} {
		e := privateEvidenceTrace(t, "outer", botEmployeeWorkerTrace{WorkerID: "worker", DispatchID: "dispatch", Phase: botEmployeeWorkerStarted})
		mutate(e)
		if _, present, err := store.DecodeBotPrivateWorkerTrace(e); !present || err == nil {
			t.Fatal("recognized malformed trace accepted")
		}
		view := &botConversationSession{appended: []*session.Event{e}}
		if err := (&botEmployeeChatService{workers: make(map[string]*botEmployeeWorker)}).restore(view.Events()); err == nil {
			t.Fatal("malformed current ledger ignored")
		}
	}
}
